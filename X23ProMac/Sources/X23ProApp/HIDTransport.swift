import Foundation
import IOKit
import IOKit.hid
import X23ProUSB

struct HIDTarget: Identifiable, Equatable {
    let id: String
    let name: String
    let mode: String
    let product: Int

    var supportsBoardOperations: Bool { product != 0x026D }

    var displayName: String {
        "\(mode) · \(name)"
    }
}

enum HIDTransportError: LocalizedError {
    case missingDevice
    case unsupportedConnection
    case invalidReport
    case hidOperation(String, IOReturn)
    case usbOperation(String, IOReturn)

    var needsInputMonitoring: Bool {
        guard case .hidOperation(_, let result) = self else { return false }
        return result == kIOReturnNotPermitted || result == kIOReturnNotPrivileged
    }

    var errorDescription: String? {
        switch self {
        case .missingDevice:
            return "设备已断开，或 macOS 无法访问其设置接口。请重新扫描设备。"
        case .unsupportedConnection:
            return "蓝牙连接暂不支持板载设置。请使用 USB 数据线或 2.4 GHz 接收器。"
        case .invalidReport:
            return "HID 功能报告的编号或长度无效。"
        case let .hidOperation(name, result), let .usbOperation(name, result):
            let code = String(format: "0x%08X", UInt32(bitPattern: result))
            if needsInputMonitoring {
                return "\(name)失败（\(code)）。请检查 macOS「隐私与安全性」中的输入监控权限，然后重新打开应用。"
            }
            if result == kIOReturnExclusiveAccess {
                return "其他应用正在独占 HID 设置接口（\(code)）。请退出该应用后重试。"
            }
            if result == kIOReturnNoDevice || result == kIOReturnNotAttached {
                return "设备已断开（\(code)）。请重新扫描设备。"
            }
            return "\(name)失败（\(code)）。请确认鼠标已开机，并保持当前连接方式。"
        }
    }
}

private final class HIDFeatureSession: HIDFeatureIO {
    private enum Transport {
        case undecided
        case usb
        case hid
    }

    private let device: IOHIDDevice
    private var transport = Transport.undecided

    init(device: IOHIDDevice) {
        self.device = device
    }

    private var service: io_service_t {
        IOHIDDeviceGetService(device)
    }

    func close() {
        if transport == .hid {
            IOHIDDeviceClose(device, IOOptionBits(kIOHIDOptionsTypeNone))
        }
    }

    func setFeature(_ bytes: [UInt8]) throws {
        guard let id = bytes.first, id != 0 else {
            throw HIDTransportError.invalidReport
        }
        // Select a backend during the preceding status read. A write is never retried
        // on the alternate backend because the device might have applied it already.
        switch transport {
        case .undecided:
            throw HIDTransportError.invalidReport
        case .usb:
            let result = bytes.withUnsafeBufferPointer { buffer in
                X23USBWriteFeature(service, buffer.baseAddress!, buffer.count)
            }
            guard result == kIOReturnSuccess else {
                throw HIDTransportError.usbOperation("发送 USB 功能报告", result)
            }
        case .hid:
            let result = bytes.withUnsafeBufferPointer { buffer in
                IOHIDDeviceSetReport(device, kIOHIDReportTypeFeature, CFIndex(id), buffer.baseAddress!, buffer.count)
            }
            guard result == kIOReturnSuccess else {
                throw HIDTransportError.hidOperation("发送 HID 功能报告", result)
            }
        }
    }

    func getFeature(id: UInt8, length: Int) throws -> [UInt8] {
        guard id != 0, length > 0 else {
            throw HIDTransportError.invalidReport
        }

        if transport == .undecided {
            // The codec reads status before sending any setting. This first read doubles
            // as the non-seizing USB transport check and its result serves the caller.
            if id == 0x05, let bytes = try? readUSB(id: id, length: length),
               bytes.count == length, bytes.first == id {
                transport = .usb
                return bytes
            }
            let result = IOHIDDeviceOpen(device, IOOptionBits(kIOHIDOptionsTypeNone))
            guard result == kIOReturnSuccess else {
                throw HIDTransportError.hidOperation("打开 HID 设置接口", result)
            }
            transport = .hid
        }

        if transport == .usb {
            return try readUSB(id: id, length: length)
        }

        var bytes = [UInt8](repeating: 0, count: length)
        bytes[0] = id
        var received = length
        let result = bytes.withUnsafeMutableBufferPointer { buffer in
            IOHIDDeviceGetReport(device, kIOHIDReportTypeFeature, CFIndex(id), buffer.baseAddress!, &received)
        }
        guard result == kIOReturnSuccess else {
            throw HIDTransportError.hidOperation("读取 HID 功能报告", result)
        }
        guard received > 0, received <= length else {
            throw HIDTransportError.invalidReport
        }
        return Array(bytes.prefix(received))
    }

    private func readUSB(id: UInt8, length: Int) throws -> [UInt8] {
        var bytes = [UInt8](repeating: 0, count: length)
        var received = length
        let result = bytes.withUnsafeMutableBufferPointer { buffer in
            X23USBReadFeature(service, id, buffer.baseAddress!, &received)
        }
        guard result == kIOReturnSuccess else {
            throw HIDTransportError.usbOperation("读取 USB 功能报告", result)
        }
        guard received > 0, received <= length else {
            throw HIDTransportError.invalidReport
        }
        return Array(bytes.prefix(received))
    }
}

enum HIDTransport {
    private static let vendor = 0x04F3
    private static let products = [
        0x026E: "USB 有线",
        0x026F: "2.4 GHz 接收器",
        0x026D: "蓝牙"
    ]

    static func requestInputMonitoring() -> Bool {
        IOHIDRequestAccess(kIOHIDRequestTypeListenEvent)
    }

    static func list() -> [HIDTarget] {
        let manager = makeManager()
        return matchingDevices(in: manager).map(\.target)
    }

    static func withDevice<T>(_ id: String, perform: (HIDFeatureIO) throws -> T) throws -> T {
        let manager = makeManager()
        guard let match = matchingDevices(in: manager).first(where: { $0.target.id == id }) else {
            throw HIDTransportError.missingDevice
        }
        guard match.target.supportsBoardOperations else {
            throw HIDTransportError.unsupportedConnection
        }
        let session = HIDFeatureSession(device: match.device)
        defer { session.close() }
        return try perform(session)
    }

    private static func makeManager() -> IOHIDManager {
        let manager = IOHIDManagerCreate(kCFAllocatorDefault, IOOptionBits(kIOHIDOptionsTypeNone))
        let matches = products.keys.map { product in
            [kIOHIDVendorIDKey: vendor, kIOHIDProductIDKey: product]
        }
        IOHIDManagerSetDeviceMatchingMultiple(manager, matches as CFArray)
        return manager
    }

    private static func matchingDevices(in manager: IOHIDManager) -> [(target: HIDTarget, device: IOHIDDevice)] {
        let devices = IOHIDManagerCopyDevices(manager) as? Set<IOHIDDevice> ?? []
        return devices.compactMap { device -> (HIDTarget, IOHIDDevice)? in
            guard number(device, kIOHIDVendorIDKey) == vendor,
                  let product = number(device, kIOHIDProductIDKey),
                  let mode = products[product],
                  (number(device, kIOHIDMaxFeatureReportSizeKey) ?? 0) >= 32,
                  isFeatureInterface(device) else { return nil }

            let service = IOHIDDeviceGetService(device)
            var registryID: UInt64 = 0
            guard service != 0, IORegistryEntryGetRegistryEntryID(service, &registryID) == KERN_SUCCESS else {
                return nil
            }
            let name = IOHIDDeviceGetProperty(device, kIOHIDProductKey as CFString) as? String ?? "X23 Pro"
            return (HIDTarget(id: String(registryID, radix: 16), name: name, mode: mode, product: product), device)
        }.sorted { $0.0.displayName == $1.0.displayName ? $0.0.id < $1.0.id : $0.0.displayName < $1.0.displayName }
    }

    private static func number(_ device: IOHIDDevice, _ key: String) -> Int? {
        (IOHIDDeviceGetProperty(device, key as CFString) as? NSNumber)?.intValue
    }

    private static func isFeatureInterface(_ device: IOHIDDevice) -> Bool {
        let usagePairs = IOHIDDeviceGetProperty(device, kIOHIDDeviceUsagePairsKey as CFString)
            as? [[String: NSNumber]] ?? []
        if usagePairs.contains(where: {
            $0[kIOHIDDeviceUsagePageKey]?.intValue == 0x0A && $0[kIOHIDDeviceUsageKey]?.intValue == 0
        }) {
            return true
        }

        let elements = IOHIDDeviceCopyMatchingElements(device, nil, IOOptionBits(kIOHIDOptionsTypeNone))
            as? [IOHIDElement] ?? []
        let featureIDs = Set(elements.filter { IOHIDElementGetType($0) == kIOHIDElementTypeFeature }
            .map { IOHIDElementGetReportID($0) })
        return featureIDs.isSuperset(of: [0x05, 0x06, 0xBC, 0xBD, 0xBE])
    }
}
