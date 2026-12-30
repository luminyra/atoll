import Foundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif
import Testing
import LuminyraAtoll

private let base = URL(string: "https://gateway.test/api/")!

@Test func requestBinding() async throws {
    let client = try AtollClient(baseURL: base, accessToken: { "user" }, transport: { request in
        #expect(request.httpMethod == "GET")
        #expect(request.url?.absoluteString == base.absoluteString + "v1/leases/abc/commands/c/output?cursor=21&wait=a%2Bb")
        #expect(request.value(forHTTPHeaderField: "Authorization") == "Bearer user")
        #expect(request.httpBody == nil)
        return (Data(#"{"cursor":24,"done":true}"#.utf8), HTTPURLResponse(url: base, statusCode: 200, httpVersion: nil, headerFields: nil)!)
    })
    _ = try await client.output(id: "abc", cid: "c", cursor: 21, wait: "a+b")
}

@Test func rejectsUnsafeCredentials() async throws {
    #expect(throws: Atoll.ClientError.self) {
        _ = try AtollClient(baseURL: URL(string: "http://example.test/")!, accessToken: { nil })
    }
    for token in ["", "sk_x", "till_sk_x", "ward_sk_x", "parley_sk_x", "berth_enroll_x", "my-app_enroll_x", "Bearer bad", "x\r\ny"] {
        let client = try AtollClient(baseURL: base, accessToken: { token }, transport: { _ in
            Issue.record("Unexpected network call")
            throw CancellationError()
        })
        await #expect(throws: Atoll.ClientError.self) {
            _ = try await client.output(id: "abc", cid: "c", cursor: 21, wait: "a+b")
        }
    }
}

@Test func errorDetails() async throws {
    let client = try AtollClient(baseURL: base, accessToken: { "user" }, transport: { _ in
        let response = HTTPURLResponse(url: base, statusCode: 429, httpVersion: nil, headerFields: ["Retry-After": "7"])!
        return (Data(#"{"details":[{"reason":"RATE_LIMITED"}]}"#.utf8), response)
    })
    do {
        _ = try await client.output(id: "abc", cid: "c", cursor: 21, wait: "a+b")
        Issue.record("Expected HTTP error")
    } catch let error as Atoll.HTTPError {
        #expect(error.code == "RATE_LIMITED")
        #expect(error.status == 429)
        #expect(error.retryAfter == "7")
    }
}

@Test func resumesAndChecksOutputCursor() async throws {
    let client = try AtollClient(baseURL: base, accessToken: { "user" }, transport: { request in
        let first = request.url?.query == "cursor=3&wait=30s"
        let payload = first ? #"{"data":"YQ==","cursor":4,"done":false}"# : #"{"cursor":4,"done":true}"#
        return (Data(payload.utf8), HTTPURLResponse(url: base, statusCode: 200, httpVersion: nil, headerFields: nil)!)
    })
    var seen = [Int]()
    for try await chunk in try client.outputStream(id: "l", cid: "c", cursor: 3) { seen.append(chunk.cursor) }
    #expect(seen == [4, 4])
    await #expect(throws: Atoll.ClientError.self) {
        for try await _ in try client.outputStream(id: "l", cid: "c", cursor: 9) {}
    }
}

@Test func waitTimeoutDoesNotCancelRemoteCommand() async throws {
    let client = try AtollClient(baseURL: base, accessToken: { "user" }, transport: { request in
        #expect(request.httpMethod == "GET")
        try await Task.sleep(for: .seconds(10))
        throw CancellationError()
    })
    await #expect(throws: Atoll.WaitError.self) {
        _ = try await client.waitForCommand(id: "l", cid: "c", timeout: .milliseconds(20))
    }
}

@Test func explicitRemoteCancel() async throws {
    let client = try AtollClient(baseURL: base, accessToken: { "user" }, transport: { request in
        #expect(request.httpMethod == "POST")
        #expect(request.url?.path.hasSuffix("/commands/c/cancel") == true)
        return (Data(#"{"id":"c","state":"canceled","timeout_seconds":60,"created_at":"now"}"#.utf8), HTTPURLResponse(url: base, statusCode: 200, httpVersion: nil, headerFields: nil)!)
    })
    let command = try await client.cancel(id: "l", cid: "c")
    #expect(command.state == "canceled")
}

private actor States {
    private var remaining: [String]
    init(_ states: [String]) { remaining = states }
    var left: Int { remaining.count }
    func next() -> String { remaining.removeFirst() }
}

@Test func waitForLeasePassesThroughQueuedAndStarting() async throws {
    let states = States(["queued", "queued", "starting", "running"])
    let client = try AtollClient(baseURL: base, accessToken: { "user" }, transport: { request in
        #expect(request.httpMethod == "GET")
        let lease = """
        {"id":"l","template":"t","version":1,"state":"\(await states.next())","cpu":1,"memory_mib":1,
         "created_at":"now","expires_at":"later","max_expires_at":"later"}
        """
        return (Data(lease.utf8), HTTPURLResponse(url: base, statusCode: 200, httpVersion: nil, headerFields: nil)!)
    })
    let lease = try await client.waitForLease(id: "l", timeout: .seconds(10))
    #expect(lease.state == "running")
    #expect(await states.left == 0)
}

@Test func longPollsGetTheirWaitOnTopOfTheLimit() async throws {
    let client = try AtollClient(baseURL: base, accessToken: { "user" }, transport: { request in
        #expect(request.timeoutInterval == (request.url?.query == "wait=30s" ? 60 : 30))
        let payload = #"{"id":"c","state":"running","timeout_seconds":15,"created_at":"t"}"#
        return (Data(payload.utf8), HTTPURLResponse(url: base, statusCode: 200, httpVersion: nil, headerFields: nil)!)
    })
    _ = try await client.command(id: "l", cid: "c")
    _ = try await client.command(id: "l", cid: "c", wait: "30s")
}
