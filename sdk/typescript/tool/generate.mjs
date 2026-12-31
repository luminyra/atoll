// Generates the TypeScript, Swift and Kotlin clients of a service from its
// protobuf contracts, or from sdk/contract/openapi.json where it has none for its
// user API (openapi.mjs). sdk/contract/rpc.json lists the reviewed user-facing methods
// and everything else that is specific to the service: backend and operator
// RPCs never enter a client.
//
// It also writes the HTTP runtime from runtime/, so that no service keeps a
// variant of its own. Everything else in the SDKs is written by hand.
//
// Every service has the same copy in sdk/typescript/tool. Edit sdk/ in
// github.com/luminyra/.github and copy it over: CI compares the two.
//
//   node tool/generate.mjs [--check] [typescript|swift|kotlin ...]
//
// Without a language it takes every target in sdk/contract/rpc.json.
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs'
import { resolve, dirname } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { openapi } from './openapi.mjs'

function findServiceRoot(start) {
  let directory = dirname(fileURLToPath(start))
  for (let index = 0; index < 8; index += 1) {
    const hasRPCContract =
      existsSync(resolve(directory, 'sdk/contract/rpc.json')) &&
      existsSync(resolve(directory, 'api/proto'))
    const hasOpenAPIContract =
      existsSync(resolve(directory, 'sdk/contract/rpc.json')) &&
      existsSync(resolve(directory, 'sdk/contract/openapi.json'))
    if (hasRPCContract || hasOpenAPIContract) {
      return pathToFileURL(directory + '/')
    }
    directory = dirname(directory)
  }
  throw new Error('Cannot locate service root from SDK generator')
}

const serviceRoot = findServiceRoot(import.meta.url)
const contract = new URL('sdk/contract/', serviceRoot)
// SDK_OUTPUT_DIR stages generated files without changing contract or runtime inputs.
// Direct generation writes into the service-owned sdk/ directory.
const outputRoot = process.env.SDK_OUTPUT_DIR
  ? pathToFileURL(resolve(process.cwd(), process.env.SDK_OUTPUT_DIR) + '/')
  : new URL('sdk/', serviceRoot)
const protos = new URL('api/proto/', serviceRoot)
const spec = JSON.parse(readFileSync(new URL('rpc.json', contract), 'utf8'))
const { client, appId = false, context = false, services, required = {}, omit = {}, only = {}, pushes } = spec
// Clients without protobuf contracts do not install it.
const pb = services && (await import('protobufjs')).default
const name = client.toLowerCase()

const camel = text => text.replace(/_(\w)/g, (_, c) => c.toUpperCase())
const lowerFirst = text => text[0].toLowerCase() + text.slice(1)
const byNumber = type => Object.entries(type.values)

// Retry keys are mandatory even though proto3 declares scalar fields.
// Sending one twice must not act twice, so the format is checked before.
const retryKeys = {
  idempotencyKey: {
    typescript: 'checkIdempotencyKey',
    swift: ['    let alphabet = CharacterSet(charactersIn: "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789._:@/+=-")',
      '    guard (1...128).contains(key.utf8.count), key.unicodeScalars.allSatisfy(alphabet.contains) else {'],
    kotlin: ['    init { require(idempotencyKey.matches(Regex("[A-Za-z0-9._:@/+=-]{1,128}"))) { "Invalid idempotencyKey" } }'],
  },
  clientMsgId: {
    typescript: 'checkClientMsgId',
    swift: ['    guard (1...64).contains(key.utf8.count), key.utf8.allSatisfy({ $0 > 32 && $0 != 127 }) else {'],
    kotlin: ['    init {', '        require(clientMsgId.encodeToByteArray().size in 1..64 && clientMsgId.none { it.code <= 32 || it.code == 127 }) {',
      '            "Invalid clientMsgId"', '        }', '    }'],
  },
}

// ---- Contracts ----

const root = pb && new pb.Root()

function load(file, seen = load.seen ??= new Map()) {
  if (seen.has(file)) return seen.get(file)
  if (pb.common[file]) {
    root.addJSON(pb.common[file].nested)
    seen.set(file, null)
    return
  }
  // Annotations of other modules, such as trans and google.api, stay options.
  if (!file.startsWith(name + '/')) return
  const parsed = pb.parse(readFileSync(new URL(file, protos), 'utf8'), root)
  seen.set(file, parsed.package)
  for (const dependency of parsed.imports ?? []) load(dependency)
  return parsed.package
}

/** The listed methods with their HTTP binding and mandatory fields. */
function contracts() {
  const selected = []
  for (const [file, members] of Object.entries(services)) {
    const pkg = load(name + '/' + file + '.proto')
    for (const [service, methods] of Object.entries(members)) {
      const api = root.lookupService(pkg + '.' + service)
      for (const method of methods.split(' ')) {
        if (!api.methods[method]) throw new Error('Missing RPC: ' + service + '.' + method)
        selected.push(api.methods[method])
      }
    }
  }
  if (pushes) load(name + '/' + pushes.file + '.proto')
  root.resolveAll()
  for (const key of Object.keys(required)) {
    if (!retryKeys[key]) throw new Error('No rule for required field ' + key)
  }
  return selected.map(binding)
}

const mandatory = new Map()

function binding(rpc) {
  const { options, resolvedRequestType: input, resolvedResponseType: output } = rpc
  const verb = ['get', 'post', 'put', 'patch', 'delete'].find(v => options['(google.api.http).' + v])
  const path = options['(google.api.http).' + verb]
  const body = options['(google.api.http).body']
  const open = options['(trans.v1.access).public'] === true
  const scopes = [options['(trans.v1.access).scopes'] ?? []].flat()
  // Public methods are ward's: they take the app from X-Ward-App.
  if (!verb || (open && !appId) || scopes.some(s => s !== 'ward.user')) {
    throw new Error('Review binding or scope: ' + rpc.fullName)
  }
  const segments = []
  const parts = path.split(/(\{[^}]+\})/).map(part => {
    if (!part.startsWith('{')) return part
    const match = /^\{(\w+)(=\*\/\*)?\}$/.exec(part)
    if (!match) throw new Error('Unsupported binding: ' + path)
    const field = camel(match[1])
    segments.push(field)
    return { field, escape: match[2] ? 'fileKey' : 'segment' }
  })
  const named = body && body !== '*' ? body : undefined
  const keys = Object.keys(required).filter(key => required[key].split(' ').includes(rpc.name))
  const fields = [...segments, ...(named ? [named] : []), ...keys]
  for (const field of fields) {
    if (!input.fields[field]) throw new Error('Missing field: ' + rpc.fullName + '.' + field)
  }
  if (fields.length) mandatory.set(input, fields)
  return { method: lowerFirst(rpc.name), verb: verb.toUpperCase(), parts, segments, named, open, keys, fields, input, output }
}

/** Collects the messages and enums that methods reach, in the order they are met. */
function collector(scalars) {
  const types = new Map()
  function typeOf(type) {
    if (scalars[type.fullName]) return scalars[type.fullName]
    if (types.has(type.name) && types.get(type.name) !== type) throw new Error('Conflicting ' + type.fullName)
    types.set(type.name, type)
    return type.name
  }
  const fieldType = field => {
    const type = field.resolvedType ? typeOf(field.resolvedType) : scalars[field.type]
    if (!type) throw new Error('Unsupported field: ' + field.fullName)
    return type
  }
  return { types, typeOf, fieldType }
}

/** Fields that a client must neither send nor see, such as those only a backend may set. */
function visible(type, language) {
  return type.fieldsArray.filter(field => {
    const rule = omit[field.name]
    if (!rule || mandatory.get(type)?.includes(field.name)) return true
    if (rule.requests && !type.name.endsWith('Request')) return true
    return rule.languages && !rule.languages.includes(language)
  })
}

const isMandatory = (type, field) => mandatory.get(type)?.includes(field.name)
const restriction = (type, field) => only[type.name + '.' + field.name]

const integers64 = Object.fromEntries(['int64', 'uint64', 'sint64', 'fixed64', 'sfixed64'].map(type => [type, true]))
const text64 = type => Object.fromEntries(Object.keys(integers64).map(key => [key, type]))

// ---- HTTP runtime ----

/** Fills in the names and keeps the lines between //#if and //#end whose flag is set. */
function runtime(file) {
  const flags = { appId, context }
  let keep = true
  return readFileSync(new URL('runtime/' + file, import.meta.url), 'utf8').split('\n').filter(line => {
    const directive = /^\/\/#(if|else|end) ?(\w*)$/.exec(line)
    if (!directive) return keep
    if (directive[1] === 'if') {
      if (!(directive[2] in flags)) throw new Error('Unknown flag in ' + file + ': ' + directive[2])
      keep = flags[directive[2]]
    } else keep = directive[1] === 'end' || !keep
    return false
  }).join('\n').replaceAll('{{Client}}', client).replaceAll('{{client}}', name)
}

// ---- TypeScript ----

const typescriptTypes = {
  ...text64('string'),
  string: 'string', bytes: 'string', bool: 'boolean', float: 'number', double: 'number',
  int32: 'number', uint32: 'number', sint32: 'number', fixed32: 'number', sfixed32: 'number',
  '.google.protobuf.Timestamp': 'string', '.google.protobuf.Duration': 'string',
  '.google.protobuf.Struct': 'Record<string, unknown>', '.google.protobuf.Value': 'unknown',
  '.google.protobuf.Empty': 'Record<string, never>',
}

function typescript(methods) {
  const { types, typeOf, fieldType } = collector(typescriptTypes)
  const refer = type => typescriptTypes[type.fullName] ?? client + '.' + typeOf(type)
  const checks = Object.keys(required).map(key => retryKeys[key].typescript)
  const refused = Object.entries(omit).filter(([, rule]) => !rule.languages || rule.languages.includes('typescript'))
    .flatMap(([field]) => [field, field.replace(/[A-Z]/g, c => '_' + c.toLowerCase())]).map(field => "'" + field + "'")
  const header = ['// Generated by sdk/typescript/tool/generate.mjs from the service contracts. Do not edit.']
  const escapes = new Set(methods.flatMap(m => m.parts.map(p => p.escape)))
  const output = [...header, 'import { Http, ' + (escapes.size > 1 ? 'segment, ' : '') + "type HttpOptions } from './http.js'",
    ...(checks.length ? ['import { ' + checks.join(', ') + " } from './validate.js'"] : []), '',
    ...(escapes.has('fileKey') ? ['function fileKey(key: string): string {', "  const parts = key.split('/')",
      "  if (parts.length !== 2) throw new TypeError('Expected a two-part " + client + " file key')",
      "  return parts.map(segment).join('/')", '}', ''] : []),
    'export class ' + client + 'Client {', '  readonly #http: Http',
    ...(appId ? ['  readonly #appId: string'] : []), '',
    '  constructor(options: HttpOptions' + (appId ? ' & { appId: string }' : '') + ') {',
    '    this.#http = new Http(options' + (refused.length ? ', [' + refused.join(', ') + ']' : '') + ')',
    ...(appId ? ["    if (!options.appId?.trim()) throw new TypeError('Ward app ID required')", '    this.#appId = options.appId'] : []),
    '  }']

  for (const rpc of methods) {
    const { method, verb, segments, named, open, keys, fields } = rpc
    const path = rpc.parts.map(p => p.field ? '${' + p.escape + '(' + p.field + ')}' : p).join('')
    output.push('', '  ' + method + '(input: ' + refer(rpc.input) + (fields.length ? '' : ' = {}') +
      ', signal?: AbortSignal): Promise<' + refer(rpc.output) + '> {')
    for (const key of keys) output.push('    ' + retryKeys[key].typescript + '(input.' + key + ')')
    for (const field of rpc.input.fieldsArray) {
      const rule = restriction(rpc.input, field)
      if (rule) output.push('    if (input.' + field.name + ' !== undefined && input.' + field.name + " !== '" + rule.value +
        "') throw new TypeError('" + rule.message + "')")
    }
    if (segments.length) output.push('    const { ' + segments.join(', ') + ', ...rest } = input')
    const data = named ? 'input.' + named : segments.length ? 'rest' : 'input'
    const options = ['signal', ...(open ? ["auth: 'public'"] : []), ...(appId ? ['wardApp: this.#appId'] : [])]
    output.push("    return this.#http.request('" + verb + "', `" + path + '`, ' + data + ', { ' + options.join(', ') + ' })', '  }')
  }

  const push = pushes && typescriptPushes(header, refer)
  output.push('}', '', 'export namespace ' + client + ' {')
  for (const type of types.values()) {
    if (type instanceof pb.Enum) {
      output.push('  export type ' + type.name + ' = ' + Object.keys(type.values).map(v => "'" + v + "'").join(' | '), '')
      continue
    }
    const fields = visible(type, 'typescript').map(field => {
      let ts = fieldType(field)
      if (field.map) ts = 'Record<string, ' + ts + '>'
      else if (field.repeated) ts += '[]'
      const rule = restriction(type, field)
      if (rule) ts = "'" + rule.value + "'"
      return '    ' + field.name + (isMandatory(type, field) ? '' : '?') + ': ' + ts
    })
    if (fields.length) output.push('  export interface ' + type.name + ' {', ...fields, '  }', '')
    else output.push('  export type ' + type.name + ' = Record<string, never>', '')
  }
  output.pop()
  output.push('}', '')
  return { ['typescript/src/' + name + '.ts']: output.join('\n'), ...push }
}

// ---- Swift ----

const swiftTypes = {
  ...text64('String'),
  string: 'String', bytes: 'String', bool: 'Bool', float: 'Float', double: 'Double',
  int32: 'Int32', uint32: 'UInt32', sint32: 'Int32', fixed32: 'UInt32', sfixed32: 'Int32',
  '.google.protobuf.Timestamp': 'String', '.google.protobuf.Duration': 'String',
  '.google.protobuf.Struct': '[String: JSONValue]', '.google.protobuf.Value': 'JSONValue',
}

function swiftName(key) {
  if (/^[0-9]/.test(key)) return '_' + key
  if (/^(?:class|private|public|protocol|default|case|is|where|repeat|extension|operator|self|as|return|in|init|let|var|switch|func|defer|guard|import|for|open|internal|enum|break|continue|true|false|typealias|throw|try|throws|do|catch|if|else|while|static|associatedtype|nil|struct|subscript)$/.test(key)) return '`' + key + '`'
  return key
}

const enumPrefix = type => type.name.replace(/([a-z])([A-Z])/g, '$1_$2').toUpperCase() + '_'
const swiftCase = (type, raw) => {
  const prefix = enumPrefix(type)
  return swiftName(camel((raw.startsWith(prefix) ? raw.slice(prefix.length) : raw).toLowerCase()))
}
const swiftHeader = '// Generated by sdk/typescript/tool/generate.mjs. Do not edit.'

function swift(methods) {
  const { types, typeOf, fieldType } = collector(swiftTypes)
  const calls = []
  const models = []
  const restricted = []
  for (const rpc of methods) {
    const { method, verb, segments, named, open, keys, fields } = rpc
    const path = rpc.parts.map(p => p.field ? '\\(' + p.escape + '(input.' + p.field + '))' : p).join('')
    const input = typeOf(rpc.input)
    const output = typeOf(rpc.output)
    const args = ['"' + verb + '"', '"' + path + '"', named ? 'input.' + named : 'input']
    if (segments.length) args.push('excluding: [' + segments.map(k => '"' + k + '"').join(', ') + ']')
    if (open) args.push('auth: .none')
    calls.push('    public func ' + method + '(_ input: ' + client + '.' + input + (fields.length ? '' : ' = .init()') +
      ') async throws -> ' + client + '.' + output + ' {')
    for (const key of keys) calls.push('        try validateKey(input.' + key + ')')
    calls.push('        return try await request(' + args.join(', ') + ')', '    }', '')
  }

  for (const type of types.values()) {
    if (type instanceof pb.Enum) {
      models.push(...swiftEnum(type), '')
      continue
    }
    const parameters = []
    const assignments = []
    const declarations = []
    for (const field of visible(type, 'swift')) {
      let swift = fieldType(field)
      if (field.map) swift = '[String: ' + swift + ']'
      else if (field.repeated) swift = '[' + swift + ']'
      const rule = restriction(type, field)
      if (rule) {
        swift = rule.swift
        restricted.push('    public enum ' + swift + ': String, Codable, Sendable {',
          '        case ' + swiftCase(field.resolvedType, rule.value) + ' = "' + rule.value + '"', '    }', '')
      }
      const key = swiftName(field.name)
      const optional = !isMandatory(type, field)
      declarations.push('        public var ' + key + ': ' + swift + (optional ? '?' : ''))
      parameters.push('            ' + key + ': ' + swift + (optional ? '? = nil' : ''))
      assignments.push('            self.' + field.name + ' = ' + key)
    }
    models.push('    public struct ' + type.name + ': Codable, Sendable {', ...declarations)
    if (parameters.length) models.push('', '        public init(', parameters.join(',\n'), '        ) {', ...assignments, '        }')
    else models.push('        public init() {}')
    models.push('    }', '')
  }
  models.push(...restricted)
  const source = [swiftHeader, '',
    'extension ' + client + 'Client {', ...calls.slice(0, -1), '}', '',
    'extension ' + client + ' {', ...models.slice(0, -1), '}', ''].join('\n')
  return { ['swift/Sources/Luminyra' + client + '/API.swift']: source, ...pushes && swiftPushes() }
}

// Servers add values, and apps in the store outlive them. A value that this
// version does not know must neither fail the response nor get lost.
function swiftEnum(type, caseOf = raw => swiftCase(type, raw)) {
  const cases = Object.keys(type.values).map(raw => ({ raw, name: caseOf(raw) }))
  if (cases.some(c => c.name === 'unknown')) throw new Error('Reserved case in ' + type.fullName)
  return ['    public enum ' + type.name + ': RawRepresentable, Codable, Hashable, Sendable {',
    ...cases.map(c => '        case ' + c.name),
    '        /// A value newer than this client, as the server sent it.',
    '        case unknown(String)', '',
    '        public init(rawValue: String) {', '            switch rawValue {',
    ...cases.map(c => '            case "' + c.raw + '": self = .' + c.name),
    '            default: self = .unknown(rawValue)', '            }', '        }', '',
    '        public var rawValue: String {', '            switch self {',
    ...cases.map(c => '            case .' + c.name + ': "' + c.raw + '"'),
    '            case .unknown(let value): value', '            }', '        }', '    }']
}

// ---- Kotlin ----

const kotlinTypes = {
  ...text64('String'),
  string: 'String', bytes: 'String', bool: 'Boolean', float: 'Float', double: 'Double',
  int32: 'Int', uint32: 'Long', sint32: 'Int', fixed32: 'Long', sfixed32: 'Int',
  '.google.protobuf.Timestamp': 'String', '.google.protobuf.Duration': 'String',
  '.google.protobuf.Struct': 'JsonObject', '.google.protobuf.Value': 'JsonElement',
  '.google.protobuf.Empty': 'JsonObject',
}

const kotlinName = key =>
  /^(is|as|in|when|class|object|fun|val|var|for|return|if|this|package|interface)$/.test(key) ? '`' + key + '`' : key
const kotlinHeader = '// Generated by sdk/typescript/tool/generate.mjs. Do not edit.'
// One implementation for the JVM, Android and iOS. java is what the first two share.
const kotlinDir = (sourceSet = 'common') => 'kotlin/src/' + sourceSet + 'Main/kotlin/dev/luminyra/' + name + '/'

function kotlin(methods) {
  const { types, typeOf, fieldType } = collector(kotlinTypes)
  const output = [kotlinHeader, 'package dev.luminyra.' + name, '',
    'import io.ktor.client.HttpClient', 'import kotlinx.serialization.Serializable', 'import kotlinx.serialization.json.*', '',
    'class ' + client + 'Client(', '    baseUrl: String,', ...(appId ? ['    appId: String,'] : []),
    '    accessToken: suspend () -> String?' + (appId ? ' = { null }' : '') + ',',
    '    httpClient: HttpClient = defaultHttpClient(),', ') {',
    '    internal val http = ServiceHttp(baseUrl, accessToken, httpClient' + (appId ? ', appId' : '') + ')']
  for (const rpc of methods) {
    const { method, verb, segments, named, open, fields } = rpc
    const path = rpc.parts.map(p => p.field ? '${' + p.escape + '(input.' + p.field + ')}' : p).join('')
    const input = typeOf(rpc.input)
    const response = typeOf(rpc.output)
    const body = named ? 'json(input.' + named + ')' : 'json(' + ['input', ...segments.map(k => '"' + k + '"')].join(', ') + ')'
    output.push('', '    suspend fun ' + method + '(input: ' + input + (fields.length ? '' : ' = ' + input + '()') + '): ' + response + ' =',
      '        http.request("' + verb + '", "' + path + '", ' + body + (open ? ', auth = Auth.PUBLIC' : '') + ')')
  }
  output.push('}')
  const restricted = []
  for (const type of types.values()) {
    output.push('', '@Serializable')
    if (type instanceof pb.Enum) {
      output.push(...kotlinEnum(type))
      continue
    }
    const fields = visible(type, 'kotlin').map(field => {
      let kt = fieldType(field)
      if (field.map) kt = 'Map<String, ' + kt + '>'
      else if (field.repeated) kt = 'List<' + kt + '>'
      const rule = restriction(type, field)
      if (rule) {
        kt = rule.kotlin
        restricted.push('', '@Serializable', 'enum class ' + kt + ' { ' + rule.value + ' }')
      }
      return '    val ' + kotlinName(field.name) + ': ' + kt + (isMandatory(type, field) ? '' : '? = null') + ','
    })
    if (!fields.length) {
      output.push('class ' + type.name)
      continue
    }
    output.push('data class ' + type.name + '(', ...fields, ') {')
    for (const key of mandatory.get(type) ?? []) output.push(...retryKeys[key]?.kotlin ?? [])
    output.push('    override fun toString(): String = "' + type.name + '([redacted])"', '}')
  }
  output.push(...restricted)
  if (output.includes('@JvmInline')) output.splice(4, 0, 'import kotlin.jvm.JvmInline')
  return { [kotlinDir() + client + 'Client.kt']: output.join('\n') + '\n', ...pushes && kotlinPushes() }
}

// Not an enum class: decoding one either fails on a newer value or drops it.
function kotlinEnum(type, constant = raw => raw) {
  return ['@JvmInline', 'value class ' + type.name + '(val name: String) {', '    override fun toString(): String = name', '',
    '    /** The values this version knows. A newer server may send others. */', '    companion object {',
    ...Object.keys(type.values).map(raw => '        val ' + constant(raw) + ' = ' + type.name + '("' + raw + '")'), '    }', '}']
}

// ---- Binary pushes of a socket, dispatched by command number ----

function pushTypes() {
  const command = root.lookupEnum(load(name + '/' + pushes.file + '.proto') + '.' + pushes.command)
  return byNumber(command).filter(([, id]) => id & 0x8000).map(([key, id]) => {
    const type = camel('_' + key.slice('COMMAND_'.length).toLowerCase())
    return { id, name: type, type: command.parent.lookupType(type) }
  })
}

function typescriptPushes(header, refer) {
  const fields = {}
  const enums = {}
  function describe(type) {
    if (type instanceof pb.Enum) {
      enums[type.name] = { ...type.valuesById }
      return
    }
    if (fields[type.name]) return
    fields[type.name] = {}
    for (const field of type.fieldsArray) {
      const ref = field.resolvedType
      const kind = ref?.name ?? field.type
      if (ref) describe(ref)
      else if (!['int64', 'int32', 'string', 'bool', 'bytes'].includes(kind)) throw new Error('Unsupported push field: ' + field.fullName)
      if ((field.map && (kind !== 'string' || field.keyType !== 'string')) ||
          (field.repeated && !ref && kind !== 'string')) throw new Error('Unsupported collection: ' + field.fullName)
      fields[type.name][field.id] = [field.name, field.map ? 'attributes' : kind, ...(field.repeated ? [true] : [])]
    }
  }
  const union = []
  const tags = {}
  for (const push of pushTypes()) {
    describe(push.type)
    union.push("  | { type: '" + push.name + "', command: " + push.id + ', data: ' + refer(push.type) + ' }')
    tags[push.id] = push.name
  }
  return { 'typescript/src/push.generated.ts': [...header, 'import type { ' + client + " } from './" + name + ".js'", '',
    'export type ' + client + 'Push =', ...union,
    '', 'export const tags: Record<number, string> = ' + JSON.stringify(tags),
    'export const enums: Record<string, Record<number, string>> = ' + JSON.stringify(enums),
    'export const fields: Record<string, Record<number, [string, string, boolean?]>> = {',
    ...Object.entries(fields).map(([type, members]) => '  ' + type + ': ' + JSON.stringify(members) + ','), '}', ''].join('\n') }
}

function swiftPushes() {
  const list = pushTypes()
  const messages = new Set(list.map(push => push.type))
  const enums = new Set()
  const scalars = { string: 'String', bool: 'Bool', int32: 'Int32', int64: 'String', Timestamp: 'String?' }
  const models = list.flatMap(push => ['    public struct ' + push.name + ': Sendable {',
    ...push.type.fieldsArray.map(field => '        public let ' + field.name + ': ' +
      (scalars[field.resolvedType?.name ?? field.type] ?? field.type + '?')), '    }', ''])
  function read(field) {
    const { id, resolvedType: type } = field
    if (field.map) {
      if (field.keyType !== 'string' || field.type !== 'string') throw new Error('Unsupported map: ' + field.fullName)
      return 'dictionary(' + id + ')'
    }
    if (type?.fullName === '.google.protobuf.Timestamp') return 'timestamp(' + id + ')'
    if (type instanceof pb.Enum) {
      enums.add(type)
      return 'decode' + type.name + '(' + id + ')'
    }
    if (type) {
      messages.add(type)
      return field.repeated ? 'children(' + id + ').map { try $0.decode' + type.name + '() }' : 'child(' + id + ')?.decode' + type.name + '()'
    }
    const reader = field.repeated ? { string: 'strings' }[field.type]
      : { string: 'string', int64: 'int64', int32: 'int32', bool: 'bool', bytes: 'base64' }[field.type]
    if (!reader) throw new Error('Unsupported push field: ' + field.fullName)
    return reader + '(' + id + ')'
  }
  const functions = []
  for (const message of messages) {
    functions.push('    func decode' + message.name + '() throws -> ' + client + '.' + message.name + ' {', '        try .init(',
      message.fieldsArray.map(field => '            ' + field.name + ': ' + read(field)).join(',\n'), '        )', '    }', '')
  }
  for (const type of enums) {
    functions.push('    func decode' + type.name + '(_ field: Int) throws -> ' + client + '.' + type.name + '? {',
      '        switch try int32(field) {',
      ...byNumber(type).map(([raw, number]) => '        case ' + number + ': return .' + swiftCase(type, raw)),
      '        case let number: return .unknown(String(number))', '        }', '    }', '')
  }
  return { ['swift/Sources/Luminyra' + client + '/Push.swift']: [swiftHeader, 'import Foundation', '',
    'extension ' + client + ' {', ...models, '    public enum Push: Sendable {',
    ...list.map(push => '        case ' + lowerFirst(push.name) + '(' + push.name + ')'), '',
    '        public static func decode(command: UInt32, payload: Data) throws -> Self? {', '            switch command {',
    ...list.map(push => '            case ' + push.id + ': return .' + lowerFirst(push.name) + '(try PushWire(payload).decode' + push.name + '())'),
    '            default: return nil', '            }', '        }', '    }', '}', '',
    'private extension PushWire {', ...functions.slice(0, -1), '}', ''].join('\n') }
}

function kotlinPushes() {
  const list = pushTypes()
  const messages = new Set(list.map(push => push.type))
  const enums = new Set()
  const out = [kotlinHeader, '@file:OptIn(kotlinx.serialization.ExperimentalSerializationApi::class)',
    'package dev.luminyra.' + name, '',
    'import kotlin.io.encoding.Base64', 'import kotlin.time.Instant', 'import kotlinx.serialization.Serializable',
    'import kotlinx.serialization.decodeFromByteArray', 'import kotlinx.serialization.protobuf.ProtoBuf',
    'import kotlinx.serialization.protobuf.ProtoNumber', '', 'sealed interface ' + client + 'Push', '',
    '/** Returns null for other services and unknown commands. Malformed known frames fail decoding. */',
    'fun decodePush(command: Int, payload: ByteArray): ' + client + 'Push? = when (command) {',
    ...list.map(push => '    ' + push.id + ' -> ProtoBuf.decodeFromByteArray<Wire' + push.name + '>(payload).model()'),
    '    else -> null', '}', '', '@Serializable',
    'private class WireTime(@ProtoNumber(1) val seconds: Long = 0, @ProtoNumber(2) val nanos: Int = 0) {',
    '    fun model() = Instant.fromEpochSeconds(seconds, nanos.toLong()).toString()', '}']
  for (const type of messages) {
    const push = list.some(item => item.type === type)
    const api = [], wire = [], args = []
    for (const field of type.fieldsArray) {
      const { name, resolvedType: ref } = field
      let [internal, external, initial, value] = {
        string: ['String', 'String', '""', name],
        bytes: ['ByteArray', 'String', 'byteArrayOf()', 'Base64.encode(' + name + ')'],
        int32: ['Int', 'Int', '0', name],
        int64: ['Long', 'String', '0', name + '.toString()'],
        bool: ['Boolean', 'Boolean', 'false', name],
      }[field.type] ?? []
      if (ref instanceof pb.Enum) {
        enums.add(ref)
        ;[internal, external, initial, value] = ['Int', ref.name + '?', '0', lowerFirst(ref.name) + '(' + name + ')']
      } else if (ref?.fullName === '.google.protobuf.Timestamp') {
        [internal, external, initial, value] = ['WireTime?', 'String?', 'null', name + '?.model()']
      } else if (ref) {
        messages.add(ref)
        ;[internal, external, initial] = ['Wire' + ref.name + '?', ref.name, 'null']
        value = push ? 'requireNotNull(' + name + ').model()' : name + '?.model()'
      }
      if (!internal) throw new Error('Unsupported push field: ' + field.fullName)
      if (field.map) {
        if (field.keyType !== 'string' || internal !== 'String') throw new Error('Unsupported map: ' + field.fullName)
        internal = 'Map<String, String>'
        initial = 'emptyMap()'
      } else if (field.repeated) {
        internal = 'List<' + internal.replace('?', '') + '>'
        initial = 'emptyList()'
        value = ref ? name + '.map { it.model() }' : name
      }
      api.push('    val ' + name + ': ' + external + ',')
      wire.push('    @ProtoNumber(' + field.id + ') val ' + name + ': ' + internal + ' = ' + initial + ',')
      args.push('        ' + name + ' = ' + value + ',')
    }
    if (push) out.push('', 'class ' + type.name + '(', ...api, ') : ' + client + 'Push')
    out.push('', '@Serializable', 'private class Wire' + type.name + '(', ...wire, ') {',
      '    fun model() = ' + type.name + '(', ...args, '    )', '}')
  }
  for (const type of enums) {
    out.push('', 'private fun ' + lowerFirst(type.name) + '(number: Int) = when (number) {',
      ...byNumber(type).map(([raw, number]) => '    ' + number + ' -> ' + type.name + '.' + raw),
      '    else -> ' + type.name + '(number.toString())', '}')
  }
  return { [kotlinDir() + 'Push.kt']: out.join('\n') + '\n' }
}

// ---- Command line ----

const generators = services ? { typescript, swift, kotlin }
  : openapi(spec, contract, { swiftName, kotlinName, swiftEnum, kotlinEnum })
const swiftDir = 'swift/Sources/Luminyra' + client + '/'
const runtimes = {
  typescript: () => ({ 'typescript/src/http.ts': runtime('http.ts') }),
  swift: () => ({
    [swiftDir + 'HTTP.swift']: runtime('HTTP.swift') + Object.keys(required).map(key => ['', 'func validateKey(_ key: String) throws {',
      ...retryKeys[key].swift, '        throw ' + client + '.ClientError.invalidInput', '    }', '}', ''].join('\n')).join(''),
    [swiftDir + 'JSONValue.swift']: runtime('JSONValue.swift'),
  }),
  kotlin: () => ({
    [kotlinDir() + 'ServiceHttp.kt']: runtime('ServiceHttp.kt'),
    [kotlinDir('java') + 'PlatformHttp.java.kt']: runtime('PlatformHttp.java.kt'),
    [kotlinDir('ios') + 'PlatformHttp.ios.kt']: runtime('PlatformHttp.ios.kt'),
  }),
}

const args = process.argv.slice(2)
const check = args.includes('--check')
const chosen = args.filter(arg => arg !== '--check')
for (const target of chosen) {
  if (!spec.targets.includes(target)) throw new Error('No target ' + target + ' in rpc.json')
}
const methods = services && contracts()
const stale = []
for (const target of chosen.length ? chosen : spec.targets) {
  const files = { ...runtimes[target](), ...generators[target](methods) }
  for (const [file, source] of Object.entries(files)) {
    const path = new URL(file, outputRoot)
    if (!check) {
      mkdirSync(new URL('.', path), { recursive: true })
      writeFileSync(path, source)
    }
    else if (!existsSync(path) || source !== readFileSync(path, 'utf8')) stale.push('sdk/' + file)
  }
}
if (stale.length) {
  console.error('Stale: ' + stale.join(', ') + '. Run npm run generate in sdk/typescript')
  process.exit(1)
}
