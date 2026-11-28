import XCTest
@testable import X23ProApp

final class BoardProtocolTests: XCTestCase {
    private final class FeatureDevice: HIDFeatureIO {
        var status = [UInt8]([5, 0x31, 0x30, 0x31, 0x30, 1, 1]) + [UInt8](repeating: 0, count: 25)
        var replies: [Result<[UInt8], Error>] = []
        var reads: [UInt8] = []
        var writes: [[UInt8]] = []

        func setFeature(_ bytes: [UInt8]) throws {
            writes.append(bytes)
        }

        func getFeature(id: UInt8, length: Int) throws -> [UInt8] {
            XCTAssertEqual(length, 32)
            reads.append(id)
            if id == 5 { return status }
            XCTAssertEqual(id, 6)
            if replies.isEmpty { return acknowledgment(marker: 0) }
            return try replies.removeFirst().get()
        }

        func acknowledgment(id: UInt8 = 6, marker: UInt8 = 1) -> [UInt8] {
            [id, marker] + [UInt8](repeating: 0, count: 30)
        }
    }

    func testStatusIsReadOnlyAndDoesNotReportSettingValues() throws {
        let device = FeatureDevice()
        let snapshot = try BoardClient.read(using: device)

        XCTAssertEqual(device.reads, [5])
        XCTAssertTrue(device.writes.isEmpty)
        XCTAssertEqual(snapshot.settings.count, 6)
        XCTAssertTrue(snapshot.settings.allSatisfy { $0.value == -1 })
    }

    func testPacketsForAllSupportedSettings() throws {
        let forward: [UInt8] = [0x10, 0x10, 0]
        let back: [UInt8] = [0x10, 0x08, 0]
        let firstThreeButtons: [UInt8] = [0x10, 1, 0, 0x10, 2, 0, 0x10, 4, 0]
        let dpiButton: [UInt8] = [0x40, 1, 0]
        let unusedButtonSlots = [UInt8](repeating: 0xFF, count: 9)
        let cases: [(id: String, value: Int, command: UInt8, payload: [UInt8])] = [
            ("polling", 125, 4, [8]),
            ("polling", 250, 4, [4]),
            ("polling", 500, 4, [2]),
            ("polling", 1000, 4, [1]),
            ("lift", 1, 5, [1]),
            ("lift", 2, 5, [2]),
            ("debounce", 0, 9, [0]),
            ("debounce", 30, 9, [30]),
            ("power", 2, 7, [1, 0]),
            ("power", 31, 7, [15, 1]),
            ("sensor", 5, 8, [1, 0, 1]),
            ("sensor", 2, 8, [0, 1, 0]),
            ("button-layout", 0, 1, firstThreeButtons + back + forward + dpiButton + unusedButtonSlots),
            ("button-layout", 1, 1, firstThreeButtons + forward + back + dpiButton + unusedButtonSlots)
        ]
        let device = FeatureDevice()
        let settings = try BoardClient.read(using: device).settings
        var previousSequence: UInt8?

        for value in cases {
            let setting = try XCTUnwrap(settings.first { $0.id == value.id })
            device.replies = [.success(device.acknowledgment())]
            try BoardClient.write(setting, selection: value.value, using: device)

            let packet = try XCTUnwrap(device.writes.last)
            XCTAssertEqual(packet.count, 32)
            let sequence = packet[2]
            if let previousSequence { XCTAssertEqual(sequence, previousSequence &+ 1) }
            previousSequence = sequence
            let checksum = ([6, value.command, sequence, 1] + value.payload).reduce(UInt8(0), &+)
            let expected = [6, value.command, sequence, 1, checksum]
                + value.payload
                + [UInt8](repeating: 0, count: 27 - value.payload.count)
            XCTAssertEqual(packet, expected, "\(value.id) \(value.value)")
        }
        XCTAssertEqual(device.writes.count, cases.count)
    }

    func testInvalidSelectionAndOfflineStatusPreventWrites() throws {
        let device = FeatureDevice()
        let setting = try XCTUnwrap(BoardClient.read(using: device).settings.first { $0.id == "debounce" })

        XCTAssertThrowsError(try BoardClient.write(setting, selection: 31, using: device)) {
            XCTAssertEqual($0 as? BoardProtocolError, .invalidSelection)
        }
        XCTAssertEqual(device.reads, [5])

        device.status[5] = 0
        XCTAssertThrowsError(try BoardClient.write(setting, selection: 0, using: device)) {
            XCTAssertEqual($0 as? BoardProtocolError, .offline)
        }
        XCTAssertTrue(device.writes.isEmpty)

        device.status[1] = 0
        XCTAssertThrowsError(try BoardClient.read(using: device)) {
            XCTAssertEqual($0 as? BoardProtocolError, .invalidStatus)
        }
    }

    func testZeroAcknowledgmentRepeatsOnlyTheRead() throws {
        let device = FeatureDevice()
        let setting = try XCTUnwrap(BoardClient.read(using: device).settings.first)
        device.replies = [.success(device.acknowledgment(marker: 0)), .success(device.acknowledgment())]

        try BoardClient.write(setting, selection: 500, using: device)

        XCTAssertEqual(device.reads, [5, 5, 6, 6])
        XCTAssertEqual(device.writes.count, 1)
    }

    func testMissingMalformedAndFailedAcknowledgmentsRemainUnconfirmed() throws {
        let device = FeatureDevice()
        let setting = try XCTUnwrap(BoardClient.read(using: device).settings.first)

        XCTAssertThrowsError(try BoardClient.write(setting, selection: 500, using: device)) {
            XCTAssertEqual($0 as? BoardProtocolError, .missingAcknowledgment)
        }
        XCTAssertEqual(device.reads.suffix(4), [6, 6, 6, 6])
        XCTAssertEqual(device.writes.count, 1)

        device.replies = [.success(device.acknowledgment(id: 5))]
        XCTAssertThrowsError(try BoardClient.write(setting, selection: 500, using: device)) {
            XCTAssertEqual($0 as? BoardProtocolError, .invalidAcknowledgment)
        }

        let failure = NSError(domain: "HIDTest", code: 1, userInfo: [NSLocalizedDescriptionKey: "HID read failure"])
        device.replies = [.failure(failure)]
        XCTAssertThrowsError(try BoardClient.write(setting, selection: 500, using: device)) {
            XCTAssertEqual($0 as? BoardProtocolError, .acknowledgmentReadFailed("HID read failure"))
        }
        XCTAssertEqual(device.writes.count, 3)
    }
}
