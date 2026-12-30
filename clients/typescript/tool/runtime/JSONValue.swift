// Shared by every Luminyra client and written by clients/typescript/tool/generate.mjs. Do not edit here.
import Foundation

extension {{Client}} {
    /// JSON for the service's extensible metadata and structured values.
    public enum JSONValue: Codable, Sendable, Equatable {
        case null
        case bool(Bool)
        case number(Decimal)
        case string(String)
        case array([JSONValue])
        case object([String: JSONValue])

        public init(from decoder: Decoder) throws {
            let value = try decoder.singleValueContainer()
            if value.decodeNil() { self = .null }
            else if let v = try? value.decode(Bool.self) { self = .bool(v) }
            else if let v = try? value.decode(Decimal.self) { self = .number(v) }
            else if let v = try? value.decode(String.self) { self = .string(v) }
            else if let v = try? value.decode([JSONValue].self) { self = .array(v) }
            else { self = .object(try value.decode([String: JSONValue].self)) }
        }

        public func encode(to encoder: Encoder) throws {
            var value = encoder.singleValueContainer()
            switch self {
            case .null: try value.encodeNil()
            case .bool(let v): try value.encode(v)
            case .number(let v): try value.encode(v)
            case .string(let v): try value.encode(v)
            case .array(let v): try value.encode(v)
            case .object(let v): try value.encode(v)
            }
        }
    }
}
