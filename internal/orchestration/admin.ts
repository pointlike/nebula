import type { Priority } from "./scheduling.ts"

export type Queue = {
  weight: number
  description?: string
  maxConcurrentRuns?: number
  archived?: boolean
}
export type Pool = {
  description?: string
  maxAgents?: number
  archived?: boolean
}

declare const reference: unique symbol
export type QueueRef<N extends string = string, O extends Queue = Queue> = {
  readonly name: N
  readonly options: Readonly<O>
  readonly [reference]: "queue"
}
export type PoolRef<N extends string = string, O extends Pool = Pool> = {
  readonly name: N
  readonly options: Readonly<O>
  readonly [reference]: "pool"
}

export type Limits = { maxParallelism?: number, maxTimeout?: string }
type Defaults = { defaultQueue?: string | QueueRef, defaultPriority?: Priority }

export type ProjectPolicy = Defaults & {
  allowedQueues?: readonly (string | QueueRef)[]
  allowedPools?: readonly (string | PoolRef)[]
  limits?: Limits
}

export type AdminSettings = Defaults & Limits & {
  maxRuns?: number
  maxReady?: number
  preemptForCritical?: boolean
  defaultTimeout?: string
  auditRetentionDays?: number
  deliveryRetentionDays?: number
  maxPendingEvents?: number
  maxPendingBytes?: number
}

export type Retention = {
  runs?: string
  logs?: string
  previews?: string
  revisions?: string
  unusedArtifacts?: string
  keepLast?: number
}

const roles = [
  "admin", "viewer", "runner", "operator", "maintainer", "logs", "previews", "artifacts",
  "signal", "publish", "view", "use", "manage",
] as const
export type Grant = { subject: string, role: typeof roles[number], scope: string }

export type AdminConfig = {
  queues?: Record<string, Queue> | readonly QueueRef[]
  pools?: Record<string, Pool> | readonly PoolRef[]
  projects?: Record<string, ProjectPolicy>
  grants?: readonly Grant[]
  settings?: AdminSettings
  retention?: Retention
}

type Ref = QueueRef | PoolRef
type Names<T> = T extends Ref ? T["name"] : { readonly [K in keyof T]: Names<T[K]> }
type Resources<T> = T extends readonly (infer R extends Ref)[]
  ? { readonly [P in R as P["name"]]: P["options"] } : Names<T>

/** The plain data returned by defineAdmin preserves literal resource names and policies. */
export type AdminDefinition<T extends AdminConfig = AdminConfig> = {
  readonly [K in keyof T]: K extends "queues" | "pools" ? Resources<T[K]> : Names<T[K]>
}

// A generic constraint alone permits extra fields alongside a valid one.
type Exact<T, Shape> = T extends Ref ? T
  : T extends readonly unknown[] ? Shape extends readonly (infer Item)[] ? { [K in keyof T]: Exact<T[K], Item> } : never
  : T extends object ? Shape extends object ? { [K in keyof T]: K extends keyof Shape ? Exact<T[K], Shape[K]> : never } : never
  : T

const declarations = new WeakMap<object, "queue" | "pool">()
const definitions = new WeakMap<object, string>()
const stringify = JSON.stringify

/** Declare a named queue. Include it in queues to manage it, or use it just as a reference. */
export function queue<N extends string, const O extends Queue>(name: N, options: O & Exact<O, Queue>): QueueRef<N, O> {
  const ref = Object.freeze({ name: id(name, "queue"), options: readQueue(options, `queues.${name}`, new Budget()) })
  declarations.set(ref, "queue")
  return ref as QueueRef<N, O>
}

/** Declare a named agent pool. */
export function pool<N extends string>(name: N): PoolRef<N, {}>
export function pool<N extends string, const O extends Pool>(name: N, options: O & Exact<O, Pool>): PoolRef<N, O>
export function pool(name: string, options: Pool = {}): PoolRef {
  const ref = Object.freeze({ name: id(name, "pool"), options: readPool(options, `pools.${name}`, new Budget()) })
  declarations.set(ref, "pool")
  return ref as PoolRef
}

/** Default-export the resources to manage. Omitted resources are left alone. */
export function defineAdmin<const T extends AdminConfig>(config: T & Exact<T, AdminConfig>): AdminDefinition<T> {
  const result = readConfig(config, "admin", new Budget())
  const json = stringify(result)
  // UTF-8 needs at most three bytes per UTF-16 code unit. Only large
  // configurations with non-ASCII text need a separate byte count.
  const bytes = new Budget()
  bytes.use(json.length)
  if (json.length > maxSize / 3 && /[^\x00-\x7f]/.test(json)) {
    for (const char of json) {
      const code = char.codePointAt(0)!
      if (code > 0x7f) bytes.use(code < 0x800 ? 1 : 2)
    }
  }
  definitions.set(result, json)
  return result as AdminDefinition<T>
}

// Private to the embedded entry. Never stringify a user-supplied export.
export function readAdmin(entry: object) {
  const data = definitions.get(entry)
  if (!data) throw new TypeError("Expected export default defineAdmin(...)")
  return data
}

// Bound expansion of shared objects and repeated strings *before* encoding.
// The host also checks the final UTF-8 byte length.
const maxSize = 1 << 20
class Budget {
  left = maxSize
  use(size: number) {
    if ((this.left -= size) < 0) throw new RangeError("Admin configuration too large")
  }
}

type Read<T> = (raw: unknown, path: string, budget: Budget) => T

function id(value: unknown, path: string) {
  if (typeof value !== "string" || !/^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$/.test(value)) {
    throw new TypeError(`Invalid name at ${path}`)
  }
  return value
}

const text: Read<string> = (value, path, budget) => {
  if (typeof value !== "string") throw new TypeError(`Expected a string at ${path}`)
  budget.use(value.length)
  if (/[\ud800-\udfff]/u.test(value)) throw new TypeError(`Invalid Unicode at ${path}`)
  return value
}

const flag: Read<boolean> = (value, path) => {
  if (typeof value !== "boolean") throw new TypeError(`Expected a boolean at ${path}`)
  return value
}

const count: Read<number> = (value, path) => {
  if (typeof value !== "number" || !Number.isSafeInteger(value) || value < 0) {
    throw new TypeError(`Expected a nonnegative safe integer at ${path}`)
  }
  return value
}

const positive: Read<number> = (value, path, budget) => {
  const n = count(value, path, budget)
  if (!n) throw new RangeError(`Expected a positive integer at ${path}`)
  return n
}

function choice<T extends string>(...values: T[]): Read<T> {
  return (value, path) => {
    if (!values.includes(value as T)) throw new TypeError(`Invalid value at ${path}`)
    return value as T
  }
}

// Only read enumerable data properties. JSON.stringify would otherwise invoke
// accessors/toJSON, drop symbols and functions, and turn holes into nulls.
function data(value: object, key: string, path: string) {
  const property = Object.getOwnPropertyDescriptor(value, key)
  if (!property?.enumerable || !("value" in property)) throw new TypeError(`Expected plain data at ${path}`)
  return property.value as unknown
}

function record<T>(value: unknown, path: string, budget: Budget, field: (key: string) => Read<T>) {
  if (!value || typeof value !== "object" || ![Object.prototype, null].includes(Object.getPrototypeOf(value))) {
    throw new TypeError(`Expected a plain object at ${path}`)
  }
  const result: Record<string, T> = {}
  for (const key of Reflect.ownKeys(value)) {
    if (typeof key !== "string") throw new TypeError(`Unexpected symbol at ${path}`)
    budget.use(key.length + 4)
    const location = `${path}.${key}`
    result[key] = field(key)(data(value, key, location), location, budget)
  }
  return Object.freeze(result)
}

function object<T extends object>(
  fields: { [K in keyof T]-?: Read<NonNullable<T[K]>> }, required: (keyof T)[] = [],
): Read<T> {
  return (value, path, budget) => {
    const result = record(value, path, budget, key => {
      if (!Object.prototype.hasOwnProperty.call(fields, key)) throw new TypeError(`Unknown field ${path}.${key}`)
      return fields[key as keyof T]
    })
    for (const key of required) {
      if (!Object.prototype.hasOwnProperty.call(result, key)) throw new TypeError(`Missing ${path}.${String(key)}`)
    }
    return result as T
  }
}

function list<T>(read: Read<T>, identity: (item: T) => string): Read<readonly T[]> {
  return (value, path, budget) => {
    if (!Array.isArray(value) || Object.getPrototypeOf(value) !== Array.prototype) {
      throw new TypeError(`Expected an array at ${path}`)
    }
    budget.use(value.length)
    if (Reflect.ownKeys(value).length !== value.length + 1) throw new TypeError(`Expected a dense array at ${path}`)
    const result: T[] = [], seen = new Set<string>()
    for (let i = 0; i < value.length; i++) {
      const location = `${path}[${i}]`
      const item = read(data(value, String(i), location), location, budget)
      const key = identity(item)
      if (seen.has(key)) throw new TypeError(`Duplicate ${path} entry "${key}"`)
      seen.add(key)
      result.push(item)
    }
    return Object.freeze(result)
  }
}

function ref(value: unknown, path: string, kind: "queue" | "pool") {
  if (!value || typeof value !== "object" || declarations.get(value) !== kind) {
    throw new TypeError(`Expected a ${kind}() reference at ${path}`)
  }
  return value as Ref
}

function name(kind: "queue" | "pool"): Read<string> {
  return (value, path, budget) => {
    const key = typeof value === "string" ? id(value, path) : ref(value, path, kind).name
    budget.use(key.length)
    return key
  }
}

function resources<T>(read: Read<T>, kind?: "queue" | "pool"): Read<Record<string, T>> {
  return (value, path, budget) => {
    if (kind && Array.isArray(value)) {
      const refs = list((v, p) => ref(v, p, kind), r => r.name)(value, path, budget)
      value = Object.fromEntries(refs.map(r => [r.name, r.options]))
    }
    return record(value, path, budget, key => {
      id(key, path)
      return read
    })
  }
}

const readQueue = object<Queue>({
  description: text, archived: flag, maxConcurrentRuns: count,
  weight(value, path, budget) {
    const weight = count(value, path, budget)
    if (!weight) throw new RangeError(`Expected a positive weight at ${path}`)
    return weight
  },
}, ["weight"])

const readPool = object<Pool>({ description: text, maxAgents: count, archived: flag })
const defaults = { defaultQueue: name("queue"), defaultPriority: choice("critical", "high", "normal", "low", "idle") }
const limits = { maxParallelism: count, maxTimeout: text }
const readConfig = object<AdminConfig>({
  queues: resources(readQueue, "queue"),
  pools: resources(readPool, "pool"),
  projects: resources(object<ProjectPolicy>({
    ...defaults, limits: object<Limits>(limits),
    allowedQueues: list(name("queue"), key => key),
    allowedPools: list(name("pool"), key => key),
  })),
  settings: object<AdminSettings>({
    ...defaults, ...limits, maxRuns: positive, maxReady: positive, preemptForCritical: flag, defaultTimeout: text,
    auditRetentionDays: positive, deliveryRetentionDays: positive, maxPendingEvents: positive, maxPendingBytes: positive,
  }),
  retention: object<Retention>({
    runs: text, logs: text, previews: text, revisions: text, unusedArtifacts: text, keepLast: count,
  }),
  grants: list(object<Grant>({ subject: text, scope: text, role: choice(...roles) }, ["subject", "role", "scope"]),
    g => `${g.subject} ${g.role} ${g.scope}`),
})
