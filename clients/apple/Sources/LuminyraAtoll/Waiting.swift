import Foundation

extension Atoll {
    public enum WaitError: Error { case timedOut }
}

private func bounded<T: Sendable>(
    _ timeout: Duration, _ operation: @escaping @Sendable () async throws -> T
) async throws -> T {
    guard timeout > .zero else { throw Atoll.ClientError.invalidInput }
    try Task.checkCancellation()
    return try await withThrowingTaskGroup(of: T.self) { group in
        defer { group.cancelAll() }
        group.addTask(operation: operation)
        group.addTask {
            try await Task.sleep(for: timeout)
            throw Atoll.WaitError.timedOut
        }
        guard let value = try await group.next() else { throw CancellationError() }
        try Task.checkCancellation()
        return value
    }
}

extension AtollClient {
    /// Wait until provisioning settles. Check the returned state before starting work.
    public func waitForLease(id: String, timeout: Duration = .seconds(120)) async throws -> Atoll.Lease {
        try await bounded(timeout) {
            while true {
                try Task.checkCancellation()
                let result = try await lease(id: id, wait: "30s")
                guard result.id == id else { throw Atoll.ClientError.invalidResponse }
                if !["starting", "pending"].contains(result.state) { return result }
                try await Task.sleep(for: .milliseconds(100))
            }
        }
    }

    public func waitForCommand(
        id: String, cid: String, timeout: Duration = .seconds(600)
    ) async throws -> Atoll.Command {
        try await bounded(timeout) {
            while true {
                try Task.checkCancellation()
                let result = try await command(id: id, cid: cid, wait: "30s")
                guard result.id == cid else { throw Atoll.ClientError.invalidResponse }
                if !["starting", "running"].contains(result.state) { return result }
                try await Task.sleep(for: .milliseconds(100))
            }
        }
    }

    /// Pull-based single-consumer stream. Save each cursor after consuming its bytes.
    public func outputStream(id: String, cid: String, cursor: Int = 0) throws -> AsyncThrowingStream<Atoll.Output, Error> {
        guard cursor >= 0 else { throw Atoll.ClientError.invalidInput }
        let reader = OutputReader(cursor: cursor)
        return AsyncThrowingStream(unfolding: {
            try await reader.read(client: self, id: id, cid: cid)
        })
    }
}

private actor OutputReader {
    private var cursor: Int
    private var done = false
    private var reading = false

    init(cursor: Int) { self.cursor = cursor }

    func read(client: AtollClient, id: String, cid: String) async throws -> Atoll.Output? {
        guard !done else { return nil }
        guard !reading else { throw Atoll.ClientError.invalidInput }
        reading = true
        defer { reading = false }
        while true {
            try Task.checkCancellation()
            let chunk = try await client.output(id: id, cid: cid, cursor: cursor, wait: "30s")
            try Task.checkCancellation()
            guard chunk.cursor >= cursor, chunk.cursor - cursor == (chunk.data?.count ?? 0)
            else { throw Atoll.ClientError.invalidResponse }
            if chunk.done || chunk.cursor > cursor {
                cursor = chunk.cursor
                done = chunk.done
                return chunk
            }
            try await Task.sleep(for: .milliseconds(100))
        }
    }
}
