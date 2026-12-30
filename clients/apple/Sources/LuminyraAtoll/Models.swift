import Foundation

extension Atoll {
    public struct Offer: Codable, Sendable {
        public var name: String
        public var version: Int
        public var cpu: Int
        public var memoryMib: Int
        public var diskMib: Int?
        public var defaultTtlSeconds: Int
        public var maxTtlSeconds: Int
        public var `public`: Bool
        public var domains: [String]
        public var previews: Bool
        public var credentials: [Credential]

        public init(
            name: String,
            version: Int,
            cpu: Int,
            memoryMib: Int,
            diskMib: Int? = nil,
            defaultTtlSeconds: Int,
            maxTtlSeconds: Int,
            `public`: Bool,
            domains: [String],
            previews: Bool,
            credentials: [Credential]
        ) {
            self.name = name
            self.version = version
            self.cpu = cpu
            self.memoryMib = memoryMib
            self.diskMib = diskMib
            self.defaultTtlSeconds = defaultTtlSeconds
            self.maxTtlSeconds = maxTtlSeconds
            self.public = `public`
            self.domains = domains
            self.previews = previews
            self.credentials = credentials
        }

        private enum CodingKeys: String, CodingKey {
            case name
            case version
            case cpu
            case memoryMib = "memory_mib"
            case diskMib = "disk_mib"
            case defaultTtlSeconds = "default_ttl_seconds"
            case maxTtlSeconds = "max_ttl_seconds"
            case `public`
            case domains
            case previews
            case credentials
        }
    }

    public struct Credential: Codable, Sendable {
        public var name: String
        public var host: String
        public var methods: [String]
        public var paths: [String]
        public var header: String
        public var scheme: String

        public init(
            name: String,
            host: String,
            methods: [String],
            paths: [String],
            header: String,
            scheme: String
        ) {
            self.name = name
            self.host = host
            self.methods = methods
            self.paths = paths
            self.header = header
            self.scheme = scheme
        }
    }

    public struct Lease: Codable, Sendable {
        public var id: String
        public var template: String
        public var version: Int
        public var state: String
        public var endReason: String?
        public var cpu: Int
        public var memoryMib: Int
        public var diskMib: Int?
        public var createdAt: String
        public var startedAt: String?
        public var endedAt: String?
        public var expiresAt: String
        public var maxExpiresAt: String

        public init(
            id: String,
            template: String,
            version: Int,
            state: String,
            endReason: String? = nil,
            cpu: Int,
            memoryMib: Int,
            diskMib: Int? = nil,
            createdAt: String,
            startedAt: String? = nil,
            endedAt: String? = nil,
            expiresAt: String,
            maxExpiresAt: String
        ) {
            self.id = id
            self.template = template
            self.version = version
            self.state = state
            self.endReason = endReason
            self.cpu = cpu
            self.memoryMib = memoryMib
            self.diskMib = diskMib
            self.createdAt = createdAt
            self.startedAt = startedAt
            self.endedAt = endedAt
            self.expiresAt = expiresAt
            self.maxExpiresAt = maxExpiresAt
        }

        private enum CodingKeys: String, CodingKey {
            case id
            case template
            case version
            case state
            case endReason = "end_reason"
            case cpu
            case memoryMib = "memory_mib"
            case diskMib = "disk_mib"
            case createdAt = "created_at"
            case startedAt = "started_at"
            case endedAt = "ended_at"
            case expiresAt = "expires_at"
            case maxExpiresAt = "max_expires_at"
        }
    }

    public struct Order: Codable, Sendable {
        public var template: String
        public var ttlSeconds: Int?
        public var env: [String: String]?

        public init(
            template: String,
            ttlSeconds: Int? = nil,
            env: [String: String]? = nil
        ) {
            self.template = template
            self.ttlSeconds = ttlSeconds
            self.env = env
        }

        private enum CodingKeys: String, CodingKey {
            case template
            case ttlSeconds = "ttl_seconds"
            case env
        }
    }

    public struct Command: Codable, Sendable {
        public var id: String
        public var state: String
        public var reason: String?
        public var exitCode: Int?
        public var timeoutSeconds: Int
        public var createdAt: String
        public var startedAt: String?
        public var finishedAt: String?

        public init(
            id: String,
            state: String,
            reason: String? = nil,
            exitCode: Int? = nil,
            timeoutSeconds: Int,
            createdAt: String,
            startedAt: String? = nil,
            finishedAt: String? = nil
        ) {
            self.id = id
            self.state = state
            self.reason = reason
            self.exitCode = exitCode
            self.timeoutSeconds = timeoutSeconds
            self.createdAt = createdAt
            self.startedAt = startedAt
            self.finishedAt = finishedAt
        }

        private enum CodingKeys: String, CodingKey {
            case id
            case state
            case reason
            case exitCode = "exit_code"
            case timeoutSeconds = "timeout_seconds"
            case createdAt = "created_at"
            case startedAt = "started_at"
            case finishedAt = "finished_at"
        }
    }

    public struct Run: Codable, Sendable {
        public var command: String
        public var dir: String?
        public var env: [String: String]?
        public var timeoutSeconds: Int?

        public init(
            command: String,
            dir: String? = nil,
            env: [String: String]? = nil,
            timeoutSeconds: Int? = nil
        ) {
            self.command = command
            self.dir = dir
            self.env = env
            self.timeoutSeconds = timeoutSeconds
        }

        private enum CodingKeys: String, CodingKey {
            case command
            case dir
            case env
            case timeoutSeconds = "timeout_seconds"
        }
    }

    public struct Output: Codable, Sendable {
        public var data: Data?
        public var cursor: Int
        public var done: Bool

        public init(
            data: Data? = nil,
            cursor: Int,
            done: Bool
        ) {
            self.data = data
            self.cursor = cursor
            self.done = done
        }
    }

    public struct File: Codable, Sendable {
        public var path: String
        public var dir: Bool
        public var size: Int
        public var modifiedAt: String

        public init(
            path: String,
            dir: Bool,
            size: Int,
            modifiedAt: String
        ) {
            self.path = path
            self.dir = dir
            self.size = size
            self.modifiedAt = modifiedAt
        }

        private enum CodingKeys: String, CodingKey {
            case path
            case dir
            case size
            case modifiedAt = "modified_at"
        }
    }

    public struct Stats: Codable, Sendable {
        public var at: String
        public var cpu: Double?
        public var cpuLimit: Double
        public var memory: Int
        public var memoryLimit: Int
        public var pids: Int
        public var readBytes: Int
        public var writeBytes: Int

        public init(
            at: String,
            cpu: Double? = nil,
            cpuLimit: Double,
            memory: Int,
            memoryLimit: Int,
            pids: Int,
            readBytes: Int,
            writeBytes: Int
        ) {
            self.at = at
            self.cpu = cpu
            self.cpuLimit = cpuLimit
            self.memory = memory
            self.memoryLimit = memoryLimit
            self.pids = pids
            self.readBytes = readBytes
            self.writeBytes = writeBytes
        }
    }

    public struct Preview: Codable, Sendable {
        public var id: String
        public var port: Int
        public var url: String?
        public var createdAt: String
        public var expiresAt: String

        public init(
            id: String,
            port: Int,
            url: String? = nil,
            createdAt: String,
            expiresAt: String
        ) {
            self.id = id
            self.port = port
            self.url = url
            self.createdAt = createdAt
            self.expiresAt = expiresAt
        }

        private enum CodingKeys: String, CodingKey {
            case id
            case port
            case url
            case createdAt = "created_at"
            case expiresAt = "expires_at"
        }
    }

    public struct Templates: Codable, Sendable {
        public var templates: [Offer]

        public init(
            templates: [Offer]
        ) {
            self.templates = templates
        }
    }

    public struct Leases: Codable, Sendable {
        public var leases: [Lease]
        public var activeOnly: Bool?

        public init(
            leases: [Lease],
            activeOnly: Bool? = nil
        ) {
            self.leases = leases
            self.activeOnly = activeOnly
        }

        private enum CodingKeys: String, CodingKey {
            case leases
            case activeOnly = "active_only"
        }
    }

    public struct Commands: Codable, Sendable {
        public var commands: [Command]

        public init(
            commands: [Command]
        ) {
            self.commands = commands
        }
    }

    public struct Files: Codable, Sendable {
        public var files: [File]

        public init(
            files: [File]
        ) {
            self.files = files
        }
    }

    public struct Path: Codable, Sendable {
        public var path: String

        public init(
            path: String
        ) {
            self.path = path
        }
    }

    public struct OpenPreview: Codable, Sendable {
        public var id: String
        public var port: Int
        public var url: String
        public var createdAt: String
        public var expiresAt: String
        public var mode: String

        public init(
            id: String,
            port: Int,
            url: String,
            createdAt: String,
            expiresAt: String,
            mode: String
        ) {
            self.id = id
            self.port = port
            self.url = url
            self.createdAt = createdAt
            self.expiresAt = expiresAt
            self.mode = mode
        }

        private enum CodingKeys: String, CodingKey {
            case id
            case port
            case url
            case createdAt = "created_at"
            case expiresAt = "expires_at"
            case mode
        }
    }

    public struct Previews: Codable, Sendable {
        public var mode: String
        public var previews: [Preview]

        public init(
            mode: String,
            previews: [Preview]
        ) {
            self.mode = mode
            self.previews = previews
        }
    }

    public struct OutputQuery: Codable, Sendable {
        public var cursor: Int
        public var wait: String?

        public init(
            cursor: Int,
            wait: String? = nil
        ) {
            self.cursor = cursor
            self.wait = wait
        }
    }

    public struct PreviewRequest: Codable, Sendable {
        public var port: Int
        public var ttlSeconds: Int?

        public init(
            port: Int,
            ttlSeconds: Int? = nil
        ) {
            self.port = port
            self.ttlSeconds = ttlSeconds
        }

        private enum CodingKeys: String, CodingKey {
            case port
            case ttlSeconds = "ttl_seconds"
        }
    }
}
