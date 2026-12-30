import Foundation

extension AtollClient {
    public func templates() async throws -> Atoll.Templates {
        try await request("GET", "/v1/templates")
    }

    public func createLease(_ order: Atoll.Order, idempotencyKey: String) async throws -> Atoll.Lease {
        try await request("POST", "/v1/leases", order, headers: ["Idempotency-Key": idempotencyKey])
    }

    public func leases(active: Bool? = nil) async throws -> Atoll.Leases {
        let page: Atoll.Leases = try await request("GET", "/v1/leases", ["active": active].compactMapValues { $0 })
        guard active != true || page.activeOnly == true else { throw Atoll.ClientError.invalidResponse }
        return page
    }

    private func leasePath(_ id: String) throws -> String {
        try "/v1/leases/" + segment(id)
    }

    public func lease(id: String, wait: String? = nil) async throws -> Atoll.Lease {
        try await request("GET", leasePath(id), ["wait": wait].compactMapValues { $0 })
    }

    public func stats(id: String) async throws -> Atoll.Stats {
        try await request("GET", leasePath(id) + "/stats")
    }

    public func stop(id: String) async throws {
        _ = try await raw("DELETE", leasePath(id))
    }

    public func extend(id: String, ttlSeconds: Int) async throws -> Atoll.Lease {
        try await request("POST", leasePath(id) + "/extend", ["ttl_seconds": ttlSeconds])
    }

    public func start(id: String, run: Atoll.Run, idempotencyKey: String) async throws -> Atoll.Command {
        try await request("POST", leasePath(id) + "/commands", run, headers: ["Idempotency-Key": idempotencyKey])
    }

    public func commands(id: String) async throws -> Atoll.Commands {
        try await request("GET", leasePath(id) + "/commands")
    }

    private func commandPath(_ id: String, _ cid: String) throws -> String {
        try leasePath(id) + "/commands/" + segment(cid)
    }

    public func command(id: String, cid: String, wait: String? = nil) async throws -> Atoll.Command {
        try await request("GET", commandPath(id, cid), ["wait": wait].compactMapValues { $0 })
    }

    public func output(id: String, cid: String, cursor: Int = 0, wait: String? = nil) async throws -> Atoll.Output {
        try await request("GET", commandPath(id, cid) + "/output", Atoll.OutputQuery(cursor: cursor, wait: wait))
    }

    public func cancel(id: String, cid: String) async throws -> Atoll.Command {
        try await request("POST", commandPath(id, cid) + "/cancel")
    }

    public func upload(id: String, path: String, bytes: Data) async throws {
        _ = try await raw("PUT", leasePath(id) + "/files", ["path": path], bytes: bytes)
    }

    public func download(id: String, path: String) async throws -> Data {
        try await raw("GET", leasePath(id) + "/files", ["path": path]).0
    }

    public func remove(id: String, path: String) async throws {
        _ = try await raw("DELETE", leasePath(id) + "/files", ["path": path])
    }

    public func files(id: String, dir: String) async throws -> Atoll.Files {
        try await request("GET", leasePath(id) + "/files/list", ["dir": dir])
    }

    public func realPath(id: String, path: String) async throws -> Atoll.Path {
        try await request("GET", leasePath(id) + "/files/real", ["path": path])
    }

    /// The returned URL grants access. Do not log or persist it.
    public func openPreview(id: String, port: Int, ttlSeconds: Int? = nil) async throws -> Atoll.OpenPreview {
        try await request("POST", leasePath(id) + "/previews", Atoll.PreviewRequest(port: port, ttlSeconds: ttlSeconds))
    }

    public func previews(id: String) async throws -> Atoll.Previews {
        try await request("GET", leasePath(id) + "/previews")
    }

    public func closePreview(id: String, pid: String) async throws {
        _ = try await raw("DELETE", leasePath(id) + "/previews/" + segment(pid))
    }
}
