package dev.luminyra.atoll

import kotlin.io.encoding.Base64
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeout

/** Wait through creation. Inspect state before using the lease, as it may have ended. */
suspend fun AtollClient.awaitLease(id: String, timeoutMillis: Long = 120_000): AtollLease =
    withTimeout(timeoutMillis) {
        var current = lease(id, "30s")
        while (current.state == "queued" || current.state == "starting") {
            check(current.id == id)
            delay(100)
            current = lease(id, "30s")
        }
        check(current.id == id)
        current
    }

/** No command is started or retried here. Cancellation normally only stops the wait. */
suspend fun AtollClient.awaitCommand(
    id: String, cid: String, timeoutMillis: Long = 300_000, cancelOnAbort: Boolean = false,
): AtollCommand {
    require(timeoutMillis > 0)
    return try {
        withTimeout(timeoutMillis) {
            var current = command(id, cid, "30s")
            while (current.state == "starting" || current.state == "running") {
                check(current.id == cid)
                delay(100)
                current = command(id, cid, "30s")
            }
            check(current.id == cid)
            current
        }
    } catch (canceled: CancellationException) {
        if (cancelOnAbort) withContext(NonCancellable) {
            runCatching { withTimeout(5_000) { cancel(id, cid) } }
                .exceptionOrNull()?.let { canceled.addSuppressed(it) }
        }
        throw canceled
    }
}

class OutputChunk(val bytes: ByteArray, val cursor: Long, val done: Boolean)

/** Cold stream. Persist cursor only after consuming bytes. The final chunk may be empty. */
fun AtollClient.outputFlow(
    id: String, cid: String, cursor: Long = 0,
): Flow<OutputChunk> = flow {
    require(cursor >= 0)
    var position = cursor
    do {
        val page = output(id, cid, position, "30s")
        val bytes = Base64.decode(page.data.orEmpty())
        check(page.cursor >= position && page.cursor - position == bytes.size.toLong()) {
            "Output cursor does not match decoded bytes"
        }
        if (bytes.isNotEmpty() || page.done) emit(OutputChunk(bytes, page.cursor, page.done))
        else delay(100)
        position = page.cursor
    } while (!page.done)
}
