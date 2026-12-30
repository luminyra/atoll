// Shared by every Luminyra client and written by clients/typescript/tool/generate.mjs. Do not edit here.
package dev.luminyra.{{client}}

import java.io.IOException
import java.util.concurrent.TimeUnit
import kotlinx.coroutines.suspendCancellableCoroutine
import kotlinx.serialization.SerializationException
import kotlinx.serialization.json.*
import okhttp3.*
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.RequestBody.Companion.toRequestBody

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
    return HttpUrl.Builder().scheme("https").host("localhost").addPathSegment(value)
        .build().encodedPath.removePrefix("/")
}

internal fun endpoint(value: String): HttpUrl = value.toHttpUrl().also {
    require(it.username.isEmpty() && it.password.isEmpty() && it.fragment == null &&
        (it.isHttps || it.host in setOf("localhost", "127.0.0.1", "::1"))) { "Invalid service URL" }
}

private fun Response.failure(bytes: ByteArray): HttpError {
    val details = runCatching { codec.parseToJsonElement(bytes.decodeToString()) }.getOrNull()
    val problem = details as? JsonObject
    fun JsonElement?.text() = (this as? JsonPrimitive)?.takeIf { it.isString }?.content
    val reason = (problem?.get("details") as? JsonArray)
        ?.firstNotNullOfOrNull { (it as? JsonObject)?.get("reason").text() }
    val msg = listOf("detail", "message", "error").firstNotNullOfOrNull { problem?.get(it).text() }
    return HttpError(code, reason ?: problem?.get("code").text() ?: "HTTP_$code",
        msg ?: message, details, header("Retry-After"))
}

internal class ServiceHttp(
    baseUrl: String,
    private val accessToken: suspend () -> String?,
    client: OkHttpClient,
//#if appId
    private val appId: String,
//#end
) {
    private val base = endpoint(baseUrl).also { require(it.query == null) }
    private val transport = client.isolated()
    private val files by lazy { client.isolated(transfer = true) }
//#if appId

    init { require(appId.isNotBlank()) { "Ward app ID required" } }

    private val cookieName = "__Host-ward_rt_" + appId.lowercase()
    @Volatile internal var credential: RefreshCredential? = null

    private fun acceptCookie(response: Response) {
        val cookie = Cookie.parseAll(base, response.headers).firstOrNull { it.name == cookieName } ?: return
        credential = if (cookie.secure && cookie.httpOnly && cookie.hostOnly && cookie.path == "/")
            RefreshCredential(cookie.value, cookie.expiresAt).takeIf { it.usable } else null
    }
//#end

    fun url(path: String): HttpUrl = base.newBuilder()
        .encodedPath(base.encodedPath.trimEnd('/') + path).build()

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
        val target = url(path).newBuilder()
        val builder = Request.Builder().header("Accept", "application/json")
        headers.forEach { (name, value) -> builder.header(name, value) }
        if (auth != Auth.PUBLIC) {
            val token = accessToken()?.takeIf { it.isNotEmpty() }
            if (token != null) {
                require(token.none { it.isWhitespace() } &&
                    !serviceKey.containsMatchIn(token)) {
                    "Expected a user access token"
                }
                builder.header("Authorization", "Bearer $token")
            } else if (auth == Auth.USER) {
                throw HttpError(401, "UNAUTHENTICATED", "User token required")
            }
        }

//#if appId
        builder.header("X-Ward-App", appId)
        if (path == "/v1/sessions:refresh" || path == "/v1/sessions:logout") {
            credential?.takeIf { it.usable }?.let { builder.header("Cookie", "$cookieName=${it.token}") }
        }

//#end
        idempotencyKey?.let {
            require(it.isNotBlank()) { "Idempotency key required" }
            builder.header("Idempotency-Key", it)
        }
        val body = if (method == "GET" || method == "DELETE" || bytes != null) {
            for ((name, value) in input) {
                val items = if (value is JsonArray) value else listOf(value)
                for (item in items) {
                    if (item != JsonNull) target.addQueryParameter(name, item.jsonPrimitive.content)
                }
            }
            bytes?.toRequestBody("application/octet-stream".toMediaType())
        } else {
            input.toString().toRequestBody("application/json".toMediaType())
        }
        val request = builder.url(target.build()).method(method, body).build()
        return (if (transfer) files else transport).execute(request, waitMs) { response, data ->
//#if appId
            if (path.startsWith("/v1/sessions:")) acceptCookie(response)
//#end
            when {
                response.code == 304 && previous != null -> previous
                !response.isSuccessful -> throw response.failure(data)
                T::class == Unit::class -> Unit as T
                T::class == ByteArray::class -> data as T
                else -> try {
                    codec.decodeFromString<T>(if (data.isEmpty()) "{}" else data.decodeToString())
                } catch (_: SerializationException) {
                    throw HttpError(response.code, "INVALID_JSON", "Invalid service response")
                }
            }
        }
    }
}

internal fun OkHttpClient.isolated(transfer: Boolean = false): OkHttpClient = newBuilder()
    .followRedirects(false)
    .followSslRedirects(false)
    .cookieJar(CookieJar.NO_COOKIES)
    .authenticator(Authenticator.NONE)
    .retryOnConnectionFailure(false)
    .apply { if (!transfer && callTimeoutMillis == 0) bounded() }
    .build()

// File transfers have no total limit, only OkHttp's limits on silence. For the rest, the same limit as the TypeScript and Swift clients. A client with its own call timeout keeps its settings.
private fun OkHttpClient.Builder.bounded() =
    callTimeout(30, TimeUnit.SECONDS).readTimeout(0, TimeUnit.SECONDS).writeTimeout(0, TimeUnit.SECONDS)

// Read and decode on OkHttp's worker. Cancellation interrupts even an in-flight body read.
internal suspend fun <T> OkHttpClient.execute(request: Request, waitMs: Long = 0, decode: (Response, ByteArray) -> T): T =
    suspendCancellableCoroutine { continuation ->
        val call = newCall(request)
        // The server may hold a long poll that much longer.
        if (waitMs > 0) call.timeout().timeout(callTimeoutMillis + waitMs, TimeUnit.MILLISECONDS)
        continuation.invokeOnCancellation { call.cancel() }
        call.enqueue(object : Callback {
            override fun onFailure(call: Call, e: IOException) {
                continuation.resumeWith(Result.failure(e))
            }

            override fun onResponse(call: Call, response: Response) {
                continuation.resumeWith(runCatching {
                    response.use {
                        decode(it, it.body.bytes())
                    }
                })
            }
        })
    }
