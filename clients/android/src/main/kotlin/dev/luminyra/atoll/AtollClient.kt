package dev.luminyra.atoll

import kotlinx.serialization.json.*
import okhttp3.OkHttpClient
import java.util.concurrent.TimeUnit

class AtollClient(
    baseUrl: String,
    accessToken: suspend () -> String?,
    // The server may keep a long poll open for 30 seconds.
    httpClient: OkHttpClient = OkHttpClient.Builder().readTimeout(45, TimeUnit.SECONDS).build(),
) {
    private val http = ServiceHttp(baseUrl, accessToken, httpClient)
    private val path = "/v1/leases"
    private fun leasePath(id: String) = "$path/" + segment(id)
    private fun commandPath(id: String, cid: String) = leasePath(id) + "/commands/" + segment(cid)
    private fun fileQuery(path: String) = buildJsonObject { put("path", path) }

    suspend fun templates(): AtollTemplates = http.request("GET", "/v1/templates")

    suspend fun createLease(order: AtollOrder, idempotencyKey: String): AtollLease =
        http.request("POST", path, json(order), idempotencyKey = idempotencyKey)

    suspend fun leases(active: Boolean? = null): AtollLeases {
        val result = http.request<AtollLeases>("GET", path, buildJsonObject { put("active", active) })
        check(active != true || result.activeOnly == true) { "Active-only filter unconfirmed" }
        return result
    }

    suspend fun lease(id: String, wait: String? = null): AtollLease =
        http.request("GET", leasePath(id), buildJsonObject { put("wait", wait) })

    suspend fun stats(id: String): AtollStats = http.request("GET", leasePath(id) + "/stats")

    suspend fun stop(id: String): Unit = http.request("DELETE", leasePath(id))

    suspend fun extend(id: String, ttlSeconds: Long): AtollLease =
        http.request("POST", leasePath(id) + "/extend", buildJsonObject { put("ttl_seconds", ttlSeconds) })

    suspend fun start(id: String, run: AtollRun, idempotencyKey: String): AtollCommand =
        http.request("POST", leasePath(id) + "/commands", json(run), idempotencyKey = idempotencyKey)

    suspend fun commands(id: String): AtollCommands = http.request("GET", leasePath(id) + "/commands")

    suspend fun command(id: String, cid: String, wait: String? = null): AtollCommand =
        http.request("GET", commandPath(id, cid), buildJsonObject { put("wait", wait) })

    /** Data is base64. Pass cursor back until done. */
    suspend fun output(id: String, cid: String, cursor: Long = 0, wait: String? = null): AtollOutput =
        http.request("GET", commandPath(id, cid) + "/output", buildJsonObject {
            put("cursor", cursor)
            put("wait", wait)
        })

    suspend fun cancel(id: String, cid: String): AtollCommand =
        http.request("POST", commandPath(id, cid) + "/cancel")

    suspend fun upload(id: String, path: String, bytes: ByteArray): Unit =
        http.request("PUT", leasePath(id) + "/files", fileQuery(path), bytes = bytes)

    suspend fun download(id: String, path: String): ByteArray =
        http.request("GET", leasePath(id) + "/files", fileQuery(path))

    suspend fun remove(id: String, path: String): Unit =
        http.request("DELETE", leasePath(id) + "/files", fileQuery(path))

    suspend fun files(id: String, dir: String): AtollFiles =
        http.request("GET", leasePath(id) + "/files/list", buildJsonObject { put("dir", dir) })

    suspend fun realPath(id: String, path: String): AtollRealPath =
        http.request("GET", leasePath(id) + "/files/real", fileQuery(path))

    /** The returned URL grants access. Do not log it. */
    suspend fun openPreview(id: String, port: Int, ttlSeconds: Long? = null): AtollOpenPreview =
        http.request("POST", leasePath(id) + "/previews", buildJsonObject {
            put("port", port)
            ttlSeconds?.let { put("ttl_seconds", it) }
        })

    suspend fun previews(id: String): AtollPreviews = http.request("GET", leasePath(id) + "/previews")

    suspend fun closePreview(id: String, pid: String): Unit =
        http.request("DELETE", leasePath(id) + "/previews/" + segment(pid))
}
