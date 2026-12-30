// swift-tools-version: 6.2
import PackageDescription

// SwiftPM 支持从仓库根目录或 sdk/swift 引用同一份清单。
let swift = Context.packageDirectory.hasSuffix("/sdk/swift") ? "" : "sdk/swift/"

let package = Package(
    name: "LuminyraAtoll",
    platforms: [.iOS(.v16), .macCatalyst(.v16), .macOS(.v13)],
    products: [.library(name: "LuminyraAtoll", targets: ["LuminyraAtoll"])],
    targets: [
        .target(name: "LuminyraAtoll", path: swift + "Sources/LuminyraAtoll"),
        .testTarget(name: "LuminyraAtollTests", dependencies: ["LuminyraAtoll"],
                    path: swift + "Tests/LuminyraAtollTests"),
    ],
    swiftLanguageModes: [.v6]
)
