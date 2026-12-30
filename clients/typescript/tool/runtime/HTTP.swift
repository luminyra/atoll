// Shared by every Luminyra client and written by clients/typescript/tool/generate.mjs. Do not edit here.
import Foundation
import CoreFoundation
#if canImport(FoundationNetworking)
import FoundationNetworking
#endif

public enum {{Client}} {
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

public struct {{Client}}Client: Sendable {
    private let baseURL: URL
    private let accessToken: {{Client}}.AccessToken
    let transport: {{Client}}.Transport
//#if appId
    let appId: String
//#end
//#if context
    let appPath: String
    let contextHeaders: [String: String]
//#end

    /// Pass a fresh user token on each authenticated call. A custom transport must reject redirects.
    public init(
        baseURL: URL,
//#if appId
        appId: String,
//#end
//#if context
        appId: String,
        anonymousId: String? = nil,
        platform: String? = nil,
        version: String? = nil,
//#end
        accessToken: @escaping {{Client}}.AccessToken = { nil },
        transport: {{Client}}.Transport? = nil
    ) throws {
        try validateURL(baseURL)
        guard baseURL.query == nil else { throw {{Client}}.ClientError.invalidURL }
        self.baseURL = baseURL
        self.accessToken = accessToken
//#if appId
        try validateHeader(appId)
        self.appId = appId
//#end
//#if context
        self.appPath = try "/v1/edge/apps/" + segment(appId)
        self.contextHeaders = [
            "X-Anonymous-Id": anonymousId,
            "X-Platform": platform,
            "X-Client-Version": version,
        ].compactMapValues { $0 }
//#end
        if let transport {
            self.transport = transport
        } else {
            let config = URLSessionConfiguration.ephemeral
//#if appId
            config.httpShouldSetCookies = true
//#else
            config.httpShouldSetCookies = false
//#end
            config.urlCache = nil
            config.urlCredentialStorage = nil
            let session = URLSession(configuration: config)
            self.transport = { request in
                let (data, response) = try await session.data(for: request, delegate: RejectRedirects())
                guard let http = response as? HTTPURLResponse else { throw {{Client}}.ClientError.invalidResponse }
                return (data, http)
            }
        }
    }

    func endpoint(_ path: String) throws -> URL {
        var base = baseURL.absoluteString
        while base.hasSuffix("/") { base.removeLast() }
        guard path.hasPrefix("/"), let url = URL(string: base + path) else { throw {{Client}}.ClientError.invalidURL }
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
                throw {{Client}}.ClientError.invalidInput
            }
            keys.forEach { object.removeValue(forKey: $0) }
            if query {
                let items = try queryItems(object)
                if !items.isEmpty {
                    guard let target = URL(string: url.absoluteString + "?" + items.joined(separator: "&")) else {
                        throw {{Client}}.ClientError.invalidURL
                    }
                    url = target
                }
            } else {
                body = try JSONSerialization.data(withJSONObject: object)
            }
        }

        var request = URLRequest(url: url)
        request.httpMethod = method
//#if appId
        request.httpShouldHandleCookies = auth == .none
//#else
        request.httpShouldHandleCookies = false
//#end
        request.timeoutInterval = requestTimeout + wait
        request.setValue("application/json", forHTTPHeaderField: "Accept")
        for (name, value) in headers {
            try validateHeader(value)
            request.setValue(value, forHTTPHeaderField: name)
        }
//#if appId
        request.setValue(appId, forHTTPHeaderField: "X-Ward-App")
//#end
        if auth != .none {
            if let token = try await accessToken(), !token.isEmpty {
                try validateUserToken(token)
                request.setValue("Bearer " + token, forHTTPHeaderField: "Authorization")
            } else if auth == .user {
                throw {{Client}}.ClientError.invalidToken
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
//#if appId
        return (cookieToken(data, response, path), response)
//#else
        return (data, response)
//#end
    }
//#if appId

    // Ward hands an app its refresh token in a cookie. Put it into the answer, where a session can keep it.
    private func cookieToken(_ data: Data, _ response: HTTPURLResponse, _ path: String) -> Data {
        let fields = Dictionary(uniqueKeysWithValues: response.allHeaderFields.compactMap { key, value in
            (key as? String).flatMap { key in (value as? String).map { (key, $0) } }
        })
        // Foundation drops a Secure cookie that comes over HTTP, as from a ward on this machine.
        var secure = URLComponents()
        secure.scheme = "https"
        secure.host = baseURL.host
        guard path.hasPrefix("/v1/sessions:"), let secure = secure.url,
              let cookie = HTTPCookie.cookies(withResponseHeaderFields: fields, for: secure)
                .last(where: { $0.name == "__Host-ward_rt_" + appId.lowercased() }), !cookie.value.isEmpty,
              cookie.expiresDate.map({ $0 > Date() }) ?? true,
              var object = (try? JSONSerialization.jsonObject(with: data)) as? [String: Any]
        else { return data }
        object["refreshToken"] = cookie.value
        return (try? JSONSerialization.data(withJSONObject: object)) ?? data
    }
//#end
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

func failure(_ response: HTTPURLResponse, _ data: Data) -> {{Client}}.HTTPError {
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
    else { throw {{Client}}.ClientError.invalidURL }
}

/// Catches common credential mix-ups before anything is sent.
func validateUserToken(_ token: String) throws {
    guard !token.isEmpty, !token.contains(where: \.isWhitespace),
          token.range(of: #"^(?:(?:[a-z0-9][a-z0-9-]*_)?(?:sk|rk|mk|mo|enroll)_|-----BEGIN)"#, options: [.regularExpression, .caseInsensitive]) == nil
    else { throw {{Client}}.ClientError.invalidToken }
    try validateHeader(token)
}

func validateHeader(_ value: String) throws {
    guard !value.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty,
          value.rangeOfCharacter(from: .controlCharacters) == nil else { throw {{Client}}.ClientError.invalidInput }
}

private let unreserved = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~")

private func escape(_ value: String) throws -> String {
    guard let encoded = value.addingPercentEncoding(withAllowedCharacters: unreserved) else {
        throw {{Client}}.ClientError.invalidInput
    }
    return encoded
}

func segment(_ value: String) throws -> String {
    guard !value.isEmpty, value != ".", value != ".." else { throw {{Client}}.ClientError.invalidInput }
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
                throw {{Client}}.ClientError.invalidInput
            }
            items.append(try escape(key) + "=" + escape(value))
        }
    }
    return items
}
