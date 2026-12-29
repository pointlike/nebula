import { validate, type Schema } from "./inputs.ts"
import { checkSignalText, type Signal } from "./events.ts"
import { validIdentifier, type Pipeline as Declaration } from "./scheduling.ts"
import type { Task } from "./sdk.ts"

// A catalog launch supplies one JSON value. Derive its shape from the lazy
// callable, preserving optional arguments and excluding task dependencies.
type Pipeline = (input: never) => Task<unknown>
type Raw<P extends Pipeline> = Exclude<Parameters<P>[0], Task<unknown> | undefined>
type Input<P extends Pipeline> = Parameters<P> extends [] ? null
  : unknown extends Raw<P> ? string | boolean | number | null | readonly unknown[] | Record<string, unknown> : Raw<P>
// The mapper supplies the callable's input; simulation returns the validated
// value, including defaults at every depth.
type Normalized<P extends Pipeline> = P extends Declaration<infer _A, infer _O, infer N> ? N : unknown
type CheckedInput<P extends Pipeline> = unknown extends Normalized<P> ? Input<P> : Normalized<P>
// Resolve the target first so a mapper returning an enum literal keeps its
// contextual type instead of widening it to string.
type Mapping<P extends Pipeline, E> = Input<P> extends infer I
  ? [E] extends [never] ? I : I | ((event: E) => I)
  : never
type WithInput<P extends Pipeline, E = never> = [] extends Parameters<P>
  ? { input?: Mapping<P, E> } : { input: Mapping<P, E> }
type Options<T> = {} extends T ? [options?: T] : [options: T]
type Schedule<P extends Pipeline> = WithInput<P> & {
  revision?: string
  missed?: "skip" | "latest" | "all"
  limit?: number
}
type EventOptions<E> = {
  when?: (event: E) => boolean
  keepPayload?: boolean
  revision?: string
}

export type WebhookEvent<B = any> = { body: B }
type GitKind = "push" | "tag" | "pull_request"
export type GitEvent = WebhookEvent & {
  event?: GitKind
  repository: string
  branch: string
  tag: string
  commit: { sha: string }
  head: { sha: string }
  action: string
}
export type CompletionEvent = {
  run: { id: string, project: string, pipeline: string, revision: string, status: "passed" | "failed" | "canceled" }
}
type GitOptions<P extends Pipeline> = EventOptions<GitEvent> & WithInput<P, GitEvent> & {
  provider?: "github" | "gitlab"
  secretEnv: string
  repository?: string
}
type CompletionOptions<P extends Pipeline> = EventOptions<CompletionEvent> & WithInput<P, CompletionEvent>

type Spec = {
  kind: "cron" | "interval" | "webhook" | "github" | "gitlab" | "completion" | "subscription"
  event?: string
  repository?: string
  branches?: readonly string[]
  tags?: readonly string[]
}
const details = Symbol("trigger")
export type Trigger<P extends Pipeline = Pipeline, S extends Spec = Spec> = {
  readonly spec: Readonly<S & { revision?: string, keepPayload?: boolean }>
  readonly [details]: {
    target: P
    source?: Pipeline
    stream?: Stream
    fields?: Schema
    input: unknown
    when?: (event: any) => boolean
  }
}

function checkKeys(value: object, allowed?: string[]) {
  if (!value || typeof value !== "object" || ![Object.prototype, null].includes(Object.getPrototypeOf(value))) {
    throw new TypeError("Expected a plain object")
  }
  if (allowed) {
    for (const key of Object.keys(value)) {
      if (!allowed.includes(key)) throw new TypeError(`Unknown option "${key}"`)
    }
  }
}

function text(value: string, name: string) {
  if (typeof value !== "string" || !value.trim()) throw new TypeError(`Expected ${name}`)
  return value
}

function inputs(target: Pipeline): Schema | undefined {
  const metadata = typeof target === "function" && Object.getOwnPropertyDescriptor(target, "__nebulaMetadata")?.value
  if (!metadata) throw new TypeError("Expected a pipeline")
  return metadata.inputs
}

function trigger<P extends Pipeline, const S extends Spec>(
  target: P, spec: S, options: { input?: unknown } & EventOptions<any>,
  { source, stream }: { source?: Pipeline, stream?: Stream } = {},
): Trigger<P, S> {
  const { revision, keepPayload, when, input: supplied } = options
  if (revision !== undefined && !/^[0-9a-f]{64}$/.test(text(revision, "a revision digest"))) {
    throw new TypeError("Invalid revision digest")
  }
  if (keepPayload !== undefined && typeof keepPayload !== "boolean") throw new TypeError("Invalid keepPayload")
  if (when !== undefined && typeof when !== "function") throw new TypeError("Expected a when predicate")
  const fields = inputs(target)
  if (source !== undefined) inputs(source)
  // An omitted input takes the request body or subscribed event data verbatim.
  const input = supplied === undefined && spec.kind !== "webhook" && !stream ? fields ? {} : null
    : supplied && typeof supplied === "object" ? json(supplied, fields) : supplied
  return Object.freeze({
    spec: Object.freeze({ ...spec, revision, keepPayload }),
    [details]: Object.freeze({ target, source, stream, fields, when, input }),
  })
}

function timing(options: { missed?: string, limit?: number, input?: unknown }, cron: boolean) {
  const keys = ["missed", "limit", "revision", "input"]
  if (cron) keys.push("timezone")
  checkKeys(options, keys)
  const { missed = "latest", limit } = options
  if (!["skip", "latest", "all"].includes(missed)) throw new TypeError("Invalid missed policy")
  if (limit !== undefined && (!Number.isInteger(limit) || limit < 1 || limit > 100)) throw new RangeError("Expected limit from 1 to 100")
  if (typeof options.input === "function") throw new TypeError("Expected a static schedule input")
  return { missed, limit }
}

/** Start runs on a five-field cron schedule in the given time zone (UTC by default). */
export function schedule<P extends Pipeline>(
  cron: string, target: P, ...[options]: Options<Schedule<P> & { timezone?: string }>
) {
  const policy = timing(options ?? {}, true)
  const timezone = options?.timezone === undefined ? "UTC" : text(options.timezone, "a timezone")
  return trigger(target, { kind: "cron", cron: text(cron, "a cron expression"), timezone, ...policy }, options ?? {})
}

/** Start runs at a fixed interval, such as `"15m"`. Use `sleep` to wait inside an existing run. */
export function interval<P extends Pipeline>(every: string, target: P, ...[options]: Options<Schedule<P>>) {
  const policy = timing(options ?? {}, false)
  return trigger(target, { kind: "interval", every: text(every, "an interval"), ...policy }, options ?? {})
}

const eventKeys = ["revision", "keepPayload", "when", "input"]

function secret(name: string) {
  if (!/^[a-zA-Z_][a-zA-Z0-9_]{0,127}$/.test(text(name, "a secret environment variable"))) {
    throw new TypeError("Invalid secretEnv")
  }
  return name
}

/** When input is omitted the JSON request body is the pipeline input. */
export function webhook<P extends Pipeline, B = any>(target: P, options: EventOptions<WebhookEvent<B>> & {
  authentication?: "bearer" | "hmac"
  secretEnv: string
  input?: Mapping<P, WebhookEvent<B>>
}) {
  checkKeys(options, [...eventKeys, "authentication", "secretEnv"])
  const { authentication = "bearer", secretEnv } = options
  if (authentication !== "bearer" && authentication !== "hmac") throw new TypeError("Invalid authentication")
  return trigger(target, { kind: "webhook", authentication, secretEnv: secret(secretEnv) }, options)
}

function patterns(values?: readonly string[]) {
  if (values === undefined) return
  if (!Array.isArray(values) || values.length > 100) throw new TypeError("Expected up to 100 Git filters")
  if (!values.length) return
  return Object.freeze(Array.from(values, value => text(value, "a Git pattern")))
}

function gitTrigger<P extends Pipeline>(event: GitKind, target: P, options: GitOptions<P> & {
  branches?: readonly string[], tags?: readonly string[]
}) {
  checkKeys(options, [...eventKeys, "provider", "secretEnv", "repository", event === "tag" ? "tags" : "branches"])
  const { provider = "github", secretEnv, repository, branches, tags } = options
  if (provider !== "github" && provider !== "gitlab") throw new TypeError("Invalid Git provider")
  if (repository !== undefined) text(repository, "a repository")
  return trigger(target, {
    kind: provider, event, repository, branches: patterns(branches), tags: patterns(tags),
    authentication: provider === "github" ? "hmac" : "token", secretEnv: secret(secretEnv),
  }, options)
}

export const git = {
  push<P extends Pipeline>(target: P, options: GitOptions<P> & { branches?: readonly string[] }) {
    return gitTrigger("push", target, options)
  },
  tag<P extends Pipeline>(target: P, options: GitOptions<P> & { tags?: readonly string[] }) {
    return gitTrigger("tag", target, options)
  },
  pullRequest<P extends Pipeline>(target: P, options: GitOptions<P> & { branches?: readonly string[] }) {
    return gitTrigger("pull_request", target, options)
  },
}

export function onSuccess<P extends Pipeline>(source: Pipeline, target: P, ...[options]: Options<CompletionOptions<P>>) {
  checkKeys(options ?? {}, eventKeys)
  return trigger(target, { kind: "completion", event: "success" }, options ?? {}, { source })
}

export function onCompletion<P extends Pipeline>(source: Pipeline, target: P, ...[options]: Options<CompletionOptions<P>>) {
  checkKeys(options ?? {}, eventKeys)
  return trigger(target, { kind: "completion", event: "completed" }, options ?? {}, { source })
}

type Names<E> = Extract<keyof E, string>
export type SourceEvent<E extends object = Record<string, unknown>> = {
  [K in Names<E>]: { type: K, data: E[K] }
}[Names<E>]

type Credentials = { secretEnv: string }
type SourceSpec = Credentials & {
  kind: "external" | "webhook"
  authentication: "bearer" | "hmac" | "token"
  dynamic: boolean
  events?: readonly string[]
  provider?: string
  header?: string
  prefix?: string
  encoding?: "hex" | "base64"
  timestampHeader?: string
  toleranceSeconds?: number
  deliveryHeader?: string
  eventHeader?: string
  headers?: readonly string[]
}

const adapter = Symbol("source")
type Normalize = (raw: any) => SourceEvent | null
type Decoder = (raw: unknown) => unknown
type EventTable = Map<string, Decoder | undefined>
type Stream = { readonly [adapter]: { spec: SourceSpec, normalize: Normalize } }
export type SignalEvent<D = unknown> = { runId: string, key: string, data: D }
type Routable<E> = {
  [K in Names<E>]: unknown extends E[K] ? K
    : [E[K]] extends [SignalEvent] ? keyof E[K] extends keyof SignalEvent ? K : never
    : never
}[Names<E>]
const routing = Symbol("signal route")
export type SignalRoute<D = unknown> = {
  readonly [routing]: { stream: Stream, event: string, target: Pipeline, signal: string, data?: D }
}
type Destination = { name: string, pipeline: string, signal: string }

// Structural assignability alone allows extra fields. Schema objects are
// closed at every depth, including array items. Distribute over event unions
// so an extra field on any variant requires a projection.
type ExtraFields<D, I> = unknown extends I ? never : unknown extends D ? never
  : D extends readonly (infer V)[] ? NonNullable<I> extends readonly (infer T)[] ? ExtraFields<V, T> : never
  : D extends object ? {
    [K in keyof D]-?: K extends keyof NonNullable<I> ? ExtraFields<D[K], NonNullable<I>[K]> : K
  }[keyof D] : never

// Unknown data is checked at admission. Only schema-backed targets have a
// normalized input type; ordinary pipelines retain structural assignability.
type Subscription<P extends Pipeline, D> = EventOptions<D> & (
  unknown extends D ? { input?: Mapping<P, D> }
  : [D, ExtraFields<D, Normalized<P>>] extends [Input<P>, never] ? { input?: Mapping<P, D> }
  : { input: Mapping<P, D> }
)
export type Source<E extends object = Record<string, unknown>> = Stream & {
  /** Subscribe to one event type. Both callbacks receive its data, which
   * is also the default pipeline input. Supply `input` to project away
   * fields outside the target's schema, including nested fields. */
  on<K extends Names<E>, P extends Pipeline>(
    event: K, target: P, ...options: Options<Subscription<P, E[K]>>
  ): Trigger<P, { kind: "subscription", event: K }>
  /** Send {runId, key, data} to an existing run of target. Use a source
   * decoder to validate or reshape the payload before routing. */
  route<K extends Routable<E>>(
    event: K, target: Pipeline, signal: Signal<unknown>,
  ): SignalRoute<E[K] extends SignalEvent<infer D> ? D : unknown>
}
/** The event map of a source, including data inferred from decoders. */
export type SourceEvents<S extends Stream> = S extends Source<infer E> ? E : Record<string, unknown>

function eventName(type: string, events?: EventTable) {
  identifier(type)
  if (events && !events.has(type)) throw new TypeError(`Unknown event type "${type}"`)
  return type
}

function envelope(value: SourceEvent, events?: EventTable) {
  checkKeys(value, ["type", "data"])
  if (value.data === undefined) throw new TypeError("Expected event data")
  return { type: eventName(value.type, events), data: value.data }
}

function bindSource(spec: SourceSpec, normalize: Normalize, events?: EventTable): Source {
  if (events) spec.events = Object.freeze(Array.from(events.keys()))
  const stream: Source = {
    [adapter]: Object.freeze({ spec: Object.freeze(spec), normalize }),
    on(event, target, options = {}) {
      checkKeys(options, eventKeys)
      eventName(event, events)
      return trigger(target, { kind: "subscription", event }, options, { stream })
    },
    route(event, target, signal) {
      if (arguments.length !== 3 || typeof signal !== "function") throw new TypeError("Expected a signal")
      eventName(event, events)
      inputs(target)
      return Object.freeze({
        [routing]: Object.freeze({ stream, event, target, signal: identifier(signal.signalName) }),
      })
    },
  }
  return Object.freeze(stream)
}

/** External JSON source. An event list restricts types without a VM. A map
 * of synchronous decoders also validates data and infers subscription types.
 * Throw from a decoder to reject the whole event before any routing. */
export function source<const K extends string>(options: Credentials & { events: readonly K[] }): Source<Record<K, unknown>>
export function source<E extends object = Record<string, unknown>>(options: Credentials & {
  events?: readonly Names<E>[] | { [K in keyof E]: (raw: unknown) => Exclude<E[K], PromiseLike<unknown> | void> }
}): Source<E>
export function source(options: Credentials & { events?: readonly string[] | Record<string, Decoder> }) {
  checkKeys(options, ["secretEnv", "events"])
  const { secretEnv, events } = options
  let table: EventTable | undefined
  let dynamic = false
  if (events !== undefined) {
    table = new Map()
    if (Array.isArray(events)) {
      for (const name of events) table.set(identifier(name), undefined)
      if (table.size !== events.length) throw new TypeError("Expected unique event types")
    } else {
      checkKeys(events)
      dynamic = true
      for (const [name, decode] of Object.entries(events)) {
        if (typeof decode !== "function") throw new TypeError("Expected an event decoder")
        table.set(identifier(name), decode)
      }
    }
    if (!table.size) throw new TypeError("Expected at least one event type")
  }
  return bindSource({
    kind: "external", secretEnv: secret(secretEnv), authentication: "bearer", dynamic,
  }, raw => {
    const { type, data } = envelope(raw, table)
    const decode = table?.get(type)
    return { type, data: decode ? decode(data) : data }
  }, table)
}

export type WebhookRequest = {
  event: string
  body: unknown
  /** Selected extra headers only, keyed by lowercase name. */
  headers: Readonly<Record<string, string | undefined>>
}
export type WebhookAuthentication = "bearer" | "hmac"
  | {
    type: "hmac", header?: string, prefix?: string, encoding?: "hex" | "base64"
    /** Sign `unixSeconds.rawBody` and reject clock skew beyond the tolerance (default 300s). */
    timestamp?: { header: string, toleranceSeconds?: number }
  }
  | { type: "token", header: string }
type Provider<T> = {
  name: string
  authentication: WebhookAuthentication
  deliveryId: string
  eventType?: string
  headers?: readonly string[]
  normalize: (request: WebhookRequest) => T | null
}

function headerName(value: string) {
  if (typeof value !== "string" || !/^[a-zA-Z0-9][a-zA-Z0-9_-]{0,126}$/.test(value)) {
    throw new TypeError("Invalid header name")
  }
  return value
}

function verification(auth: WebhookAuthentication) {
  if (auth === "bearer") return { authentication: auth, header: "Authorization" } as const
  if (auth === "hmac") auth = { type: "hmac" }
  checkKeys(auth, auth?.type === "token" ? ["type", "header"] : ["type", "header", "prefix", "encoding", "timestamp"])
  if (auth.type === "token") return { authentication: auth.type, header: headerName(auth.header) } as const
  if (auth.type !== "hmac") throw new TypeError("Invalid webhook authentication")
  const { header = "X-Nebula-Signature", prefix = "sha256=", encoding = "hex", timestamp } = auth
  if (typeof prefix !== "string" || !/^[ -~]{0,128}$/.test(prefix)) throw new TypeError("Invalid signature prefix")
  if (encoding !== "hex" && encoding !== "base64") throw new TypeError("Invalid signature encoding")
  const policy = { authentication: auth.type, header: headerName(header), prefix, encoding } as const
  if (timestamp === undefined) return policy
  checkKeys(timestamp, ["header", "toleranceSeconds"])
  const { toleranceSeconds = 300 } = timestamp
  if (!Number.isInteger(toleranceSeconds) || toleranceSeconds < 1 || toleranceSeconds > 86400) {
    throw new TypeError("Expected a timestamp tolerance between 1 and 86400 seconds")
  }
  return { ...policy, timestampHeader: headerName(timestamp.header), toleranceSeconds }
}

/** Define a pure adapter once, then bind it to a secret environment name
 * for each source. Return null to acknowledge an ignored delivery. */
export function defineWebhookProvider<const T extends SourceEvent>(
  provider: Provider<T>,
): (options: Credentials) => Source<{ [Event in T as Event["type"]]: Event["data"] }>
export function defineWebhookProvider<E extends object>(
  provider: Provider<SourceEvent<E>>,
): (options: Credentials) => Source<E>
export function defineWebhookProvider(provider: Provider<SourceEvent>) {
  checkKeys(provider, ["name", "authentication", "deliveryId", "eventType", "headers", "normalize"])
  const { name, authentication, deliveryId, eventType, headers = [], normalize } = provider
  text(name, "a webhook provider name")
  if (typeof normalize !== "function") throw new TypeError("Expected a webhook normalizer")
  if (!Array.isArray(headers) || headers.length > 32) throw new TypeError("Expected up to 32 extra headers")
  const auth = verification(authentication)
  const reserved = new Set([
    auth.header.toLowerCase(), "authorization", "cookie", "set-cookie", "proxy-authorization", "x-api-key",
  ])
  function select(header: string) {
    const key = headerName(header).toLowerCase()
    if (reserved.has(key)) throw new TypeError(`Reserved or duplicate header "${header}"`)
    reserved.add(key)
    return header
  }
  if ("timestampHeader" in auth) select(auth.timestampHeader)
  const deliveryHeader = select(deliveryId)
  const eventHeader = eventType === undefined ? undefined : select(eventType)
  const extra = Object.freeze(Array.from(headers, select))
  const allowed = new Set(extra.map(h => h.toLowerCase()))
  return (options: Credentials) => {
    checkKeys(options, ["secretEnv"])
    return bindSource({
      kind: "webhook", provider: name, secretEnv: secret(options.secretEnv), ...auth,
      deliveryHeader, eventHeader, headers: extra, dynamic: true,
    }, raw => {
      checkKeys(raw, ["event", "body", "headers"])
      const { event = "", body } = raw
      if (typeof event !== "string" || (eventHeader && !event) || body === undefined) {
        throw new TypeError("Expected a webhook event and body")
      }
      const fields: Record<string, string> = Object.create(null)
      checkKeys(raw.headers ?? {})
      for (const [key, value] of Object.entries(raw.headers ?? {})) {
        const lower = key.toLowerCase()
        if (!allowed.has(lower)) continue
        if (typeof value !== "string" || lower in fields) throw new TypeError(`Invalid header "${key}"`)
        fields[lower] = value
      }
      const result = normalize({ event: eventHeader ? event : "", body, headers: fields })
      return result === null ? null : envelope(result)
    })
  }
}

// Only '*' is special, including across '/'. Match the anchored ends first
// and scan forward through the middle without regular-expression backtracking.
function matches(pattern: string, ref: string) {
  if (!pattern.includes("*")) return pattern === ref
  const parts = pattern.split("*")
  const last = parts.pop()!
  if (!ref.startsWith(parts[0]) || !ref.endsWith(last)) return false
  let offset = parts[0].length
  for (let i = 1; i < parts.length; i++) {
    const index = ref.indexOf(parts[i], offset)
    if (index < 0) return false
    offset = index + parts[i].length
  }
  return offset <= ref.length - last.length
}

function accepts(spec: Spec, event: any): boolean {
  if (spec.kind === "completion") {
    const status = event.run?.status
    if (!["passed", "failed", "canceled"].includes(status)) throw new TypeError("Expected a completed run")
    return spec.event === "completed" || status === "passed"
  }
  if (spec.kind !== "github" && spec.kind !== "gitlab") return true
  if (event.event !== undefined && event.event !== spec.event) return false
  if (spec.repository !== undefined && event.repository !== spec.repository) return false
  const filters = spec.tags ?? spec.branches
  if (!filters) return true
  const ref = spec.tags ? event.tag : event.branch
  return typeof ref === "string" && filters.some(pattern => matches(pattern, ref))
}

function jsonValue(key: string, value: unknown) {
  if (typeof value === "number" && !Number.isFinite(value) || typeof value === "function" ||
      typeof value === "symbol" || value === undefined || value instanceof Promise) {
    throw new TypeError(`Expected a synchronous JSON value at "${key}"`)
  }
  return value
}

// Match pipeline calls: undefined object properties are omitted at every
// depth, but an array element can never be absent in JSON.
function typedValue(this: unknown, key: string, value: unknown) {
  if (value === undefined && !Array.isArray(this)) return
  return jsonValue(key, value)
}

function json(value: unknown, fields?: Schema) {
  return JSON.parse(JSON.stringify(value, fields ? typedValue : jsonValue))
}

function checkedInput(t: Trigger, value: unknown): unknown {
  const { fields } = t[details]
  if (value === undefined) throw new TypeError("Expected a pipeline input")
  return fields ? validate(fields, value) : json(value)
}

export type TriggerResult<I> = { status: "matched", input: I } | { status: "filtered" } | { status: "invalid", error: string }

/** Evaluate only the trigger. Neither the pipeline body nor its group selector runs. */
export function simulateTrigger<P extends Pipeline>(t: Trigger<P>, event: unknown = {}): TriggerResult<CheckedInput<P>> {
  try {
    const result = mapEvent(t, json(event))
    if (result.status === "filtered") return result
    return { status: "matched", input: checkedInput(t, result.input) as CheckedInput<P> }
  } catch (error) {
    return { status: "invalid", error: String(error) }
  }
}

// In production the catalog applies the schema of the revision pinned at
// receipt. The pipeline imported by nebula.ts may have different defaults.
function mapEvent(t: Trigger, event: unknown) {
  const { when, input, stream } = t[details]
  if (stream) {
    const { type, data } = envelope(event as SourceEvent)
    if (type !== t.spec.event) return { status: "filtered" } as const
    event = data
  }
  if (!accepts(t.spec, event)) return { status: "filtered" } as const
  if (when) {
    const accepted = when(event)
    if (typeof accepted !== "boolean") throw new TypeError("Expected a synchronous boolean from when")
    if (!accepted) return { status: "filtered" } as const
  }
  const value = typeof input === "function" ? input(event) : input !== undefined ? input
    : stream ? event : (event as WebhookEvent).body
  return { status: "matched", input: value } as const
}

type Project = {
  name: string
  pipelines: Record<string, Pipeline>
  sources?: Record<string, Stream>
  signals?: Record<string, SignalRoute>
  triggers?: Record<string, Trigger>
}

function identifier(key: string) {
  if (!validIdentifier(key)) throw new TypeError(`Invalid ID "${key}"`)
  return key
}

const projects = new WeakMap<Project, {
  name: string
  pipelines: Map<Pipeline, string>
  sources: Map<string, Stream>
  names: Map<Stream, string>
  signals: Map<Stream, Map<string, Destination>>
  triggers: Map<string, Trigger>
}>()

/** Pipelines in nebula.ts must be default exports imported directly from
 * their entry files. Use the same callable in triggers and in pipelines. */
export function project<T extends Project>(definition: T): T {
  checkKeys(definition, ["name", "pipelines", "sources", "signals", "triggers"])
  const { name, pipelines, sources = {}, signals = {}, triggers = {} } = definition
  checkKeys(pipelines)
  checkKeys(sources)
  checkKeys(signals)
  checkKeys(triggers)
  const entries = new Map<Pipeline, string>()
  for (const [key, target] of Object.entries(pipelines)) {
    inputs(target)
    if (entries.has(target)) throw new TypeError(`Duplicate pipeline "${key}"`)
    entries.set(target, identifier(key))
  }
  if (!entries.size) throw new TypeError("Expected at least one pipeline")
  const streams = new Map(Object.entries(sources))
  const names = new Map<Stream, string>()
  for (const [key, stream] of streams) {
    if (!stream?.[adapter]) throw new TypeError(`Invalid source "${key}"`)
    if (names.has(stream)) throw new TypeError(`Duplicate source "${key}"`)
    names.set(stream, identifier(key))
  }
  const routes = new Map<Stream, Map<string, Destination>>()
  for (const [key, route] of Object.entries(signals)) {
    if (!route?.[routing]) throw new TypeError(`Invalid signal route "${key}"`)
    const { target, stream, event, signal } = route[routing]
    const pipeline = entries.get(target)
    if (!pipeline) throw new TypeError(`Signal route "${key}" references an undeclared pipeline`)
    if (!names.has(stream)) throw new TypeError(`Signal route "${key}" references an undeclared source`)
    const byEvent = routes.get(stream) ?? new Map<string, Destination>()
    if (byEvent.has(event)) throw new TypeError(`Duplicate signal route for "${names.get(stream)}" event "${event}"`)
    byEvent.set(event, { name: identifier(key), pipeline, signal })
    routes.set(stream, byEvent)
  }
  const rules = new Map<string, Trigger>()
  for (const [key, t] of Object.entries(triggers)) {
    if (!t?.[details]) throw new TypeError(`Invalid trigger "${key}"`)
    const { target, source, stream } = t[details]
    if (!entries.has(target) || (t.spec.kind === "completion" && (!source || !entries.has(source)))) {
      throw new TypeError(`Trigger "${key}" references an undeclared pipeline`)
    }
    if (stream && !names.has(stream)) throw new TypeError(`Trigger "${key}" references an undeclared source`)
    rules.set(identifier(key), t)
  }
  projects.set(definition, { name: identifier(name), pipelines: entries, sources: streams, names, signals: routes, triggers: rules })
  return definition
}

export type SourceResult<E extends object = Record<string, unknown>, T extends object = {}> =
  | ({ status: "accepted", event: SourceEvent<E> } & T)
  | { status: "ignored" }
  | { status: "invalid", error: string }

/** Test normalization with an authenticated JSON fixture. An external
 * producer's optional wire ID is transport metadata, not decoder input. */
export function simulateSource<S extends Stream>(stream: S, fixture: unknown): SourceResult<SourceEvents<S>> {
  try {
    const raw = json(fixture)
    if (stream[adapter].spec.kind === "external" && raw && Object.prototype.hasOwnProperty.call(raw, "id")) {
      text(raw.id, "a producer event ID")
      delete raw.id
    }
    const event = stream[adapter].normalize(raw)
    return event === null ? { status: "ignored" } : { status: "accepted", event: json(event) }
  } catch (error) {
    return { status: "invalid", error: String(error) }
  }
}

type SourceProject = Project & { sources: Record<string, Stream> }
type RoutedSignal<D = unknown> = SignalEvent<D> & { pipeline: string, signal: string }
type Routes<T extends Project> = {
  triggers: { [K in keyof T["triggers"]]?: T["triggers"][K] extends Trigger<infer P> ? TriggerResult<CheckedInput<P>> : never }
  signals: { [K in keyof T["signals"]]?: T["signals"][K] extends SignalRoute<infer D> ? RoutedSignal<D> : never }
}

function signalEvent(value: SignalEvent) {
  checkKeys(value, ["runId", "key", "data"])
  checkSignalText(value.runId, "run ID")
  checkSignalText(value.key, "signal key")
  if (value.data === undefined) throw new TypeError("Expected signal data")
  let bytes = 0
  for (const char of JSON.stringify(value.data)) {
    const cp = char.codePointAt(0)!
    bytes += cp < 0x80 ? 1 : cp < 0x800 ? 2 : cp < 0x10000 ? 3 : 4
    if (bytes > 64 * 1024) throw new RangeError("Signal data exceeds 64 KiB")
  }
  return value
}

/** Normalize once and check the signal envelope, then evaluate subscriptions
 * on independent copies. Simulation does not look up the destination run. */
export function simulateEvent<T extends SourceProject, K extends Names<T["sources"]>>(
  definition: T, name: K, fixture: unknown,
): SourceResult<SourceEvents<T["sources"][K]>, Routes<T>>
export function simulateEvent(
  definition: Project, name: string, fixture: unknown,
): SourceResult<Record<string, unknown>, { triggers: object, signals: object }> {
  const config = projects.get(definition)
  const stream = config?.sources.get(name)
  if (!config || !stream) return { status: "invalid", error: `Unknown source "${name}"` }
  const result = simulateSource(stream, fixture)
  if (result.status !== "accepted") return result
  const signals: Record<string, RoutedSignal> = {}
  const route = config.signals.get(stream)?.get(result.event.type)
  if (route) {
    try {
      const { name, pipeline, signal } = route
      signals[name] = { pipeline, signal, ...signalEvent(result.event.data as SignalEvent) }
    } catch (error) {
      return { status: "invalid", error: String(error) }
    }
  }
  const triggers: Record<string, TriggerResult<unknown>> = {}
  for (const [key, rule] of config.triggers) {
    if (rule[details].stream === stream && rule.spec.event === result.event.type) {
      triggers[key] = simulateTrigger(rule, result.event)
    }
  }
  return { ...result, triggers, signals }
}

// Private compiler adapter. Only direct imports of nebula.ts are registered.
const files = new WeakMap<Pipeline, string>()
export function register(path: string, module: { default?: Pipeline }) {
  const entry = module.default
  if (typeof entry === "function") files.set(entry, files.has(entry) ? "" : path)
  return entry
}

export function openProject(definition: Project) {
  const config = projects.get(definition)
  if (!config) throw new TypeError("Expected export default project(...)")
  const { name, pipelines, sources, names, signals, triggers } = config
  return (kind: "definition" | "source" | "trigger", key: string, event: string) => {
    if (kind === "source") {
      const stream = sources.get(key)
      if (!stream) throw new TypeError(`Unknown source "${key}"`)
      return JSON.stringify(stream[adapter].normalize(JSON.parse(event)), jsonValue)
    }
    if (kind === "trigger") {
      const rule = triggers.get(key)
      if (!rule) throw new TypeError(`Unknown trigger "${key}"`)
      const result = mapEvent(rule, JSON.parse(event))
      if (result.status === "matched" && result.input === undefined) throw new TypeError("Expected a pipeline input")
      return JSON.stringify(result, rule[details].fields ? typedValue : jsonValue)
    }
    const entries = Array.from(pipelines, ([target, key]) => {
      const entry = files.get(target)
      if (!entry) throw new TypeError(`Pipeline "${key}" needs a unique default import from its entry file`)
      return { key, entry }
    })
    const specs = Array.from(triggers, ([name, t]) => {
      const { target, source, stream, when, input } = t[details]
      const mapper = typeof input === "function"
      if (!t.spec.revision && input !== undefined && !mapper) checkedInput(t, input)
      return {
        ...t.spec, name, pipeline: pipelines.get(target), source: source && pipelines.get(source),
        stream: stream && names.get(stream),
        dynamic: !!when || mapper, input: mapper ? undefined : input,
      }
    })
    const streams = Array.from(sources, ([name, stream]) => {
      const routes = signals.get(stream)
      return { name, ...stream[adapter].spec, signals: routes && Object.fromEntries(routes) }
    })
    return JSON.stringify({ name, pipelines: entries, sources: streams, triggers: specs })
  }
}
