# LuminyraAtoll

Swift 6.2 用户端 SDK，支持 iOS 16、Mac Catalyst 16 和 macOS 13 起的系统。提供模板、租约、命令、输出、文件和预览能力，运行时仅依赖系统框架。

## Swift Package Manager

在应用的 `Package.swift` 中引用相邻仓库，再把产品加入应用目标的依赖列表。

```swift
// Package.dependencies
.package(path: "../atoll")

// Target.dependencies
.product(name: "LuminyraAtoll", package: "atoll")
```

远程集成使用仓库根地址 `https://github.com/luminyra/atoll.git`，选择已包含此客户端的提交或标签。

## 使用

```swift
import Foundation
import LuminyraAtoll

func example(baseURL: URL, token: @escaping Atoll.AccessToken) async throws {
    let client = try AtollClient(baseURL: baseURL, accessToken: token)
    let result = try await client.templates()
    // 在应用中使用 result
    _ = result
}
```

`createLease` 与 `start` 要求 `idempotencyKey`，同一操作重试时复用。用 `output(id:cid:cursor:wait:)` 读取增量输出，下一次使用响应的 `cursor`。输出字节会解码为 `Data`。文件上传、下载以二进制传输。

`baseURL` 使用可信 HTTPS 地址，允许路径前缀，只有回环地址允许 HTTP。`accessToken` 在需要认证时读取当前用户的原始访问令牌，不含 `Bearer ` 前缀。不要在应用中嵌入服务密钥。默认传输使用 `URLSession` 并拒绝重定向。测试可注入 `transport`，自定义传输也需拒绝重定向。请求超过 30 秒没有收到数据会超时，长轮询另加等待时间。

`Atoll.ClientError` 表示客户端校验或响应格式错误。`Atoll.HTTPError` 提供 `status`、`code`、`message`、原始 `details` 和 `retryAfter`。网络错误、取消和解码错误原样抛出。请避免记录完整响应内容。

所有方法见 [API.swift](Sources/LuminyraAtoll/API.swift)。

方法和类型由 [契约](../../sdk/contract/openapi.json) 生成，Go 测试会比对契约与服务端接口。三端共用[同一个生成器](../typescript/tool/generate.mjs)。修改契约后，使用 Node.js 在仓库根目录执行以下操作，应用构建无须 Node.js。

```sh
cd sdk/typescript
npm ci
npm run generate
```

在 Luminyra 工作区中，从本仓库根目录通过 `tug dev run -only atoll -- swift test -j 2` 验证，远端需已配置 Swift 6.2。测试使用模拟传输，不访问真实用户数据。

### 等待、输出与取消

`waitForLease(id:)` 默认最多等 120 秒，返回后检查 `state == "running"`。`waitForCommand(id:cid:)` 默认最多等 600 秒，返回后检查状态和退出码。两者的 `timeout` 可覆盖，超时抛出 `Atoll.WaitError.timedOut`。本地取消 Task 只结束等待或读取。用户要求远程终止时，显式调用 `try await client.cancel(id: leaseID, cid: commandID)`。

```swift
for try await chunk in try client.outputStream(id: leaseID, cid: commandID, cursor: savedCursor) {
    try await consume(chunk.data ?? Data())
    savedCursor = chunk.cursor
}
```

单消费者按需读取，服务端每次最多等 30 秒。按租约和命令分别保存消费成功的字节游标，断线后用该游标重新创建流。SDK 校验每块字节数，不重放启动命令。
