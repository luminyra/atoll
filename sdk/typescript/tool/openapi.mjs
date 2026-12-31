// Generates clients from sdk/contract/openapi.json, for services whose user API is
// plain HTTP and JSON without protobuf contracts. A Go test beside the
// contract compares it with the handlers. generate.mjs runs this file.
//
// The contract is OpenAPI 3.1 in a small subset, with these additions:
//   x-flat       the fields of a query or body are arguments of their own
//   x-confirms   a filter that the response must confirm, or it was ignored
//   x-of         the type argument of a schema with an x-parameter
//   x-go         where the Go test finds the type, x-omitted what it may lack
//
// rpc.json holds what differs between the languages:
//   names        other names of schemas, "Schema.field" or methods, null to leave a field out
//   types        a type that a client had before its contract, by "Schema.field"
//   flat         methods that are x-flat in one language only
//   api          "models" leaves the methods to handwritten code, "base" puts
//                them into a base class that handwritten code extends
import { readFileSync } from 'node:fs'

export function openapi(spec, contractDir, helpers) {
  const { client, names = {}, types = {}, flat = {}, api = 'client' } = spec
  const { swiftName, kotlinName } = helpers
  const lower = client.toLowerCase()
  const document = JSON.parse(readFileSync(new URL('openapi.json', contractDir), 'utf8'))
  const schemas = document.components.schemas
  const camel = text => text.replace(/[_-](\w)/g, (_, c) => c.toUpperCase())
  const refName = schema => schema.$ref.split('/').pop()
  const typeOf = schema => [schema.type ?? []].flat().find(type => type !== 'null')
  const nullable = schema => [schema.type].flat().includes('null')
  const rename = (language, key, fallback) => {
    const name = names[language]?.[key]
    return name === undefined ? fallback : name
  }
  const comment = (text, indent) => text ? [indent + '/** ' + text + ' */'] : []

  const operations = Object.entries(document.paths).flatMap(([path, methods]) =>
    Object.entries(methods).map(([verb, operation]) => describe(path, verb.toUpperCase(), operation)))

  function describe(path, verb, operation) {
    const id = operation.operationId
    const parameters = operation.parameters ?? []
    const isRef = parameter => parameter.schema.$ref && schemas[refName(parameter.schema)].type === 'object'
    const query = parameters.filter(p => p.in === 'query')
    const objects = query.filter(isRef)
    if (objects.length > (query.length > 1 ? 0 : 1)) throw new Error('One query object, or single parameters: ' + id)
    const content = Object.entries(operation.requestBody?.content ?? {})
    const [status, response] = Object.entries(operation.responses)[0]
    const [[mime, answer] = []] = Object.entries(response.content ?? {})
    return {
      id, path, verb, note: operation.description, confirms: operation['x-confirms'],
      open: operation.security?.length === 0,
      retry: parameters.some(p => p.in === 'header' && p.name === 'Idempotency-Key'),
      segments: parameters.filter(p => p.in === 'path').map(p => ({ field: p.name, name: camel(p.name), schema: p.schema })),
      query: objects.length ? { name: objects[0].name, schema: objects[0].schema }
        : query.length ? { fields: query.map(p => ({ field: p.name, schema: p.schema, required: !!p.required })) } : undefined,
      body: content.length && content[0][0] === 'application/json'
        ? { name: operation.requestBody['x-name'] ?? 'input', schema: content[0][1].schema } : undefined,
      bytes: content.length > 0 && content[0][0] !== 'application/json',
      flat: !!operation['x-flat'],
      redirect: status === '302',
      binary: !!mime && mime !== 'application/json',
      result: mime === 'application/json' ? answer.schema : undefined,
    }
  }

  const fieldsOf = schema => Object.entries(schema.properties ?? {}).map(([field, value]) =>
    ({ field, schema: value, required: (schema.required ?? []).includes(field) }))

  /** The payload of a call: one object argument, or its fields as arguments. */
  function payload(operation, language) {
    const source = operation.query ?? operation.body
    if (!source) return
    if (source.fields) return { fields: source.fields }
    const ref = source.schema.$ref ? refName(source.schema) : undefined
    const schema = ref ? schemas[ref] : source.schema
    if (!ref || operation.flat || flat[language]?.includes(operation.id)) return { fields: fieldsOf(schema), ref }
    return { name: source.name, ref, optional: !schema.required?.length, schema }
  }

  /** Schemas that a language needs, in the order of the contract. */
  function reached(language) {
    const found = new Set()
    const visit = schema => {
      if (schema.$ref) {
        const name = refName(schema)
        if (schema['x-of']) visit(schema['x-of'])
        if (found.has(name)) return
        found.add(name)
        visit(schemas[name])
      }
      for (const [field, value] of Object.entries(schema.properties ?? {})) visit(value)
      if (schema.items) visit(schema.items)
      if (typeof schema.additionalProperties === 'object') visit(schema.additionalProperties)
    }
    for (const operation of operations) {
      const input = payload(operation, language)
      if (input?.ref && (!input.fields || language === 'swift')) visit({ $ref: '#/' + input.ref })
      else input?.fields.forEach(field => visit(field.schema))
      if (operation.result) visit(operation.result)
    }
    return Object.keys(schemas).filter(name => found.has(name))
  }

  const isGeneric = schema => JSON.stringify(schema).includes('"x-parameter"')
  const visible = (language, name) => fieldsOf(schemas[name]).filter(({ field }) => rename(language, name + '.' + field) !== null)

  // ---- TypeScript ----

  const tsName = name => rename('typescript', name, client + name)
  function ts(schema) {
    const plain = (() => {
      if (schema['x-parameter']) return 'T'
      if (schema.$ref) {
        const target = schemas[refName(schema)]
        return target.enum ? ts(target) : tsName(refName(schema)) + (schema['x-of'] ? '<' + ts(schema['x-of']) + '>' : '')
      }
      if ('const' in schema) return JSON.stringify(schema.const)
      if (schema.enum) return schema.enum.map(value => "'" + value + "'").join(' | ')
      switch (typeOf(schema)) {
        case 'string': return 'string'
        case 'boolean': return 'boolean'
        case 'integer': case 'number': return 'number'
        case 'array': return ts(schema.items).replace(/^(.*\|.*)$/, '($1)') + '[]'
        case 'object': return 'Record<string, ' + (typeof schema.additionalProperties === 'object' ? ts(schema.additionalProperties) : 'unknown') + '>'
      }
      return 'unknown'
    })()
    return plain + (nullable(schema) ? ' | null' : '')
  }

  function typescript() {
    const models = reached('typescript').filter(name => !schemas[name].enum).flatMap(name => {
      const generic = isGeneric(schemas[name]) ? '<T>' : ''
      return [...comment(schemas[name].description, ''), 'export interface ' + tsName(name) + generic + ' {',
        ...visible('typescript', name).flatMap(({ field, schema, required }) => [
          ...comment((schema.deprecated ? '@deprecated ' : '') + (schema.description ?? ''), '  ').filter(() => schema.description),
          '  ' + field + (required ? '' : '?') + ': ' + ts(schema)]), '}', '']
    })
    const header = '// Generated by sdk/typescript/tool/generate.mjs from sdk/contract/openapi.json. Do not edit.'
    if (api === 'models') return { 'typescript/src/models.ts': [header, ...models].slice(0, -1).join('\n') + '\n' }

    const calls = operations.flatMap(operation => {
      const input = payload(operation, 'typescript')
      const path = operation.segments.reduce((text, { field, name, schema }) =>
        text.replace('{' + field + '}', '${' + (schema.type === 'integer' ? name : 'segment(' + name + ')') + '}'), operation.path)
      const target = operation.segments.length ? '`' + path + '`' : "'" + path + "'"
      const parameters = operation.segments.map(({ name, schema }) => name + ': ' + ts(schema))
      const checks = operation.segments.filter(({ schema }) => schema.minimum !== undefined).map(({ name, schema }) =>
        '    if (!Number.isSafeInteger(' + name + ') || ' + name + ' < ' + schema.minimum + ") throw new RangeError('Invalid " + name + "')")
      let data
      if (input?.fields) {
        for (const { field, schema, required } of input.fields) {
          const name = camel(field)
          parameters.push(name + ('default' in schema ? ' = ' + (JSON.stringify(schema.default) === '""' ? "''" : JSON.stringify(schema.default))
            : (required ? ': ' : '?: ') + ts(schema)))
          if (schema.minLength) checks.push('    if (!' + name + "?.trim()) throw new TypeError('Expected a nonempty " + name + "')")
        }
        data = '{ ' + input.fields.map(({ field }) => camel(field) === field ? field : field + ': ' + camel(field)).join(', ') + ' }'
      } else if (input) {
        parameters.push(input.name + ': ' + tsName(input.ref) + (input.optional ? ' = {}' : ''))
        data = input.name
      }
      const options = ['signal']
      if (operation.bytes) {
        parameters.push('bytes: Uint8Array')
        options.push('query: ' + data)
        data = 'bytes'
      }
      if (operation.retry) {
        parameters.push('idempotencyKey: string')
        checks.push("    if (!idempotencyKey?.trim()) throw new TypeError('Idempotency key required')")
        options.push('idempotencyKey')
      }
      if (operation.open) options.push("auth: 'public'")
      if (operation.bytes || operation.binary) options.push('transfer: true')
      const wait = input?.fields?.find(({ schema }) => schema['x-wait-seconds'])
      if (wait) options.push('waitMs: ' + camel(wait.field) + ' ? ' + wait.schema['x-wait-seconds'] * 1000 + ' : 0')
      const note = comment(operation.note, '  ')
      if (operation.redirect) {
        return [...note, '  ' + operation.id + '(' + parameters.join(', ') + '): string {', ...checks,
          '    return this.#http.endpoint(' + target + ').href', '  }', '']
      }
      parameters.push('signal?: AbortSignal')
      const result = operation.binary ? 'Uint8Array<ArrayBuffer>' : operation.result ? ts(operation.result) : 'void'
      const call = 'this.#http.' + (operation.binary ? 'bytes' : 'request') + "('" + operation.verb + "', " + target + ', ' +
        (data ?? '{}') + ', { ' + options.join(', ') + ' })'
      const confirms = Object.entries(operation.confirms ?? {})
      return [...note, '  ' + (confirms.length ? 'async ' : '') + operation.id + '(' + parameters.join(', ') + '): Promise<' + result + '> {', ...checks,
        ...(confirms.length ? ['    const result: ' + result + ' = await ' + call,
          ...confirms.map(([filter, field]) => '    if (' + camel(filter) + ' && result.' + field + " !== true) throw new Error('The service did not confirm " + field.replaceAll('_', '-') + " filtering')"),
          '    return result'] : ['    return ' + call]), '  }', '']
    })
    const base = api === 'base'
    const segments = operations.some(o => o.segments.some(s => s.schema.type !== 'integer'))
    return { ['typescript/src/' + (base ? 'api' : lower) + '.ts']: [header,
      'import { Http, ' + (segments ? 'segment, ' : '') + "type HttpOptions } from './http.js'", '', ...models,
      ...comment(document.info.description, ''), 'export ' + (base ? 'abstract ' : '') + 'class ' + client + (base ? 'Api' : 'Client') + ' {', '  readonly #http: Http', '',
      '  constructor(options: HttpOptions) {', '    this.#http = new Http(options)', '  }', '',
      ...calls.slice(0, -1), '}', ''].join('\n') }
  }

  // ---- Swift ----

  const swiftModel = name => rename('swift', name, name)
  function swift(schema, scope = '') {
    if (schema['x-parameter']) return 'T'
    if (schema.$ref) return scope + swiftModel(refName(schema)) + (schema['x-of'] ? '<' + swift(schema['x-of'], scope) + '>' : '')
    switch (typeOf(schema)) {
      case 'string': return schema.contentEncoding === 'base64' ? 'Data' : 'String'
      case 'boolean': return 'Bool'
      case 'integer': return 'Int'
      case 'number': return 'Double'
      case 'array': return '[' + swift(schema.items, scope) + ']'
      case 'object': return '[String: ' + (typeof schema.additionalProperties === 'object' ? swift(schema.additionalProperties, scope) : 'JSONValue') + ']'
    }
    if ('const' in schema) return 'Bool'
    return 'JSONValue'
  }
  const literal = value => JSON.stringify(value)

  function swiftModels(name) {
    const type = schemas[name]
    if (type.enum) {
      return helpers.swiftEnum({ name: swiftModel(name), values: Object.fromEntries(type.enum.map(value => [value, 0])) }, value => swiftName(camel(value)))
    }
    const fields = visible('swift', name).map(({ field, schema, required }) => {
      const optional = !required || nullable(schema)
      return { field, name: camel(field), key: swiftName(camel(field)), type: (types.swift?.[name + '.' + field] ?? swift(schema)) + (optional ? '?' : ''), initial: optional ? ' = nil' : '' }
    })
    return ['    public struct ' + swiftModel(name) + (isGeneric(type) ? '<T: Codable & Sendable>' : '') + ': Codable, Sendable {',
      ...fields.map(f => '        public var ' + f.key + ': ' + f.type), '', '        public init(',
      fields.map(f => '            ' + f.key + ': ' + f.type + f.initial).join(',\n'), '        ) {',
      ...fields.map(f => '            self.' + f.name + ' = ' + f.key), '        }',
      ...(fields.some(f => f.field !== f.name) ? ['', '        private enum CodingKeys: String, CodingKey {',
        ...fields.map(f => '            case ' + f.key + (f.field === f.name ? '' : ' = "' + f.field + '"')), '        }'] : []), '    }']
  }

  function swiftFiles() {
    const directory = 'swift/Sources/Luminyra' + client + '/'
    const header = '// Generated by sdk/typescript/tool/generate.mjs from sdk/contract/openapi.json. Do not edit.'
    const models = reached('swift').flatMap(name => [...swiftModels(name), ''])
    const files = { [directory + 'Models.swift']: [header, ...(models.some(line => /: Data\b/.test(line)) ? ['import Foundation', ''] : []), 'extension ' + client + ' {', ...models.slice(0, -1), '}', ''].join('\n') }
    if (api === 'models') return files

    const calls = operations.flatMap(operation => {
      const input = payload(operation, 'swift')
      const path = '"' + operation.segments.reduce((text, { field, name, schema }) =>
        text.replace('{' + field + '}', '\\(' + (schema.type === 'integer' ? name : 'segment(' + name + ')') + ')'), operation.path) + '"'
      const parameters = operation.segments.map(({ name, schema }) => name + ': ' + swift(schema))
      const checks = operation.segments.filter(({ schema }) => schema.minimum !== undefined).map(({ name, schema }) =>
        '        guard ' + name + ' >= ' + schema.minimum + ' else { throw ' + client + '.ClientError.invalidInput }')
      const args = ['"' + operation.verb + '"', path]
      if (input?.fields) {
        for (const { field, schema, required } of input.fields) {
          const name = camel(field)
          parameters.push(name + ': ' + swift(schema, client + '.') + (required || 'default' in schema ? '' : '?') +
            ('default' in schema ? ' = ' + literal(schema.default) : required ? '' : ' = nil'))
          if (schema.minLength) checks.push('        try validateHeader(' + name + ')')
        }
        if (input.ref) {
          args.push(client + '.' + swiftModel(input.ref) + '(' + input.fields.map(({ field }) => camel(field) + ': ' + camel(field)).join(', ') + ')')
        } else {
          if (new Set(input.fields.map(({ schema }) => swift(schema))).size > 1) throw new Error('Name the schema of ' + operation.id)
          args.push('[' + input.fields.map(({ field }) => '"' + field + '": ' + camel(field)).join(', ') + ']' +
            (input.fields.some(f => !f.required && !('default' in f.schema)) ? '.compactMapValues { $0 }' : ''))
        }
      } else if (input) {
        parameters.push((parameters.length ? '' : '_ ') + input.name + ': ' + client + '.' + swiftModel(input.ref) + (input.optional ? ' = .init()' : ''))
        args.push(input.name)
        for (const { field, schema } of fieldsOf(input.schema).filter(f => 'const' in f.schema)) {
          checks.push('        guard ' + input.name + '.' + camel(field) + ' != ' + !schema.const + ' else { throw ' + client + '.ClientError.invalidInput }')
        }
      }
      if (operation.open) args.push('auth: .none')
      if (operation.retry) {
        parameters.push('idempotencyKey: String')
        args.push('headers: ["Idempotency-Key": idempotencyKey]')
      }
      if (operation.bytes) {
        parameters.push('bytes: Data')
        args.push('bytes: bytes')
      }
      const wait = input?.fields?.find(({ schema }) => schema['x-wait-seconds'])
      if (wait) args.push('wait: ' + camel(wait.field) + ' == nil ? 0 : ' + wait.schema['x-wait-seconds'])
      const note = operation.note ? ['    /// ' + operation.note] : []
      const name = rename('swift', operation.id, operation.id)
      if (operation.redirect) {
        return [...note, '    public func ' + name + '(' + parameters.join(', ') + ') throws -> URL {', '        try endpoint(' + path + ')', '    }', '']
      }
      const confirms = Object.entries(operation.confirms ?? {})
      const result = operation.binary ? 'Data' : operation.result && swift(operation.result, client + '.')
      const statements = [...checks]
      if (confirms.length) {
        statements.push('        let result: ' + result + ' = try await request(' + args.join(', ') + ')',
          ...confirms.map(([filter, field]) => '        guard ' + camel(filter) + ' != true || result.' + camel(field) + ' == true else { throw ' + client + '.ClientError.invalidResponse }'),
          '        return result')
      } else {
        const call = operation.binary ? 'try await raw(' + args.join(', ') + ').0'
          : (result ? 'try await request(' : '_ = try await raw(') + args.join(', ') + ')'
        statements.push('        ' + (result && checks.length ? 'return ' : '') + call)
      }
      return [...note, '    public func ' + name + '(' + parameters.join(', ') + ') async throws' + (result ? ' -> ' + result : '') + ' {', ...statements, '    }', '']
    })
    files[directory + 'API.swift'] = [header, 'import Foundation', '', 'extension ' + client + 'Client {', ...calls.slice(0, -1), '}', ''].join('\n')
    return files
  }

  // ---- Kotlin ----

  const kotlinModel = name => rename('kotlin', name, client + name)
  function kotlin(schema) {
    if (schema['x-parameter']) return 'T'
    if (schema.$ref) return kotlinModel(refName(schema)) + (schema['x-of'] ? '<' + kotlin(schema['x-of']) + '>' : '')
    switch (typeOf(schema)) {
      case 'string': return 'String'
      case 'boolean': return 'Boolean'
      case 'integer': return schema.format === 'int32' ? 'Int' : 'Long'
      case 'number': return 'Double'
      case 'array': return 'List<' + kotlin(schema.items) + '>'
      case 'object': return typeof schema.additionalProperties === 'object' ? 'Map<String, ' + kotlin(schema.additionalProperties) + '>' : 'JsonObject'
    }
    if ('const' in schema) return 'Boolean'
    return 'JsonElement'
  }

  function kotlinModels(name) {
    const type = schemas[name]
    const model = kotlinModel(name)
    if (type.enum) {
      return ['@Serializable', ...helpers.kotlinEnum({ name: model, values: Object.fromEntries(type.enum.map(value => [value, 0])) }, value => value.toUpperCase())]
    }
    return ['@Serializable', 'data class ' + model + (isGeneric(type) ? '<T>' : '') + '(',
      ...visible('kotlin', name).map(({ field, schema, required }) => {
        const key = rename('kotlin', name + '.' + field, kotlinName(camel(field)))
        const optional = !required || nullable(schema)
        const initial = optional ? '? = null' : typeOf(schema) === 'array' ? ' = emptyList()' : ''
        return '    ' + (key === field || key === '`' + field + '`' ? '' : '@SerialName("' + field + '") ') + 'val ' + key + ': ' + kotlin(schema) + initial + ','
      }), ') {', '    override fun toString(): String = "' + model + '([redacted])"', '}']
  }

  function kotlinFiles() {
    const directory = 'kotlin/src/commonMain/kotlin/dev/luminyra/' + lower + '/'
    const header = ['// Generated by sdk/typescript/tool/generate.mjs from sdk/contract/openapi.json. Do not edit.', 'package dev.luminyra.' + lower, '']
    const models = reached('kotlin').flatMap(name => [...kotlinModels(name), ''])
    const files = { [directory + 'Models.kt']: [...header, ...(models.includes('@JvmInline') ? ['import kotlin.jvm.JvmInline'] : []), 'import kotlinx.serialization.SerialName', 'import kotlinx.serialization.Serializable',
      'import kotlinx.serialization.json.*', '', ...models].join('\n') }
    if (api === 'models') return files

    const calls = operations.flatMap(operation => {
      const input = payload(operation, 'kotlin')
      const path = '"' + operation.segments.reduce((text, { field, name, schema }) =>
        text.replace('{' + field + '}', schema.type === 'integer' ? '$' + name : '${segment(' + name + ')}'), operation.path) + '"'
      const parameters = operation.segments.map(({ name, schema }) => name + ': ' + kotlin(schema))
      const checks = operation.segments.filter(({ schema }) => schema.minimum !== undefined).map(({ name, schema }) =>
        '        require(' + name + ' >= ' + schema.minimum + ') { "Invalid ' + name + '" }')
      const args = ['"' + operation.verb + '"', path]
      if (input?.fields) {
        const query = !!operation.query
        for (const { field, schema, required } of input.fields) {
          const fixed = required || 'default' in schema
          parameters.push(camel(field) + ': ' + kotlin(schema) + (fixed ? '' : '?') +
            ('default' in schema ? ' = ' + literal(schema.default) : required ? '' : ' = null'))
          if (schema.minLength) checks.push('        require(' + camel(field) + '.isNotBlank()) { "Expected a nonempty ' + camel(field) + '" }')
        }
        args.push('buildJsonObject { ' + input.fields.map(({ field, schema, required }) => {
          const put = 'put("' + field + '", ' + (required || query || 'default' in schema ? camel(field) : 'it') + ')'
          return required || query || 'default' in schema ? put : camel(field) + '?.let { ' + put + ' }'
        }).join('; ') + ' }')
      } else if (input) {
        const type = kotlinModel(input.ref)
        parameters.push(input.name + ': ' + type + (input.optional ? ' = ' + type + '()' : ''))
        args.push('json(' + input.name + ')')
        for (const { field, schema } of fieldsOf(input.schema).filter(f => 'const' in f.schema)) {
          checks.push('        require(' + input.name + '.' + camel(field) + ' != ' + !schema.const + ') { "Unsupported ' + camel(field) + ' filter" }')
        }
      }
      if (operation.open) args.push('auth = Auth.PUBLIC')
      if (operation.retry) {
        parameters.push('idempotencyKey: String')
        args.push('idempotencyKey = idempotencyKey')
      }
      if (operation.bytes) {
        parameters.push('bytes: ByteArray')
        args.push('bytes = bytes')
      }
      if (operation.bytes || operation.binary) args.push('transfer = true')
      const wait = input?.fields?.find(({ schema }) => schema['x-wait-seconds'])
      if (wait) args.push('waitMs = if (' + camel(wait.field) + ' == null) 0 else ' + wait.schema['x-wait-seconds'] * 1000)
      const note = comment(operation.note, '    ')
      if (operation.redirect) {
        return [...note, '    fun ' + operation.id + '(' + parameters.join(', ') + '): String = http.url(' + path + ').toString()', '']
      }
      const result = operation.binary ? 'ByteArray' : operation.result ? kotlin(operation.result) : 'Unit'
      const signature = '    suspend fun ' + operation.id + '(' + parameters.join(', ') + '): ' + result
      const call = 'http.request(' + args.join(', ') + ')'
      const confirms = Object.entries(operation.confirms ?? {})
      if (!checks.length && !confirms.length) return [...note, signature + ' =', '        ' + call, '']
      return [...note, signature + ' {', ...checks, ...(confirms.length ? [
        '        val result: ' + result + ' = ' + call,
        ...confirms.map(([filter, field]) => '        check(' + camel(filter) + ' != true || result.' + camel(field) + ' == true) { "The service did not confirm ' + field.replaceAll('_', '-') + ' filtering" }'),
        '        return result'] : ['        return ' + call]), '    }', '']
    })
    const base = api === 'base'
    const name = client + (base ? 'Api' : 'Client')
    const open = operations.some(operation => operation.open)
    files[directory + name + '.kt'] = [...header, 'import io.ktor.client.HttpClient', 'import kotlinx.serialization.json.*', '',
      ...comment(document.info.description, ''),
      (base ? 'abstract ' : '') + 'class ' + name + (base ? ' internal constructor(' : '('), '    baseUrl: String,',
      '    accessToken: suspend () -> String?' + (open ? ' = { null }' : '') + ',',
      '    httpClient: HttpClient' + (base ? '' : ' = defaultHttpClient()') + ',', ') {',
      '    private val http = ServiceHttp(baseUrl, accessToken, httpClient)', '', ...calls.slice(0, -1), '}', ''].join('\n')
    return files
  }

  return { typescript, swift: swiftFiles, kotlin: kotlinFiles }
}
