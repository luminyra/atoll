// Shared by every Luminyra client and written by sdk/typescript/tool/generate.mjs. Do not edit here.
package dev.luminyra.{{client}}

import io.ktor.client.HttpClient
import io.ktor.client.engine.darwin.Darwin
import io.ktor.http.content.ByteArrayContent
import io.ktor.http.content.OutgoingContent
import platform.Foundation.NSHTTPCookieAcceptPolicy

internal actual fun platformHttpClient(): HttpClient = HttpClient(Darwin) {
    engine {
        configureSession {
            HTTPCookieStorage = null
            HTTPShouldSetCookies = false
            HTTPCookieAcceptPolicy = NSHTTPCookieAcceptPolicy.NSHTTPCookieAcceptPolicyNever
            URLCache = null
            URLCredentialStorage = null
        }
    }
}

// Foundation repeats no POST. A streamed body would go through a pair of bound streams for nothing.
internal actual fun content(method: String, bytes: ByteArray?): OutgoingContent? = bytes?.let { ByteArrayContent(it) }
