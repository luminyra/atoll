// Shared by every Luminyra client and written by sdk/typescript/tool/generate.mjs. Do not edit here.
package dev.luminyra.{{client}}

import io.ktor.client.HttpClient
import io.ktor.client.plugins.HttpRedirect
import io.ktor.client.plugins.HttpTimeout
import io.ktor.client.plugins.HttpTimeoutConfig
import io.ktor.client.plugins.cookies.HttpCookies
import io.ktor.client.plugins.pluginOrNull
import io.ktor.client.plugins.retry
import io.ktor.client.plugins.timeout
import io.ktor.client.request.HttpRequestBuilder
import io.ktor.client.request.prepareRequest
import io.ktor.client.request.setBody
import io.ktor.client.statement.HttpResponse
import io.ktor.client.statement.bodyAsBytes
import io.ktor.http.*
import io.ktor.http.content.OutgoingContent
import io.ktor.util.AttributeKey
//#if appId
import kotlin.concurrent.Volatile
//#end
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.job
import kotlinx.coroutines.withContext
import kotlinx.io.IOException
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.*

class HttpError(
    val status: Int,
    val code: String,
    message: String,
    val details: JsonElement? = null,
    val retryAfter: String? = null,
) : IOException(message)

/** Prefixes of credentials that never belong in an app, such as ward_sk_ or enroll_. */
internal val serviceKey = Regex("^(?:(?:[a-z0-9][a-z0-9-]*_)?(?:sk|rk|mk|mo|enroll)_|-----BEGIN)", RegexOption.IGNORE_CASE)

internal enum class Auth { PUBLIC, USER, OPTIONAL }

internal val codec = Json {
    ignoreUnknownKeys = true
    explicitNulls = false
    coerceInputValues = true
}

internal inline fun <reified T> json(value: T, vararg omitted: String): JsonObject =
    JsonObject(codec.encodeToJsonElement(value).jsonObject - omitted.toSet())

internal fun segment(value: String): String {
    require(value.isNotEmpty() && value != "." && value != "..") { "Invalid path segment" }
    return value.encodeURLPathPart()
}

/** An http or https address without credentials. Ktor itself completes or repairs what is not one. */
internal fun webUrl(value: String): Url {
    val valid = Regex("^https?://[^/?#]", RegexOption.IGNORE_CASE).containsMatchIn(value) &&
        value.none { it <= ' ' || it == '\\' }
    val url = if (valid) runCatching { URLBuilder(value).apply { host = host.lowercase() }.build() }.getOrNull() else null
    return requireNotNull(url?.takeIf { it.host.isNotEmpty() && it.user == null && it.password == null }) { "Invalid service URL" }
}

internal fun endpoint(value: String): Url = webUrl(value).also {
    require('#' !in value && (it.protocol == URLProtocol.HTTPS || it.host in setOf("localhost", "127.0.0.1", "[::1]"))) {
        "Invalid service URL"
    }
}

private fun HttpResponse.failure(bytes: ByteArray): HttpError {
    val details = runCatching { codec.parseToJsonElement(bytes.decodeToString()) }.getOrNull()
    val problem = details as? JsonObject
    fun JsonElement?.text() = (this as? JsonPrimitive)?.takeIf { it.isString }?.content
    val reason = (problem?.get("details") as? JsonArray)
        ?.firstNotNullOfOrNull { (it as? JsonObject)?.get("reason").text() }
    val msg = listOf("detail", "message", "error").firstNotNullOfOrNull { problem?.get(it).text() }
    return HttpError(status.value, reason ?: problem?.get("code").text() ?: "HTTP_${status.value}",
        msg ?: status.description, details, headers["Retry-After"])
}
//#if appId

/** The value of a Set-Cookie header, or null if it is not the protected cookie of this host alone. */
private fun credential(cookie: String): RefreshCredential? {
    val attributes = cookie.split(';').drop(1).associate {
        it.substringBefore('=').trim().lowercase() to it.substringAfter('=', "").trim()
    }
    if ("secure" !in attributes || "httponly" !in attributes || "domain" in attributes || attributes["path"] != "/") return null
    val seconds = attributes["max-age"]?.toLongOrNull()
    val expiresAt = when {
        seconds != null -> now() + seconds.coerceIn(0, FOREVER / 2000) * 1000
        else -> attributes["expires"]?.let { runCatching { it.fromHttpToGmtDate().timestamp }.getOrNull() } ?: FOREVER
    }
    return RefreshCredential(cookie.substringBefore(';').substringAfter('=').trim(), expiresAt).takeIf { it.usable }
}

private const val FOREVER = 253_402_300_799_999 // The end of the year 9999.

/** Apple joins several Set-Cookie headers with commas, which their dates contain too. */
private val nextCookie = Regex(",\\s*(?=[^\\s;,=]+=)")
//#end

internal class ServiceHttp(
    baseUrl: String,
    private val accessToken: suspend () -> String?,
    client: HttpClient,
//#if appId
    private val appId: String,
//#end
) {
    private val base = endpoint(baseUrl).also { require('?' !in baseUrl) { "Invalid service URL" } }
    private val transport = client.transport()
//#if appId

    init { require(appId.isNotBlank()) { "Ward app ID required" } }

    private val cookieName = "__Host-ward_rt_" + appId.lowercase()
    @Volatile internal var credential: RefreshCredential? = null

    // Before the body is read: the credential sent with the request is spent already.
    private fun acceptCookie(headers: Headers) {
        val cookie = headers.getAll("Set-Cookie").orEmpty().flatMap { it.split(nextCookie) }
            .firstOrNull { it.substringBefore('=').trim() == cookieName } ?: return
        credential = credential(cookie)
    }
//#end

    fun url(path: String): Url = URLBuilder(base).apply { encodedPath = base.encodedPath.trimEnd('/') + path }.build()

    suspend inline fun <reified T> request(
        method: String,
        path: String,
        input: JsonObject = buildJsonObject {},
        auth: Auth = Auth.USER,
        headers: Map<String, String> = emptyMap(),
        idempotencyKey: String? = null,
        bytes: ByteArray? = null,
        previous: T? = null,
        waitMs: Long = 0,
        transfer: Boolean = false,
    ): T {
        val target = URLBuilder(url(path))
        val sent = mutableMapOf("Accept" to "application/json")
        sent += headers
        if (auth != Auth.PUBLIC) {
            val token = accessToken()?.takeIf { it.isNotEmpty() }
            if (token != null) {
                require(token.none { it.isWhitespace() } &&
                    !serviceKey.containsMatchIn(token)) {
                    "Expected a user access token"
                }
                sent["Authorization"] = "Bearer $token"
            } else if (auth == Auth.USER) {
                throw HttpError(401, "UNAUTHENTICATED", "User token required")
            }
        }

//#if appId
        sent["X-Ward-App"] = appId
        if (path == "/v1/sessions:refresh" || path == "/v1/sessions:logout") {
            credential?.takeIf { it.usable }?.let { sent["Cookie"] = "$cookieName=${it.token}" }
        }

//#end
        idempotencyKey?.let {
            require(it.isNotBlank()) { "Idempotency key required" }
            sent["Idempotency-Key"] = it
        }
        val body = if (method == "GET" || method == "DELETE" || bytes != null) {
            for ((name, value) in input) {
                val items = if (value is JsonArray) value else listOf(value)
                for (item in items) {
                    if (item != JsonNull) target.encodedParameters.append(
                        name.encodeURLParameter(), item.jsonPrimitive.content.encodeURLParameter())
                }
            }
            if (bytes != null) sent["Content-Type"] = "application/octet-stream"
            bytes
        } else {
            sent["Content-Type"] = "application/json"
            input.toString().encodeToByteArray()
        }
        return transport.execute(method, target.build(), sent, body, waitMs, transfer, {
//#if appId
            if (path.startsWith("/v1/sessions:")) acceptCookie(it)
//#end
        }) { response, data ->
            when {
                response.status.value == 304 && previous != null -> previous
                !response.status.isSuccess() -> throw response.failure(data)
                T::class == Unit::class -> Unit as T
                T::class == ByteArray::class -> data as T
                else -> try {
                    codec.decodeFromString<T>(if (data.isEmpty()) "{}" else data.decodeToString())
                } catch (_: SerializationException) {
                    throw HttpError(response.status.value, "INVALID_JSON", "Invalid service response")
                }
            }
        }
    }
}

/** Keeps no cookies, follows no redirects and never repeats a request by itself. */
internal expect fun platformHttpClient(): HttpClient

/** Bytes in the form in which the platform sends them once only. */
internal expect fun content(method: String, bytes: ByteArray?): OutgoingContent?

private val shared by lazy { platformHttpClient() }

/** One for all clients that were not given one. */
internal fun defaultHttpClient(): HttpClient = shared

private val transports = AttributeKey<HttpTransport>("dev.luminyra.{{client}}.transport")

/** The same for every use of a client, and closed with it. */
internal fun HttpClient.transport(): HttpTransport = attributes.computeIfAbsent(transports) { HttpTransport(this) }

/** An app's client with its engine and plugins, as far as they do not send credentials where they do not belong. */
internal class HttpTransport(client: HttpClient) {
    // A client with limits of its own keeps them. They have to leave room for long polls and files.
    private val limited = client.pluginOrNull(HttpTimeout) == null
    private val http = client.config {
        followRedirects = false
        expectSuccess = false
        if (limited) install(HttpTimeout)
    }

    init {
        client.coroutineContext.job.invokeOnCompletion { http.close() }
        require(http.pluginOrNull(HttpCookies) == null && http.pluginOrNull(HttpRedirect) == null) {
            "Pass an HttpClient without HttpCookies and HttpRedirect"
        }
    }

    suspend fun <T> execute(
        method: String,
        target: Url,
        headers: Map<String, String>,
        bytes: ByteArray?,
        waitMs: Long = 0,
        transfer: Boolean = false,
        received: (Headers) -> Unit = {},
        decode: (HttpResponse, ByteArray) -> T,
    ): T {
        require(headers.values.all { value -> value.all { it in ' '..'~' } }) { "Invalid header" }
        val request = HttpRequestBuilder().apply {
            this.method = HttpMethod(method)
            url.takeFrom(target)
            headers.forEach { (name, value) -> this.headers[name] = value }
            content(method, bytes)?.let { setBody(it) }
            retry { noRetry() }
            // The same limit as the TypeScript and Swift clients. The server may hold a long poll that much
            // longer. File transfers have no total limit, only the engine's limits on silence.
            if (limited) timeout {
                if (transfer) requestTimeoutMillis = HttpTimeoutConfig.INFINITE_TIMEOUT_MS
                else {
                    requestTimeoutMillis = 30_000 + waitMs
                    socketTimeoutMillis = HttpTimeoutConfig.INFINITE_TIMEOUT_MS
                }
            }
        }
        val (response, data) = try {
            http.prepareRequest(request).execute {
                received(it.headers)
                it to it.bodyAsBytes()
            }
        } catch (e: Exception) {
            // A lost connection can look like a cancellation too. Only the caller's own is one.
            currentCoroutineContext().ensureActive()
            throw generateSequence<Throwable>(e) { it.cause }.firstNotNullOfOrNull { it as? IOException }
                ?: IOException(e.message ?: "Request failed", e)
        }
        // Not on the caller's thread, which may be the main one.
        return withContext(Dispatchers.Default) { decode(response, data) }
    }
}
