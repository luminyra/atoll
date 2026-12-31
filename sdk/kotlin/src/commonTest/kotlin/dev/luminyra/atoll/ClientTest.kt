package dev.luminyra.atoll

import io.ktor.client.HttpClient
import io.ktor.client.engine.mock.MockEngine
import io.ktor.client.engine.mock.respond
import io.ktor.client.plugins.HttpTimeoutCapability
import io.ktor.client.plugins.HttpTimeoutConfig
import kotlin.test.*
import kotlinx.coroutines.runBlocking

class ClientTest {
    private val base = "https://api.test/gateway"

    @Test fun rejectServiceCredentialsBeforeTransport() = runBlocking {
        val client = mock { error("Unexpected transport call") }
        for (token in listOf("sk_test", "ward_sk_test", "till_sk_test", "parley_sk_test", "berth_enroll_x", "my-app_enroll_x", "mk_bad", "a b")) {
            val http = ServiceHttp(base, { token }, client)
            assertFailsWith<IllegalArgumentException> { http.request<Unit>("GET", "/test") }
        }
    }

    @Test fun readErrorDetailsAndBackoff() = runBlocking {
        val client = mock {
            Reply("""{"message":"slow","details":[{"reason":"LIMIT"}]}""", 429, "Retry-After" to "10")
        }
        val http = ServiceHttp(base, { "user" }, client)
        val error = assertFailsWith<HttpError> { http.request<Unit>("GET", "/test") }
        assertEquals(429, error.status)
        assertEquals("LIMIT", error.code)
        assertEquals("10", error.retryAfter)
    }

    @Test fun filesAndIdempotentCommands() = runBlocking {
        val requests = mutableListOf<Sent>()
        val client = AtollClient(base, { "user" }, mock {
            requests += it
            when (it.method) {
                "POST" -> Reply("""{"id":"c","state":"running","timeout_seconds":15,"created_at":"t"}""")
                "GET" -> Reply("abc")
                else -> Reply("", 204)
            }
        })
        client.upload("id", "a/b & c", "abc".encodeToByteArray())
        assertEquals("abc", requests.first().body)
        assertEquals("a/b & c", requests.first().url.parameters["path"])
        assertEquals("abc", client.download("id", "a/b & c").decodeToString())
        assertFailsWith<IllegalArgumentException> { client.createLease(AtollOrder("test"), "") }
        client.start("id", AtollRun("pwd"), "same-key")
        assertEquals("same-key", requests.last().headers["Idempotency-Key"])
    }

    @Test fun resumeOutputByByteAndRejectSkippedData() = runBlocking {
        val cursors = mutableListOf<String?>()
        val client = AtollClient(base, { "user" }, mock {
            cursors += it.url.parameters["cursor"]
            check(it.url.parameters["wait"] == "30s")
            when (cursors.size) {
                1 -> Reply("""{"data":"YWJj","cursor":8,"done":false}""")
                2 -> Reply("""{"cursor":8,"done":true}""")
                else -> Reply("""{"cursor":9,"done":true}""")
            }
        })
        val chunks = mutableListOf<OutputChunk>()
        client.outputFlow("lease", "cmd", 5).collect { chunks += it }
        assertEquals("abc", chunks.first().bytes.decodeToString())
        assertTrue(chunks.last().done)
        assertEquals(listOf<String?>("5", "8"), cursors)
        assertFailsWith<IllegalStateException> { client.outputFlow("lease", "cmd", 8).collect {} }
        Unit
    }

    @Test fun cancelOnAbortIsOptIn() = runBlocking {
        var canceled = 0
        val client = AtollClient(base, { "user" }, mock {
            if (it.url.encodedPath.endsWith("/cancel")) canceled++
            Reply("""{"id":"c","state":"running","timeout_seconds":30,"created_at":"now"}""")
        })
        for (optIn in listOf(false, true)) {
            assertFailsWith<kotlinx.coroutines.TimeoutCancellationException> {
                client.awaitCommand("l", "c", timeoutMillis = 30, cancelOnAbort = optIn)
            }
            assertEquals(if (optIn) 1 else 0, canceled)
        }
    }

    @Test fun waitThroughStartupAndReturnFailure() = runBlocking {
        var polls = 0
        val client = AtollClient(base, { "user" }, mock {
            val state = if (++polls == 1) "starting" else "failed"
            Reply("""{"id":"c","state":"$state","timeout_seconds":30,"created_at":"now"}""")
        })
        assertEquals("failed", client.awaitCommand("l", "c").state)
        assertEquals(2, polls)
    }

    @Test fun limitsRequestsButNotFiles() = runBlocking {
        val limits = mutableListOf<Long?>()
        val client = AtollClient(base, { "user" }, HttpClient(MockEngine {
            limits += it.getCapabilityOrNull(HttpTimeoutCapability)?.requestTimeoutMillis
            respond("""{"id":"c","state":"running","timeout_seconds":15,"created_at":"t"}""")
        }))
        client.command("l", "c")
        client.command("l", "c", "30s")
        client.upload("l", "/f", byteArrayOf(1))
        client.download("l", "/f")
        val unlimited = HttpTimeoutConfig.INFINITE_TIMEOUT_MS
        assertEquals(listOf<Long?>(30_000, 60_000, unlimited, unlimited), limits)
    }
}
