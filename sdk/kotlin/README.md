# Atoll for Kotlin, Android and iOS

Manage sandbox leases, commands, streamed output, files and preview ports.

## Local integration

This Kotlin Multiplatform library runs on the JVM, Android 8 (API 26) or newer, and iOS on arm64 devices and simulators. It is built with JDK 17, Kotlin 2.5.0, Ktor 3.6.3 and Android Gradle Plugin 9.5.3, so the build needs the Android SDK, also for a JVM app. Add the build in `settings.gradle.kts`, adjusting the path to your checkout.

```kotlin
includeBuild("../atoll/sdk/kotlin") { name = "luminyra-atoll" }
```

Keep the name, which tells the SDKs of different services apart. In the module's `build.gradle.kts`, use the local dependency with Google's Maven repository and Maven Central enabled. In a multiplatform module it belongs to `commonMain`.

```kotlin
dependencies {
    implementation("dev.luminyra:luminyra-atoll:local")
}
```

An Android app needs compile SDK 37 or newer. If its root project already selects Kotlin 2.5.0, keep that setting. Otherwise, the `apply false` declaration updates the Kotlin compiler used by Android Gradle Plugin 9.5.3 so it can read the SDK's metadata.

```kotlin
plugins {
    id("com.android.application") version "9.5.3"
    kotlin("jvm") version "2.5.0" apply false
}

android {
    compileSdk { version = release(37) { minorApiLevel = 1 } }
    defaultConfig { minSdk = 26 }
    compileOptions {
        sourceCompatibility = JavaVersion.VERSION_17
        targetCompatibility = JavaVersion.VERSION_17
    }
}
```

Android apps need `android.permission.INTERNET`. Use the HTTPS endpoint for your deployment. Cleartext is allowed only on loopback. The suspending token provider supplies the current user access token without a Bearer prefix. Never embed service keys in an app.

```kotlin
import dev.luminyra.atoll.*

suspend fun example(endpoint: String, token: suspend () -> String?, lease: String, command: String, cursor: Long = 0): AtollOutput {
    val client = AtollClient(endpoint, token)
    return client.output(lease, command, cursor, wait = "30s")
}
```

Reuse a stable idempotency key for retries of `createLease` or `start`. Decode `data` from Base64, advance to the returned `cursor` and stop when `done` is true.
`upload` and `download` use raw bytes. Keep preview URLs secret, close unused previews and stop the lease when done.

Coroutine cancellation cancels the underlying HTTP call. Catch `HttpError` for service failures and inspect `status`, `code` and `retryAfter`. Other network failures throw `kotlinx.io.IOException`, which is `java.io.IOException` on the JVM and Android. Avoid logging tokens, response details or request bodies. The SDK disables redirects and automatic connection retries. A request takes at most 30 seconds, plus the wait of a long poll, and file transfers any time. Requests go through OkHttp on the JVM and Android and through URLSession on iOS. You can pass a Ktor `HttpClient` of your own, without the `HttpCookies` and `HttpRedirect` plugins. If it has `HttpTimeout`, its limits apply instead.

## Waiting and streaming

`awaitLease(id)` long polls through queued and starting states, returning the server snapshot. Check for `running` before use. `awaitCommand(id, cid)` waits through starting and running. Inspect the final state and exit code, including failures and uncertain results. Specify `timeoutMillis` to override the two and five minute defaults respectively. Cancellation stops the local wait. Only `awaitCommand(..., cancelOnAbort = true)` also attempts to cancel the remote command on timeout or caller cancellation. This attempt is bounded to five seconds and preserves the cancellation exception. Call `cancel(id, cid)` directly for an explicit cancellation.

```kotlin
client.outputFlow(id, cid, savedCursor).collect { chunk ->
    sink.write(chunk.bytes)
    saveCursor(chunk.cursor)
}
```

Collect within a lifecycle scope or `withTimeout`. Each collection long polls from the given byte cursor. Chunks contain decoded binary output, which may split a UTF-8 character. Store a cursor per lease and command after consuming its bytes. Handle an empty final chunk and resume from the last saved cursor after an interruption. Stopping collection never kills a command.

## Contract

The [AtollClient](src/commonMain/kotlin/dev/luminyra/atoll/AtollClient.kt) and models are generated from the [contract](../../sdk/contract/openapi.json), which a Go test compares with the handlers. After editing it, regenerate from the repository root. One [generator](../typescript/tool/generate.mjs) writes all three clients.

```sh
cd sdk/typescript
npm ci
npm run generate
```

Gradle uses the checked-in sources directly and does not require Node.js.

## Tests

From the Luminyra workspace root run `tug dev run -C atoll/sdk/kotlin -- gradle test`. Tests use a simulated transport and require no credentials. On a Mac, `gradle iosSimulatorArm64Test` runs them on an iOS simulator, and `-Pios.simulator=<name>` on one that has already started.
