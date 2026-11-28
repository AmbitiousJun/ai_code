import Foundation

@main
enum Launcher {
    static func main() {
        let args = Array(CommandLine.arguments.dropFirst())
        guard !args.isEmpty else {
            MouseSettingsApp.main()
            return
        }

        if args == ["--help"] {
            print("X23Pro [--list-devices | --read-board [--device <registry-id>]]")
            return
        }
        if args == ["--list-devices"] {
            let devices = HIDTransport.list()
            if devices.isEmpty {
                print("未找到 X23 Pro 设置接口。")
            } else {
                for device in devices {
                    print("\(device.id)\t\(String(format: "%04X", device.product))\t\(device.displayName)")
                }
            }
            return
        }
        guard args == ["--read-board"] ||
                (args.count == 3 && args[0] == "--read-board" && args[1] == "--device") else {
            fputs("用法：X23Pro [--list-devices | --read-board [--device <registry-id>]]\n", stderr)
            exit(64)
        }
        do {
            let devices = HIDTransport.list()
            let device: HIDTarget
            if args.count == 3 {
                guard let match = devices.first(where: { $0.id == args[2].lowercased() }) else {
                    throw HIDTransportError.missingDevice
                }
                device = match
            } else {
                guard !devices.isEmpty else { throw HIDTransportError.missingDevice }
                let supported = devices.filter(\.supportsBoardOperations)
                guard !supported.isEmpty else { throw HIDTransportError.unsupportedConnection }
                guard supported.count == 1 else {
                    fputs("找到多个设置接口。请使用 --list-devices 查看编号，再传入 --device <registry-id>。\n", stderr)
                    exit(64)
                }
                device = supported[0]
            }

            let snapshot = try HIDTransport.withDevice(device.id) { try BoardClient.read(using: $0) }
            print(device.displayName)
            for setting in snapshot.settings {
                print("\(setting.id)\t\(setting.title)\t\(setting.displayValue)")
            }
            for detail in snapshot.details {
                print(detail)
            }
        } catch {
            fputs("\(error.localizedDescription)\n", stderr)
            exit(1)
        }
    }
}
