// Shared by every Luminyra client and written by sdk/typescript/tool/generate.mjs. Do not edit here.
package dev.luminyra.{{client}}

import io.ktor.client.HttpClient
import io.ktor.client.engine.okhttp.OkHttp
import io.ktor.http.content.OutgoingContent
import io.ktor.utils.io.ByteReadChannel

internal actual fun platformHttpClient(): HttpClient = HttpClient(OkHttp) {
    engine { config { retryOnConnectionFailure(false) } }
}

// OkHttp may send a request again on a new connection, unless its body can be read only once.
internal actual fun content(method: String, bytes: ByteArray?): OutgoingContent? =
    if (method == "GET") null else object : OutgoingContent.ReadChannelContent() {
        private val body = bytes ?: ByteArray(0)
        override val contentLength = body.size.toLong()
        override fun readFrom() = ByteReadChannel(body)
    }
