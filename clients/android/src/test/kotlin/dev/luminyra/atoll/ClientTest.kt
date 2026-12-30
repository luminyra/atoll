package dev.luminyra.atoll

import kotlin.test.*
import kotlinx.coroutines.runBlocking
import okhttp3.*
import okhttp3.ResponseBody.Companion.toResponseBody
import okio.Buffer

class ClientTest {
    private val base = "https://api.test/gateway"
    private fun mock(handler: (Request) -> Response) = OkHttpClient.Builder()
        .addInterceptor { handler(it.request()) }.build()

    private fun Request.reply(json: String = "{}", status: Int = 200) = Response.Builder()
        .request(this).protocol(Protocol.HTTP_1_1).code(status).message("test")
        .body(json.toResponseBody()).build()

    private fun Request.text() = Buffer().also { body!!.writeTo(it) }.readUtf8()

    @Test fun rejectServiceCredentialsBeforeTransport() = runBlocking {
        val client = mock { error("Unexpected transport call") }
        for (token in listOf("sk_test", "ward_sk_test", "till_sk_test", "parley_sk_test", "berth_enroll_x", "my-app_enroll_x", "mk_bad", "a b")) {
            val http = ServiceHttp(base, { token }, client)
            assertFailsWith<IllegalArgumentException> { http.request<Unit>("GET", "/test") }
        }
    }

    @Test fun readErrorDetailsAndBackoff() = runBlocking {
        val client = mock {
            it.reply("""{"message":"slow","details":[{"reason":"LIMIT"}]}""", 429)
                .newBuilder().header("Retry-After", "10").build()
        }
        val http = ServiceHttp(base, { "user" }, client)
        val error = assertFailsWith<HttpError> { http.request<Unit>("GET", "/test") }
        assertEquals(429, error.status)
        assertEquals("LIMIT", error.code)
        assertEquals("10", error.retryAfter)
    }

    @Test fun filesAndIdempotentCommands() = runBlocking {
        val requests = mutableListOf<Request>()
        val client = AtollClient(base, { "user" }, mock {
            requests += it
            when (it.method) {
                "POST" -> it.reply("""{"id":"c","state":"running","timeout_seconds":15,"created_at":"t"}""")
                "GET" -> it.reply("abc")
                else -> it.reply("", 204)
            }
        })
        client.upload("id", "a/b & c", "abc".encodeToByteArray())
        assertEquals("abc", requests.first().text())
        assertEquals("a/b & c", requests.first().url.queryParameter("path"))
        assertEquals("abc", client.download("id", "a/b & c").decodeToString())
        assertFailsWith<IllegalArgumentException> { client.createLease(AtollOrder("test"), "") }
        client.start("id", AtollRun("pwd"), "same-key")
        assertEquals("same-key", requests.last().header("Idempotency-Key"))
    }

    @Test fun resumeOutputByByteAndRejectSkippedData() = runBlocking {
        val cursors = mutableListOf<String?>()
        val client = AtollClient(base, { "user" }, mock {
            cursors += it.url.queryParameter("cursor")
            check(it.url.queryParameter("wait") == "30s")
            when (cursors.size) {
                1 -> it.reply("""{"data":"YWJj","cursor":8,"done":false}""")
                2 -> it.reply("""{"cursor":8,"done":true}""")
                else -> it.reply("""{"cursor":9,"done":true}""")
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
            it.reply("""{"id":"c","state":"running","timeout_seconds":30,"created_at":"now"}""")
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
            it.reply("""{"id":"c","state":"$state","timeout_seconds":30,"created_at":"now"}""")
        })
        assertEquals("failed", client.awaitCommand("l", "c").state)
        assertEquals(2, polls)
    }

    @Test fun limitsRequestsButNotFiles() = runBlocking {
        val limits = mutableListOf<Long>()
        fun record(builder: OkHttpClient.Builder) = builder.addInterceptor {
            limits += it.call().timeout().timeoutNanos() / 1_000_000_000
            it.request().reply("""{"id":"c","state":"running","timeout_seconds":15,"created_at":"t"}""")
        }.build()
        val client = AtollClient(base, { "user" }, record(OkHttpClient.Builder()))
        client.command("l", "c")
        client.command("l", "c", "30s")
        client.upload("l", "/f", byteArrayOf(1))
        client.download("l", "/f")
        AtollClient(base, { "user" }, record(OkHttpClient.Builder().callTimeout(java.time.Duration.ofSeconds(5)))).command("l", "c")
        assertEquals(listOf(30L, 60L, 0L, 0L, 5L), limits)
    }
}
