// swift-tools-version: 6.2
import PackageDescription

// SwiftPM 支持从仓库根目录或 clients/apple 引用同一份清单。
let apple = Context.packageDirectory.hasSuffix("/clients/apple") ? "" : "clients/apple/"

let package = Package(
    name: "LuminyraAtoll",
    platforms: [.iOS(.v16), .macCatalyst(.v16), .macOS(.v13)],
    products: [.library(name: "LuminyraAtoll", targets: ["LuminyraAtoll"])],
    targets: [
        .target(name: "LuminyraAtoll", path: apple + "Sources/LuminyraAtoll"),
        .testTarget(name: "LuminyraAtollTests", dependencies: ["LuminyraAtoll"],
                    path: apple + "Tests/LuminyraAtollTests"),
    ],
    swiftLanguageModes: [.v6]
)
