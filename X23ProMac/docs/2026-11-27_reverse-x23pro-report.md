# EWEADN X23 Pro Windows 驱动逆向报告

分析日期为 2026 年 11 月 27 日。分析范围包括用户提供的 Windows 安装器、其中的配置程序，以及当前 Mac 上连接的 X23 Pro。使用 REA 做 PE 识别，再以 Python 和 LLVM 静态解包、复核反汇编，用 macOS IOKit 做硬件验证。

Windows 配置程序通过标准 HID 接口传输厂商定义的配置报告，并从本地配置文件载入预设。2.4 GHz 接收器的状态读取已在 Mac 实机复现。厂商配置调用的静态证据和接收器实机结果见下文。

## Evidence

| ID | 来源与复核步骤 | 观察结果 |
| --- | --- | --- |
| E-001 | 对 `X23PRO三模鼠标驱动.exe` 执行 `shasum -a 256`，用 `strings -a` 定位 `Inno Setup Setup Data` | 3,681,989 字节，SHA-256 `73aa1a9b638d6956e4ad6f1c2d6b2fac15d0823953feedf9cd7d80d7654b6ca5`。Inno Setup 数据标头为 `6.1.0 (u)`，有效标头位于文件偏移 `0x2B5FBB`，固实压缩块从 `0xB0C00` 开始。 |
| E-002 | 读取安装器两个校验块，解压 LZMA/LZMA2，按清单还原 x86 CALL/JMP 相对位移并检查各文件 SHA-1。对解出的 `GamingMS.exe` 执行 `shasum -a 256` 和 `file` | 主程序为 PE32 x86 GUI，8,950,784 字节，SHA-256 `4a80a5aff2441640041fdd54f555a6ff829dcfdcfc08965046e9cce983be0489`。清单中另有 `KeyboardHook.dll`、VC90 MFC 运行库、五个 `default*.psf`、语言文件和皮肤资源。 |
| E-003 | 对主程序运行 `xcrun llvm-objdump --private-headers GamingMS.exe`、`strings -a GamingMS.exe` | `SETUPAPI.dll` 负责枚举 HID 设备接口，`HID.DLL` 提供 `HidD_GetAttributes`、`HidP_GetCaps`、`HidD_GetFeature`、`HidD_SetFeature` 等。Win32 I/O 路径使用 `ReadFile` 等 API。调试路径含 `24-11-22 X23\Release\GamingMS.pdb`，RTTI 含 `CDPIValueSettingDlg`、`CComboLightingPopup` 和 `CBattery`。 |
| E-004 | 对主程序运行 `xcrun llvm-objdump -d --x86-asm-syntax=intel GamingMS.exe`，检查 `0x432D6E`、`0x43368F`、`0x4373CE`、`0x437A2D` 和 `0x439B90` | 目标 VID 为 `04F3`，PID 为 `026D`、`026E`、`026F`。Feature ID 5 用于状态，Feature ID 6 用于配置传输，Input ID 4 提供活动 DPI 档及电池状态。地址为 PE 静态虚拟地址。 |
| E-005 | 在 Mac 执行 `hidutil list` 和 `ioreg -r -c IOUSBHostDevice -l -w0`，检查 2.4 GHz 接收器的 HID 描述符 | `04F3:026F` 的 USB 接口 0 是普通鼠标输入，接口 1 的描述符声明 Feature ID 5、6 各有 31 字节数据，加 ID 后共 32 字节。测试主机也枚举过蓝牙设备 `04F3:026D`。设备级 `MaxFeatureReportSize` 为 136，因为接口包含更长的其他报告。 |
| E-006 | 在 Mac 的 `04F3:026F` 上使用 IOKit `IOUSBDeviceInterface182.DeviceRequestTO`，按接口号 1 发 `bmRequestType=A1, bRequest=01, wValue=0305, wIndex=0001, wLength=32` | 2.4 GHz 模式下收到 32 字节，前八字节为 `05 31 30 31 30 01 01 00`，后 24 字节为零。调用无需打开或接管 USB 接口。CLI 沙箱内创建 USB 用户客户端失败，沙箱外同一探测成功。 |
| E-007 | 对报告所在的 HID 服务调用 `IOHIDDeviceOpen`，随后尝试只读 `IOHIDDeviceGetReport` | 测试环境中打开返回 `0xE00002E2`（`kIOReturnNotPermitted`），读取返回 `0xE00002CD`（`kIOReturnNotOpen`）。沙箱外结果相同。相关服务在 macOS 以键盘主用途枚举，直接 HID 路径需要系统允许访问该服务。 |
| E-008 | 在相同接口读取 `wValue=0306` 和 `wValue=0104`，再以实际应用 C 传输层重复 Feature 5、6 只读验证 | Feature 6 在未写入时返回 `06` 加 31 个零。Input 4 通过控制传输读取返回 `0xE000404F`，长度为零。应用传输层返回同样的 32 字节 Feature 数据，并拒绝鼠标输入专用接口。 |
| E-009 | 检查 `0x435F7B–0x435F8C`、`0x436B31–0x436B7A`、`0x436D26–0x436DD8`、`0x438051–0x4380D7` 和 `0x438322–0x4383AE` | 按键缓存初始化为 `FF`，设置条目处理中两个侧键位次互换。打包按键帧时从配置缓存复制数据。休眠与移动唤醒使用单一命令和两个参数，传感器三项使用单一命令和三个参数。 |

安装器块布局和 x86 过滤器可对照格式实现。 [innoextract 块解析](https://raw.githubusercontent.com/dscharrer/innoextract/master/src/stream/block.cpp) · [x86 过滤器](https://raw.githubusercontent.com/dscharrer/innoextract/master/src/stream/exefilter.hpp)

## Findings

| ID | 证据 | 结论 | 状态与置信度 |
| --- | --- | --- | --- |
| F-001 | E-001～E-003 | 配置路径位于 `GamingMS.exe`。MFC 界面、配置文件和性能功能共处于用户态程序。Windows 预设由本地 PSF 文件提供。 | 静态确认 · 高 |
| F-002 | E-004～E-007 | 状态报告以 `05 31 30 31 30` 开头，字节 5 为连接状态标志。2.4 GHz 接收器可经 USB 控制端点读取。 | 静态与实机确认 · 高 |
| F-003 | E-003、E-004、E-008 | 普通配置 Feature ID 6 从字节 0 起依次是 ID、命令、序号、参数组、校验和和负载。32 字节报告的校验和是将第 4 字节清零后对全部 32 字节求和，取低 8 位。原程序通常发送后等 60 毫秒，再取 Feature ID 6，以响应字节 1 非零结束等待。 | 静态确认 · 高 |
| F-004 | E-004 | `04` 参数组 `01` 写轮询率，125/250/500/1000 Hz 对应数据 `08/04/02/01`。`02` 的参数组 `02` 和 `12` 分别传 DPI X 和 Y，每帧以活动档索引、启用掩码开头，随后为 8 个小端字。Windows 快速配置路径只填前 6 档，其余置零。DPI 字值由传感器表决定。 | 静态确认 · 高 |
| F-005 | E-004、E-005、E-008 | Input ID 4 报告的字节 2 提供活动 DPI 档，字节 4 提供电量，字节 5 提供充电状态。Feature ID 5 的状态回包与 Feature ID 6 的配置响应均不能单独重建完整板载配置。 | 静态确认 · 高 |
| F-006 | E-002、E-004、E-009 | 按键布局采用命令 `01`、参数组 `01`。27 字节负载包含 6 组三字节按键映射，末尾 9 字节保留缓存的 `FF`。应用提供原厂基础布局及交换侧键布局，并要求确认覆盖六键。 | 静态确认 · 高 |
| F-007 | E-004、E-009 | 参数组 `01` 下，命令 `07` 同时写休眠时间和移动唤醒，命令 `08` 同时写直线修正、运动同步和波纹控制。界面按协议分组应用。 | 静态确认 · 高 |

严重性字段对本次兼容性逆向均为 `n/a_re`。编号 Feature 报告在 macOS IOKit 中使用完整 ID 前缀缓冲区，同时向 API 传入报告 ID。 [Apple IOKit API](https://developer.apple.com/documentation/iokit/1588656-iohiddevicesetreport?changes=_3_4&language=objc) · [HIDAPI macOS 实现](https://raw.githubusercontent.com/libusb/hidapi/master/mac/hid.c)

## Path

**P-001 · callflow。** 安装器解包与文件校验（E-001、E-002 → F-001）→ 导入表定位设备枚举及 Feature 读写（E-003、E-004 → F-002、F-003）→ Mac 核对接收器接口与报告长度（E-005 → F-002）→ 用 USB 控制请求验证状态签名（E-006 → F-002）。写入链的图示来自 Windows 反汇编。

```mermaid
sequenceDiagram
    participant Host as 配置程序
    participant Device as X23 Pro 接口
    Host->>Device: GET Feature 05
    Device-->>Host: 状态签名和连接标志
    opt 用户应用配置
        Host->>Device: SET Feature 06
        Note over Host: Windows 原程序等待约 60 ms
        Host->>Device: GET Feature 06
        Device-->>Host: 配置响应
    end
    Device-->>Host: Input 04 活动档与电池状态
```

## 时间线与验证范围

- 2026-11-27，识别 Inno Setup 数据格式并校验 147 个应用文件。
- 2026-11-27，在 Windows 配置程序中区分状态、设置与固件更新路径。
- 2026-11-27，核对 USB/Bluetooth 描述符，在 2.4 GHz 模式读取实际状态响应。

本轮实机测试限于只读。独立 USB 探测和整合后的应用均读到了 2.4 GHz 接收器的状态响应。板载读取范围限于状态签名和连接标志，报告中的 ACK 和输入字段另有静态证据。USB 有线模式、配置写入、重启后板载保留和蓝牙配置写入尚待实机验证。应用当前开放回报率、抬起距离、按键消抖、休眠与移动唤醒、传感器高级设置及六键预设布局。在项目根目录运行 `swift test` 可复核协议编码和应答处理。
