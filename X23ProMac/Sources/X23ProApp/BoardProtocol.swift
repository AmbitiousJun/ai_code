import Foundation
import os

enum BoardProtocolError: LocalizedError, Equatable {
    case invalidStatus
    case offline
    case invalidSelection
    case invalidAcknowledgment
    case missingAcknowledgment
    case acknowledgmentReadFailed(String)

    var errorDescription: String? {
        switch self {
        case .invalidStatus:
            return "设备返回的状态报告格式不符。"
        case .offline:
            return "设置接口已响应，但鼠标当前离线。请唤醒鼠标后重试。"
        case .invalidSelection:
            return "此设置或所选值不受支持。"
        case .invalidAcknowledgment:
            return "设备返回的写入确认报告格式不符，无法确认设置是否生效。"
        case .missingAcknowledgment:
            return "设备未确认写入，无法确认设置是否生效。"
        case .acknowledgmentReadFailed(let detail):
            return "无法确认设置是否生效。\(detail)"
        }
    }
}

enum BoardClient {
    private static let statusID: UInt8 = 0x05
    private static let commandID: UInt8 = 0x06
    private static let reportLength = 32
    private static let statusSignature: [UInt8] = [statusID, 0x31, 0x30, 0x31, 0x30]
    private static let sequenceCounter = OSAllocatedUnfairLock(initialState: UInt8(1))

    private struct Setting {
        let id: String
        let title: String
        let detail: String
        let command: UInt8
        let options: [BoardOption]
        let payload: (Int) -> [UInt8]

        var row: BoardSetting {
            BoardSetting(id: id, title: title, detail: detail, value: -1,
                         displayValue: "设备未提供当前值", options: options)
        }
    }

    private static let sleepMinutes = [1, 2, 3, 5, 8, 10, 12, 15]
    private static let settings = [
        Setting(id: "polling", title: "回报率", detail: "鼠标向电脑报告的频率。",
                command: 0x04, options: [125, 250, 500, 1000].map {
                    BoardOption(id: $0, title: "\($0) Hz")
                }, payload: { [UInt8(1000 / $0)] }),
        Setting(id: "lift", title: "抬起距离", detail: "抬起鼠标时，传感器停止跟踪的高度。",
                command: 0x05, options: [1, 2].map { BoardOption(id: $0, title: "\($0) mm") },
                payload: { [UInt8($0)] }),
        Setting(id: "debounce", title: "按键消抖", detail: "过滤按键开关产生的短时抖动。",
                command: 0x09, options: (0...30).map { BoardOption(id: $0, title: "\($0) ms") },
                payload: { [UInt8($0)] }),
        Setting(id: "power", title: "休眠与移动唤醒", detail: "每次应用会同时设置休眠时间和移动唤醒。",
                command: 0x07, options: sleepMinutes.flatMap { minutes in
                    [false, true].map { wake in
                        BoardOption(id: minutes * 2 + (wake ? 1 : 0),
                                    title: "\(minutes) 分钟，移动唤醒\(wake ? "开" : "关")")
                    }
                }, payload: { [UInt8($0 / 2), UInt8($0 % 2)] }),
        Setting(id: "sensor", title: "传感器高级设置", detail: "每次应用会同时设置直线修正、运动同步和波纹控制。",
                command: 0x08, options: (0...7).map { bits in
                    let labels = ["直线修正", "运动同步", "波纹控制"]
                    let description = labels.enumerated().map { index, name in
                        "\(name)\(bits & (1 << index) != 0 ? "开" : "关")"
                    }.joined(separator: "，")
                    return BoardOption(id: bits, title: description)
                }, payload: { bits in
                    (0..<3).map { UInt8((bits >> $0) & 1) }
                }),
        Setting(id: "button-layout", title: "按键布局",
                detail: "每次应用会覆盖左键、右键、中键、两个侧键和 DPI 键的映射。",
                command: 0x01, options: [
                    BoardOption(id: 0, title: "原厂基础布局"),
                    BoardOption(id: 1, title: "交换侧键的前进与后退（其余恢复默认）")
                ], payload: buttonLayout)
    ]

    // The vendor reads status without sending a command first (0x439b90–0x439d22).
    static func read(using io: HIDFeatureIO) throws -> BoardSnapshot {
        try readStatus(using: io)
        return BoardSnapshot(settings: settings.map(\.row),
                             details: ["鼠标已响应状态查询。", "设置需要手动应用。设备状态报告不包含当前设置值。"])
    }

    static func write(_ setting: BoardSetting, selection: Int, using io: HIDFeatureIO) throws {
        guard let definition = settings.first(where: { $0.id == setting.id }),
              definition.options.contains(where: { $0.id == selection }) else {
            throw BoardProtocolError.invalidSelection
        }
        try readStatus(using: io)
        try send(command: definition.command, selector: 1, payload: definition.payload(selection), using: io)
    }

    private static func readStatus(using io: HIDFeatureIO) throws {
        let reply = try io.getFeature(id: statusID, length: reportLength)
        guard reply.count == reportLength, reply.starts(with: statusSignature) else {
            throw BoardProtocolError.invalidStatus
        }
        guard reply[5] != 0 else { throw BoardProtocolError.offline }
    }

    private static func buttonLayout(_ selection: Int) -> [UInt8] {
        // The six profile entries are written with slots 3 and 4 reversed (0x436b31–0x436b7a).
        // The other three wire slots retain the 0xFF cache fill (0x435f7b–0x435f8c).
        let firstSideButton: UInt8 = selection == 0 ? 0x08 : 0x10
        let secondSideButton: UInt8 = selection == 0 ? 0x10 : 0x08
        return [
            0x10, 0x01, 0, 0x10, 0x02, 0, 0x10, 0x04, 0,
            0x10, firstSideButton, 0, 0x10, secondSideButton, 0, 0x40, 0x01, 0
        ] + [UInt8](repeating: 0xFF, count: 9)
    }

    private static func send(command: UInt8, selector: UInt8, payload: [UInt8], using io: HIDFeatureIO) throws {
        // Windows seeds sequence at 1 (0x40a51c) and increments for every send.
        let sequence = sequenceCounter.withLock { next in
            let current = next
            next &+= 1
            return current
        }
        var report = [commandID, command, sequence, selector, 0] + payload
        report += [UInt8](repeating: 0, count: reportLength - report.count)
        report[4] = report.reduce(0, &+)
        try io.setFeature(report)
        Thread.sleep(forTimeInterval: 0.060)

        // The vendor waits for a nonzero marker at offset 1 (0x437b0f).
        // Poll the acknowledgment without repeating the setting write.
        for attempt in 0..<4 {
            let reply: [UInt8]
            do {
                reply = try io.getFeature(id: commandID, length: reportLength)
            } catch {
                throw BoardProtocolError.acknowledgmentReadFailed(error.localizedDescription)
            }
            guard reply.count == reportLength, reply[0] == commandID else {
                throw BoardProtocolError.invalidAcknowledgment
            }
            if reply[1] != 0 { return }
            if attempt < 3 { Thread.sleep(forTimeInterval: 0.150) }
        }
        throw BoardProtocolError.missingAcknowledgment
    }
}
