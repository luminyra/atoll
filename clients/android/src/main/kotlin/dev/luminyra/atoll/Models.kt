package dev.luminyra.atoll

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.*

@Serializable
data class AtollOffer(
    val name: String,
    val version: Long,
    val cpu: Long,
    @SerialName("memory_mib") val memoryMib: Long,
    @SerialName("disk_mib") val diskMib: Long? = null,
    @SerialName("default_ttl_seconds") val defaultTtlSeconds: Long,
    @SerialName("max_ttl_seconds") val maxTtlSeconds: Long,
    @SerialName("public") val isPublic: Boolean,
    val domains: List<String> = emptyList(),
    val previews: Boolean,
    val credentials: List<AtollCredential> = emptyList(),
) {
    override fun toString(): String = "AtollOffer([redacted])"
}

@Serializable
data class AtollCredential(
    val name: String,
    val host: String,
    val methods: List<String> = emptyList(),
    val paths: List<String> = emptyList(),
    val header: String,
    val scheme: String,
) {
    override fun toString(): String = "AtollCredential([redacted])"
}

@Serializable
data class AtollLease(
    val id: String,
    val template: String,
    val version: Long,
    val state: String,
    @SerialName("end_reason") val endReason: String? = null,
    val cpu: Long,
    @SerialName("memory_mib") val memoryMib: Long,
    @SerialName("disk_mib") val diskMib: Long? = null,
    @SerialName("created_at") val createdAt: String,
    @SerialName("started_at") val startedAt: String? = null,
    @SerialName("ended_at") val endedAt: String? = null,
    @SerialName("expires_at") val expiresAt: String,
    @SerialName("max_expires_at") val maxExpiresAt: String,
) {
    override fun toString(): String = "AtollLease([redacted])"
}

@Serializable
data class AtollOrder(
    val template: String,
    @SerialName("ttl_seconds") val ttlSeconds: Long? = null,
    val env: Map<String, String>? = null,
) {
    override fun toString(): String = "AtollOrder([redacted])"
}

@Serializable
data class AtollCommand(
    val id: String,
    val state: String,
    val reason: String? = null,
    @SerialName("exit_code") val exitCode: Long? = null,
    @SerialName("timeout_seconds") val timeoutSeconds: Long,
    @SerialName("created_at") val createdAt: String,
    @SerialName("started_at") val startedAt: String? = null,
    @SerialName("finished_at") val finishedAt: String? = null,
) {
    override fun toString(): String = "AtollCommand([redacted])"
}

@Serializable
data class AtollRun(
    val command: String,
    val dir: String? = null,
    val env: Map<String, String>? = null,
    @SerialName("timeout_seconds") val timeoutSeconds: Long? = null,
) {
    override fun toString(): String = "AtollRun([redacted])"
}

@Serializable
data class AtollOutput(
    val data: String? = null,
    val cursor: Long,
    val done: Boolean,
) {
    override fun toString(): String = "AtollOutput([redacted])"
}

@Serializable
data class AtollFile(
    val path: String,
    val dir: Boolean,
    val size: Long,
    @SerialName("modified_at") val modifiedAt: String,
) {
    override fun toString(): String = "AtollFile([redacted])"
}

@Serializable
data class AtollStats(
    val at: String,
    val cpu: Double? = null,
    val cpuLimit: Double,
    val memory: Long,
    val memoryLimit: Long,
    val pids: Long,
    val readBytes: Long,
    val writeBytes: Long,
) {
    override fun toString(): String = "AtollStats([redacted])"
}

@Serializable
data class AtollPreview(
    val id: String,
    val port: Long,
    val url: String? = null,
    @SerialName("created_at") val createdAt: String,
    @SerialName("expires_at") val expiresAt: String,
) {
    override fun toString(): String = "AtollPreview([redacted])"
}

@Serializable
data class AtollTemplates(
    val templates: List<AtollOffer> = emptyList(),
) {
    override fun toString(): String = "AtollTemplates([redacted])"
}

@Serializable
data class AtollLeases(
    val leases: List<AtollLease> = emptyList(),
    @SerialName("active_only") val activeOnly: Boolean? = null,
) {
    override fun toString(): String = "AtollLeases([redacted])"
}

@Serializable
data class AtollCommands(
    val commands: List<AtollCommand> = emptyList(),
) {
    override fun toString(): String = "AtollCommands([redacted])"
}

@Serializable
data class AtollFiles(
    val files: List<AtollFile> = emptyList(),
) {
    override fun toString(): String = "AtollFiles([redacted])"
}

@Serializable
data class AtollRealPath(
    val path: String,
) {
    override fun toString(): String = "AtollRealPath([redacted])"
}

@Serializable
data class AtollPreviews(
    val mode: String,
    val previews: List<AtollPreview> = emptyList(),
) {
    override fun toString(): String = "AtollPreviews([redacted])"
}

@Serializable
data class AtollOpenPreview(
    val id: String,
    val port: Long,
    val url: String,
    val mode: String,
    @SerialName("created_at") val createdAt: String,
    @SerialName("expires_at") val expiresAt: String,
) {
    override fun toString(): String = "AtollOpenPreview([redacted])"
}
