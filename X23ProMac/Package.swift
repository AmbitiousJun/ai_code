// swift-tools-version: 5.8
import PackageDescription

let package = Package(
    name: "X23ProMac",
    platforms: [.macOS(.v13)],
    products: [.executable(name: "X23Pro", targets: ["X23ProApp"])],
    targets: [
        .target(
            name: "X23ProUSB",
            linkerSettings: [.linkedFramework("IOKit"), .linkedFramework("CoreFoundation")]
        ),
        .executableTarget(name: "X23ProApp", dependencies: ["X23ProUSB"]),
        .testTarget(name: "BoardProtocolTests", dependencies: ["X23ProApp"])
    ]
)
