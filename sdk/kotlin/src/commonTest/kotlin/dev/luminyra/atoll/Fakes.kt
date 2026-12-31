package dev.luminyra.atoll

import io.ktor.client.HttpClient
import io.ktor.client.engine.mock.MockEngine
import io.ktor.client.engine.mock.respond
import io.ktor.client.engine.mock.toByteArray
import io.ktor.http.Headers
import io.ktor.http.HttpStatusCode
import io.ktor.http.Url
import io.ktor.http.headers

internal class Sent(val method: String, val url: Url, val headers: Headers, val body: String)

internal class Reply(val json: String = "{}", val status: Int = 200, vararg val headers: Pair<String, String>)

/** A transport that answers itself. */
internal fun mock(handler: suspend (Sent) -> Reply) = HttpClient(MockEngine { request ->
    val sent = Sent(request.method.value, request.url, request.headers, request.body.toByteArray().decodeToString())
    val reply = handler(sent)
    respond(reply.json, HttpStatusCode.fromValue(reply.status), headers { reply.headers.forEach { (name, value) -> append(name, value) } })
})
