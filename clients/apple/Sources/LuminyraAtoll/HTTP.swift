// Shared by every Luminyra client and written by clients/typescript/tool/generate.mjs. Do not edit here.
import Foundation
import CoreFoundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

public enum Atoll {
    public enum ClientError: Error {
        case invalidURL, invalidInput, invalidToken, invalidResponse
    }

    public struct HTTPError: Error {
        public let status: Int
        public let code: String
        public let message: String
        public let details: Data
        public let retryAfter: String?
    }

    public typealias AccessToken = @Sendable () async throws -> String?
    public typealias Transport = @Sendable (URLRequest) async throws -> (Data, HTTPURLResponse)
}

public struct AtollClient: Sendable {
    private let baseURL: URL
    private let accessToken: Atoll.AccessToken
    let transport: Atoll.Transport

    /// Pass a fresh user token on each authenticated call. A custom transport must reject redirects.
    public init(
        baseURL: URL,
        accessToken: @escaping Atoll.AccessToken = { nil },
        transport: Atoll.Transport? = nil
    ) throws {
        try validateURL(baseURL)
        guard baseURL.query == nil else { throw Atoll.ClientError.invalidURL }
        self.baseURL = baseURL
        self.accessToken = accessToken
        if let transport {
            self.transport = transport
        } else {
            let config = URLSessionConfiguration.ephemeral
            config.httpShouldSetCookies = false
            config.urlCache = nil
            config.urlCredentialStorage = nil
            let session = URLSession(configuration: config)
            self.transport = { request in
                let (data, response) = try await session.data(for: request, delegate: RejectRedirects())
                guard let http = response as? HTTPURLResponse else { throw Atoll.ClientError.invalidResponse }
                return (data, http)
            }
        }
    }

    func endpoint(_ path: String) throws -> URL {
        var base = baseURL.absoluteString
        while base.hasSuffix("/") { base.removeLast() }
        guard path.hasPrefix("/"), let url = URL(string: base + path) else { throw Atoll.ClientError.invalidURL }
        return url
    }

    enum Auth { case none, user, optional }

    func request<Value: Decodable>(
        _ method: String, _ path: String, _ input: some Encodable & Sendable = Empty(),
        excluding keys: Set<String> = [], auth: Auth = .user, headers: [String: String] = [:],
        wait: TimeInterval = 0
    ) async throws -> Value {
        let (data, _) = try await raw(method, path, input, excluding: keys, auth: auth, headers: headers, wait: wait)
        return try JSONDecoder().decode(Value.self, from: data.isEmpty ? Data("{}".utf8) : data)
    }

    func raw(
        _ method: String, _ path: String, _ input: some Encodable & Sendable = Empty(),
        excluding keys: Set<String> = [], auth: Auth = .user, headers: [String: String] = [:],
        bytes: Data? = nil, wait: TimeInterval = 0
    ) async throws -> (Data, HTTPURLResponse) {
        try Task.checkCancellation()
        var url = try endpoint(path)
        var body = try JSONEncoder().encode(input)
        let query = method == "GET" || method == "DELETE" || bytes != nil
        if query || !keys.isEmpty {
            guard var object = try JSONSerialization.jsonObject(with: body) as? [String: Any] else {
                throw Atoll.ClientError.invalidInput
            }
            keys.forEach { object.removeValue(forKey: $0) }
            if query {
                let items = try queryItems(object)
                if !items.isEmpty {
                    guard let target = URL(string: url.absoluteString + "?" + items.joined(separator: "&")) else {
                        throw Atoll.ClientError.invalidURL
                    }
                    url = target
                }
            } else {
                body = try JSONSerialization.data(withJSONObject: object)
            }
        }

        var request = URLRequest(url: url)
        request.httpMethod = method
        request.httpShouldHandleCookies = false
        request.timeoutInterval = requestTimeout + wait
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        for (name, value) in headers {
            try validateHeader(value)
            request.setValue(value, forHTTPHeaderField: name)
        }
        if auth != .none {
            if let token = try await accessToken(), !token.isEmpty {
                try validateUserToken(token)
                request.setValue("Bearer " + token, forHTTPHeaderField: "Authorization")
            } else if auth == .user {
                throw Atoll.ClientError.invalidToken
            }
        }
        if let bytes {
            request.httpBody = bytes
            request.setValue("application/octet-stream", forHTTPHeaderField: "Content-Type")
        } else if !query {
            request.httpBody = body
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        }
        let (data, response) = try await transport(request)
        guard (200...299).contains(response.statusCode) ||
                (response.statusCode == 304 && headers["If-None-Match"] != nil) else {
            throw failure(response, data)
        }
        return (data, response)
    }
}

struct Empty: Codable, Sendable {}

/// The same limit as the TypeScript and Kotlin clients. Long polls add their wait.
private let requestTimeout: TimeInterval = 30

private final class RejectRedirects: NSObject, URLSessionTaskDelegate {
    func urlSession(_ session: URLSession, task: URLSessionTask,
                    willPerformHTTPRedirection response: HTTPURLResponse, newRequest request: URLRequest,
                    completionHandler: @escaping @Sendable (URLRequest?) -> Void) {
        completionHandler(nil)
    }
}

func failure(_ response: HTTPURLResponse, _ data: Data) -> Atoll.HTTPError {
    let fields = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
    let details = fields?["details"] as? [[String: Any]]
    let code = details?.compactMap { $0["reason"] as? String }.first ?? (fields?["code"] as? String)
    let message = ["detail", "message", "error"].compactMap { fields?[$0] as? String }.first
    return .init(status: response.statusCode, code: code ?? "HTTP_\(response.statusCode)",
                 message: message ?? HTTPURLResponse.localizedString(forStatusCode: response.statusCode),
                 details: data, retryAfter: response.value(forHTTPHeaderField: "Retry-After"))
}

func validateURL(_ url: URL) throws {
    guard let host = url.host, !host.isEmpty, url.user == nil, url.password == nil, url.fragment == nil,
          url.scheme == "https" || (url.scheme == "http" && ["localhost", "127.0.0.1", "::1", "[::1]"].contains(host))
    else { throw Atoll.ClientError.invalidURL }
}

/// Catches common credential mix-ups before anything is sent.
func validateUserToken(_ token: String) throws {
    guard !token.isEmpty, !token.contains(where: \.isWhitespace),
          token.range(of: #"^(?:(?:[a-z0-9][a-z0-9-]*_)?(?:sk|rk|mk|mo|enroll)_|-----BEGIN)"#, options: [.regularExpression, .caseInsensitive]) == nil
    else { throw Atoll.ClientError.invalidToken }
    try validateHeader(token)
}

func validateHeader(_ value: String) throws {
    guard !value.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
          value.rangeOfCharacter(from: .controlCharacters) == nil else { throw Atoll.ClientError.invalidInput }
}

private let unreserved = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")

private func escape(_ value: String) throws -> String {
    guard let encoded = value.addingPercentEncoding(withAllowedCharacters: unreserved) else {
        throw Atoll.ClientError.invalidInput
    }
    return encoded
}

func segment(_ value: String) throws -> String {
    guard !value.isEmpty, value != ".", value != ".." else { throw Atoll.ClientError.invalidInput }
    return try escape(value)
}

private func queryItems(_ fields: [String: Any]) throws -> [String] {
    var items: [String] = []
    for key in fields.keys.sorted() {
        guard let field = fields[key] else { continue }
        for item in field as? [Any] ?? [field] {
            let value: String
            if let string = item as? String {
                value = string
            } else if let number = item as? NSNumber {
                value = CFGetTypeID(number) == CFBooleanGetTypeID() ? String(number.boolValue) : number.stringValue
            } else {
                throw Atoll.ClientError.invalidInput
            }
            items.append(try escape(key) + "=" + escape(value))
        }
    }
    return items
}
