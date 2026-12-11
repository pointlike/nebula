import { validate, type Schema } from "./inputs.ts"
import type { Task } from "./sdk.ts"

// A catalog launch supplies one JSON value. Derive its shape from the lazy
// callable, preserving optional arguments and excluding task dependencies.
type Pipeline = (input: never) => Task<unknown>
type Raw<P extends Pipeline> = Exclude<Parameters<P>[0], Task<unknown> | undefined>
type Input<P extends Pipeline> = Parameters<P> extends [] ? null
  : unknown extends Raw<P> ? string | boolean | number | null | readonly unknown[] | Record<string, unknown> : Raw<P>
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
  kind: "cron" | "interval" | "webhook" | "github" | "gitlab" | "completion"
  event?: GitKind | "success" | "completed"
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
  target: P, spec: S, options: { input?: unknown } & EventOptions<any>, source?: Pipeline,
): Trigger<P, S> {
  const { revision, keepPayload, when, input: supplied } = options
  if (revision !== undefined && !/^[0-9a-f]{64}$/.test(text(revision, "a revision digest"))) {
    throw new TypeError("Invalid revision digest")
  }
  if (keepPayload !== undefined && typeof keepPayload !== "boolean") throw new TypeError("Invalid keepPayload")
  if (when !== undefined && typeof when !== "function") throw new TypeError("Expected a when predicate")
  const fields = inputs(target)
  if (source !== undefined) inputs(source)
  // Only an unmapped generic webhook takes the incoming body verbatim.
  const input = supplied === undefined && spec.kind !== "webhook" ? fields ? {} : null
    : supplied && typeof supplied === "object" ? json(supplied) : supplied
  return Object.freeze({
    spec: Object.freeze({ ...spec, revision, keepPayload }),
    [details]: Object.freeze({ target, source, fields, when, input }),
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

export function schedule<P extends Pipeline>(
  cron: string, target: P, ...[options]: Options<Schedule<P> & { timezone?: string }>
) {
  const policy = timing(options ?? {}, true)
  const timezone = options?.timezone === undefined ? "UTC" : text(options.timezone, "a timezone")
  return trigger(target, { kind: "cron", cron: text(cron, "a cron expression"), timezone, ...policy }, options ?? {})
}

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
  return trigger(target, { kind: "completion", event: "success" }, options ?? {}, source)
}

export function onCompletion<P extends Pipeline>(source: Pipeline, target: P, ...[options]: Options<CompletionOptions<P>>) {
  checkKeys(options ?? {}, eventKeys)
  return trigger(target, { kind: "completion", event: "completed" }, options ?? {}, source)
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
    throw new TypeError(`Expected a synchronous JSON trigger input at "${key}"`)
  }
  return value
}

function json(value: unknown) {
  return JSON.parse(JSON.stringify(value, jsonValue))
}

function checkedInput(t: Trigger, value: unknown): unknown {
  const { fields } = t[details]
  if (value === undefined) throw new TypeError("Expected a pipeline input")
  return fields ? validate(fields, value) : json(value)
}

export type TriggerResult<I> = { status: "matched", input: I } | { status: "filtered" } | { status: "invalid", error: string }

/** Evaluate only the trigger. Neither the pipeline body nor its group selector runs. */
export function simulateTrigger<P extends Pipeline>(t: Trigger<P>, event: unknown = {}): TriggerResult<Input<P>> {
  try {
    const result = mapEvent(t, json(event))
    if (result.status === "filtered") return result
    return { status: "matched", input: checkedInput(t, result.input) as Input<P> }
  } catch (error) {
    return { status: "invalid", error: String(error) }
  }
}

// In production the catalog applies the schema of the revision pinned at
// receipt. The pipeline imported by nebula.ts may have different defaults.
function mapEvent(t: Trigger, event: unknown) {
  const { when, input } = t[details]
  if (!accepts(t.spec, event)) return { status: "filtered" } as const
  if (when) {
    const accepted = when(event)
    if (typeof accepted !== "boolean") throw new TypeError("Expected a synchronous boolean from when")
    if (!accepted) return { status: "filtered" } as const
  }
  const value = typeof input === "function" ? input(event) : input === undefined ? (event as WebhookEvent).body : input
  return { status: "matched", input: value } as const
}

type Project = { name: string, pipelines: Record<string, Pipeline>, triggers?: Record<string, Trigger> }

function identifier(key: string) {
  if (typeof key !== "string" || !/^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$/.test(key)) throw new TypeError(`Invalid ID "${key}"`)
  return key
}

const projects = new WeakMap<Project, { name: string, pipelines: Map<Pipeline, string>, triggers: Map<string, Trigger> }>()

/** Pipelines in nebula.ts must be default exports imported directly from
 * their entry files. Use the same callable in triggers and in pipelines. */
export function project<T extends Project>(definition: T): T {
  checkKeys(definition, ["name", "pipelines", "triggers"])
  const { name, pipelines, triggers = {} } = definition
  checkKeys(pipelines)
  checkKeys(triggers)
  const entries = new Map<Pipeline, string>()
  for (const [key, target] of Object.entries(pipelines)) {
    inputs(target)
    if (entries.has(target)) throw new TypeError(`Duplicate pipeline "${key}"`)
    entries.set(target, identifier(key))
  }
  if (!entries.size) throw new TypeError("Expected at least one pipeline")
  const rules = new Map<string, Trigger>()
  for (const [key, t] of Object.entries(triggers)) {
    if (!t?.[details]) throw new TypeError(`Invalid trigger "${key}"`)
    const { target, source } = t[details]
    if (!entries.has(target) || (t.spec.kind === "completion" && (!source || !entries.has(source)))) {
      throw new TypeError(`Trigger "${key}" references an undeclared pipeline`)
    }
    rules.set(identifier(key), t)
  }
  projects.set(definition, { name: identifier(name), pipelines: entries, triggers: rules })
  return definition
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
  const { name, pipelines, triggers } = config
  return (key: string, event: string) => {
    if (key) {
      const rule = triggers.get(key)
      if (!rule) throw new TypeError(`Unknown trigger "${key}"`)
      const result = mapEvent(rule, JSON.parse(event))
      return JSON.stringify(result, function (key, value) {
        // Optional typed fields can be omitted by returning undefined.
        if (value === undefined && result.status === "matched" && this === result.input && rule[details].fields) return
        return jsonValue(key, value)
      })
    }
    const entries = Array.from(pipelines, ([target, key]) => {
      const entry = files.get(target)
      if (!entry) throw new TypeError(`Pipeline "${key}" needs a unique default import from its entry file`)
      return { key, entry }
    })
    const specs = Array.from(triggers, ([name, t]) => {
      const { target, source, when, input } = t[details]
      const mapper = typeof input === "function"
      if (!t.spec.revision && input !== undefined && !mapper) checkedInput(t, input)
      return {
        ...t.spec, name, pipeline: pipelines.get(target), source: source && pipelines.get(source),
        dynamic: !!when || mapper, input: mapper ? undefined : input,
      }
    })
    return JSON.stringify({ name, pipelines: entries, triggers: specs })
  }
}
