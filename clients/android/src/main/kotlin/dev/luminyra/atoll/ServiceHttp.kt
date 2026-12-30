package dev.luminyra.atoll

import java.io.IOException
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
) {
    private val base = endpoint(baseUrl).also { require(it.query == null) }
    private val transport = client.newBuilder()
        .followRedirects(false)
        .followSslRedirects(false)
        .cookieJar(CookieJar.NO_COOKIES)
        .authenticator(Authenticator.NONE)
        .retryOnConnectionFailure(false)
        .build()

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
    ): T {
        val target = url(path).newBuilder()
        val builder = Request.Builder().header("Accept", "application/json")
        headers.forEach { (name, value) -> builder.header(name, value) }
        if (auth != Auth.PUBLIC) {
            val token = accessToken()?.takeIf { it.isNotEmpty() }
            if (token != null) {
                require(token.none { it.isWhitespace() } &&
                    !Regex("^[a-zA-Z0-9]+_(sk|rk|mk|mo)_").containsMatchIn(token) &&
                    listOf("sk_", "rk_", "mk_", "mo_", "enroll_", "-----BEGIN").none(token::startsWith)) {
                    "Expected a user access token"
                }
                builder.header("Authorization", "Bearer $token")
            } else if (auth == Auth.USER) {
                throw HttpError(401, "UNAUTHENTICATED", "User token required")
            }
        }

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
        return execute(request) { response, data ->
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

    // Read and decode on OkHttp's worker. Cancellation interrupts even an in-flight body read.
    suspend fun <T> execute(request: Request, decode: (Response, ByteArray) -> T): T =
        suspendCancellableCoroutine { continuation ->
            val call = transport.newCall(request)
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
}
