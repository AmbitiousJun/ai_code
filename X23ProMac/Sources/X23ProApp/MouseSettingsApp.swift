import SwiftUI

struct MouseSettingsApp: App {
    var body: some Scene {
        Window("X23 Pro 鼠标设置", id: "mouse-settings") {
            MouseSettingsView()
                .frame(minWidth: 650, minHeight: 450)
        }
        .defaultSize(width: 720, height: 560)
    }
}

@MainActor
private final class MouseSettingsModel: ObservableObject {
    private static let queue = DispatchQueue(label: "com.x23pro.desktop.hid")
    @Published private(set) var devices: [HIDTarget] = []
    @Published private(set) var selection: String?
    @Published private(set) var snapshot: BoardSnapshot?
    @Published private(set) var busy = false
    @Published private(set) var status = ""
    @Published private(set) var failed = false
    @Published private(set) var needsInputMonitoring = false
    @Published var pending: [String: Int] = [:]
    @Published private(set) var acknowledged: [String: Int] = [:]

    var selectedDevice: HIDTarget? {
        devices.first { $0.id == selection }
    }

    var changedSettings: [BoardSetting] {
        snapshot?.settings.filter { setting in
            pending[setting.id].map { $0 != displayedSelection(for: setting) } ?? false
        } ?? []
    }

    func displayedSelection(for setting: BoardSetting) -> Int {
        if setting.value >= 0 {
            return setting.value
        }
        return acknowledged[setting.id] ?? setting.value
    }

    func scan() {
        guard !busy else { return }
        busy = true
        failed = false
        status = "正在扫描设备…"
        Self.queue.async { [self] in
            let found = HIDTransport.list()
            DispatchQueue.main.async {
                self.devices = found
                if !found.contains(where: { $0.id == self.selection }) {
                    let supported = found.filter(\.supportsBoardOperations)
                    let preferred = supported.count == 1 ? supported : found
                    self.select(preferred.count == 1 ? preferred.first?.id : nil)
                }
                self.status = found.isEmpty ? "未找到 X23 Pro 设置接口。请连接鼠标后重新扫描。" : ""
                self.busy = false
            }
        }
    }

    func select(_ id: String?) {
        guard selection != id else { return }
        selection = id
        snapshot = nil
        pending = [:]
        acknowledged = [:]
        needsInputMonitoring = false
        status = ""
        failed = false
    }

    func read() {
        guard let device = selectedDevice, device.supportsBoardOperations, !busy else { return }
        busy = true
        failed = false
        status = "正在读取设备状态…"
        Self.queue.async { [self] in
            let result = Result {
                try HIDTransport.withDevice(device.id) { try BoardClient.read(using: $0) }
            }
            DispatchQueue.main.async {
                self.busy = false
                self.pending = [:]
                switch result {
                case .success(let snapshot):
                    self.acknowledged = [:]
                    self.snapshot = snapshot
                    self.needsInputMonitoring = false
                    self.status = "已读取设备状态。"
                case .failure(let error):
                    self.snapshot = nil
                    self.failed = true
                    self.needsInputMonitoring = (error as? HIDTransportError)?.needsInputMonitoring == true
                    self.status = error.localizedDescription
                }
            }
        }
    }

    func apply() {
        let changes = changedSettings.compactMap { setting in
            pending[setting.id].map { (setting, $0) }
        }
        guard let id = selection, !changes.isEmpty, !busy else { return }

        busy = true
        failed = false
        status = "正在写入板载设置…"
        Self.queue.async { [self] in
            var confirmed: [String: Int] = [:]
            let result = Result {
                try HIDTransport.withDevice(id) { io in
                    for (setting, value) in changes {
                        try BoardClient.write(setting, selection: value, using: io)
                        confirmed[setting.id] = value
                    }
                }
            }
            let updates = confirmed
            DispatchQueue.main.async {
                self.busy = false
                for (key, value) in updates {
                    self.acknowledged[key] = value
                    self.pending.removeValue(forKey: key)
                }
                switch result {
                case .success:
                    self.pending = [:]
                    self.needsInputMonitoring = false
                    self.status = "鼠标已确认全部写入。"
                case .failure(let error):
                    self.failed = true
                    let partial = updates.isEmpty ? "" : "已确认 \(updates.count) 项。"
                    self.needsInputMonitoring = (error as? HIDTransportError)?.needsInputMonitoring == true
                    self.status = partial + error.localizedDescription
                }
            }
        }
    }
}

private struct MouseSettingsView: View {
    @StateObject private var model = MouseSettingsModel()
    @State private var initialScan = false
    @State private var confirmsButtonLayout = false
    @Environment(\.openURL) private var openURL

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header
            Divider()
            ScrollView {
                VStack(alignment: .leading, spacing: 20) {
                    deviceControls
                    if model.needsInputMonitoring {
                        permissionControls
                    }
                    if let snapshot = model.snapshot {
                        settings(snapshot)
                    } else {
                        startupPrompt
                    }
                }
                .frame(maxWidth: 740)
                .padding(24)
                .frame(maxWidth: .infinity)
            }
            Divider()
            footer
        }
        .background(Color(nsColor: .windowBackgroundColor))
        .confirmationDialog("替换全部按键映射？", isPresented: $confirmsButtonLayout, titleVisibility: .visible) {
            Button("替换六个按键映射", role: .destructive) { model.apply() }
            Button("取消", role: .cancel) {}
        } message: {
            Text("应用这项设置会替换所有六个按键的映射，也会覆盖这些按键上的宏分配。")
        }
        .onAppear {
            if !initialScan {
                initialScan = true
                model.scan()
            }
        }
    }

    private var header: some View {
        HStack(spacing: 14) {
            Image(systemName: "computermouse.fill")
                .font(.system(size: 25))
                .foregroundStyle(Color.accentColor)
                .frame(width: 50, height: 50)
                .background(Color.accentColor.opacity(0.12), in: RoundedRectangle(cornerRadius: 13))
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 3) {
                Text("X23 Pro")
                    .font(.system(.title, design: .rounded).weight(.semibold))
                Text("板载鼠标设置")
                    .foregroundStyle(.secondary)
            }
            Spacer()
        }
        .padding(.horizontal, 24)
        .padding(.vertical, 16)
    }

    private var deviceControls: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("设备").font(.headline)
            HStack(spacing: 10) {
                Picker("设置接口", selection: Binding<String?>(
                    get: { model.selection },
                    set: { model.select($0) }
                )) {
                    if model.selection == nil {
                        Text(model.devices.isEmpty ? "未找到设备" : "请选择设备")
                            .tag(nil as String?)
                    }
                    ForEach(model.devices) { device in
                        Text(device.displayName).tag(Optional(device.id))
                    }
                }
                .labelsHidden()
                .disabled(model.busy || model.devices.isEmpty)
                Button("重新扫描") { model.scan() }
                    .disabled(model.busy)
                Button("读取状态") { model.read() }
                    .disabled(model.selectedDevice?.supportsBoardOperations != true || model.busy)
            }
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 12))
    }

    private var permissionControls: some View {
        VStack(alignment: .leading, spacing: 10) {
            Text("输入监控权限").font(.headline)
            Text("macOS 将设置接口识别为复合输入设备。授予权限后，请退出并重新打开本应用。")
                .foregroundStyle(.secondary)
            HStack {
                Button("请求权限") {
                    _ = HIDTransport.requestInputMonitoring()
                }
                Button("打开输入监控设置") {
                    if let url = URL(string: "x-apple.systempreferences:com.apple.preference.security?Privacy_ListenEvent") {
                        openURL(url)
                    }
                }
            }
        }
        .padding(16)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 12))
    }

    private var startupPrompt: some View {
        VStack(alignment: .leading, spacing: 5) {
            Text("读取鼠标状态").font(.headline)
            if let device = model.selectedDevice {
                Text(device.supportsBoardOperations ? "点击「读取状态」查看设备状态和可用设置。" :
                    "蓝牙连接暂不支持板载设置。请使用 USB 数据线或 2.4 GHz 接收器。")
                    .foregroundStyle(.secondary)
            } else {
                Text("连接鼠标并选择设备。").foregroundStyle(.secondary)
            }
        }
        .frame(maxWidth: .infinity, minHeight: 120, alignment: .center)
    }

    private func settings(_ snapshot: BoardSnapshot) -> some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("板载设置").font(.headline)
            if snapshot.settings.isEmpty && snapshot.details.isEmpty {
                Text("设备未返回可显示的设置。").foregroundStyle(.secondary)
            }
            ForEach(snapshot.settings) { setting in
                HStack(alignment: .center, spacing: 20) {
                    VStack(alignment: .leading, spacing: 4) {
                        Text(setting.title).fontWeight(.medium)
                        if !setting.detail.isEmpty {
                            Text(setting.detail)
                                .font(.callout)
                                .foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                        if setting.value < 0,
                           let value = model.acknowledged[setting.id],
                           let option = setting.options.first(where: { $0.id == value }) {
                            Text("本次已确认写入：\(option.title)")
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                    }
                    Spacer(minLength: 12)
                    if setting.options.isEmpty {
                        Text(setting.displayValue).monospacedDigit()
                    } else {
                        Picker(setting.title, selection: Binding(
                            get: { model.pending[setting.id] ?? model.displayedSelection(for: setting) },
                            set: { model.pending[setting.id] = $0 }
                        )) {
                            if !setting.options.contains(where: { $0.id == setting.value }) {
                                Text(setting.displayValue).tag(setting.value)
                            }
                            ForEach(setting.options) { option in
                                Text(option.title).tag(option.id)
                            }
                        }
                        .labelsHidden()
                        .fixedSize()
                        .disabled(model.busy)
                    }
                }
                Divider()
            }
            ForEach(Array(snapshot.details.enumerated()), id: \.offset) { _, detail in
                Text(detail).textSelection(.enabled).foregroundStyle(.secondary)
            }
        }
    }

    private var footer: some View {
        HStack(spacing: 12) {
            if model.busy {
                ProgressView().controlSize(.small)
            }
            Text(model.status)
                .font(.callout)
                .foregroundStyle(model.failed ? Color.red : Color.secondary)
                .textSelection(.enabled)
            Spacer(minLength: 8)
            if !model.changedSettings.isEmpty {
                Button("撤销修改") { model.pending = [:] }
                    .disabled(model.busy)
            }
            Button("应用到鼠标") {
                if model.changedSettings.contains(where: { $0.id == "button-layout" }) {
                    confirmsButtonLayout = true
                } else {
                    model.apply()
                }
            }
                .buttonStyle(.borderedProminent)
                .disabled(model.busy || model.changedSettings.isEmpty)
        }
        .padding(.horizontal, 24)
        .padding(.vertical, 12)
    }
}
