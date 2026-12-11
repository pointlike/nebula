import { AsyncLocalStorage } from "node:async_hooks"
import { hash } from "node:crypto"
import { createResolver, type Args, type Kind, type RecoveryPolicy, type Task } from "../internal/orchestration/sdk.ts"
import { milliseconds, type Duration, type Retry } from "../internal/orchestration/durable.ts"
import { checkSignalName, checkSignalText, type Signal } from "../internal/orchestration/events.ts"
import { checkEnvironment, local, type EnvironmentOverride, type EnvironmentSpec, type LocalEnvironment } from "../internal/orchestration/environment.ts"
import type { Reference } from "./index.ts"
import type { LogEntry, Measurement } from "./telemetry.ts"
import { handler, runtime, type Host } from "./runtime.ts"

export type { LogEntry, Measurement } from "./telemetry.ts"
export { local, type EnvironmentOverride, type LocalEnvironment }
export {
  simulateTrigger, simulateSource, simulateEvent, type TriggerResult, type SourceResult,
} from "../internal/orchestration/project.ts"
export { previewSchedule } from "./preview.ts"

type Target = Reference<unknown[], unknown> | string
type Info = { readonly id: number, readonly name: string }
type EnvironmentInfo = {
  /** Image requested by exec or its enclosing workspace, before any substitution. */
  readonly requestedEnvironment: EnvironmentSpec
  /** The requested image, its replacement, or local(). Absent for unconfigured operations. */
  readonly effectiveEnvironment: EnvironmentSpec | LocalEnvironment
}
export type AttemptInfo = Info & (EnvironmentInfo | {
  readonly requestedEnvironment?: never
  readonly effectiveEnvironment?: never
}) & {
  readonly attempt: number
  readonly elapsedMs: number
  /** Stable across physical attempts of the same invocation in this run. */
  readonly idempotencyKey: string
}
type Fixture<A extends unknown[], O> = O | Error | ((...args: [...A, info: AttemptInfo]) => O | PromiseLike<O>)

export type Override = {
  readonly handler: string
  readonly run: (args: unknown[], info: AttemptInfo) => unknown
}

export type SignalFixture = {
  signal: Signal<unknown>
  key: string
  /** Arrival relative to the start of the run. Defaults to zero. */
  after?: Duration
  /** Raw JSON passed to the waiting signal's decoder. */
  data: unknown
}

export type InterruptionFixture = {
  step: Target
  after: "execution"
  /** Interrupt the first matching physical attempt. Defaults to 1. */
  attempt?: number
}

export type SimulationOptions = {
  overrides?: readonly Override[]
  /** One replacement per environment name, e.g. [builder.replaceWith(local())]. */
  environments?: readonly EnvironmentOverride[]
  signals?: readonly SignalFixture[]
  interruptions?: readonly InterruptionFixture[]
  /** The named run exposed as run.id. Defaults to "simulation". */
  runId?: string
}

function environmentOverrides(overrides: readonly EnvironmentOverride[]) {
  if (!Array.isArray(overrides)) throw new TypeError("Expected an array of environment overrides")
  const targets = new Map<string, EnvironmentInfo>()
  for (const override of overrides) {
    const { requested, effective } = override ?? {}
    checkEnvironment(requested)
    if (effective !== local()) checkEnvironment(effective)
    if (targets.has(requested.name)) throw new Error(`Duplicate environment override for "${requested.name}"`)
    targets.set(requested.name, { requestedEnvironment: requested, effectiveEnvironment: effective })
  }
  return targets
}

type Delivery = { at: number, output: string }

// Index early arrivals without advancing the clock for unused fixtures.
// A null entry reserves the key for the rest of the run, even on timeout.
function signalInbox(fixtures: readonly SignalFixture[]) {
  if (!Array.isArray(fixtures)) throw new TypeError("Expected an array of signal fixtures")
  const inbox = new Map<string, Delivery | null>()
  let bytes = 0
  for (const { signal, key, after = 0, data } of fixtures) {
    if (typeof signal !== "function") throw new TypeError("Expected a signal fixture")
    checkSignalName(signal.signalName)
    checkSignalText(key, "signal key")
    const id = `${signal.signalName}:${key}`
    if (inbox.has(id)) throw new Error(`Duplicate signal fixture for "${id}"`)
    const at = milliseconds(after)
    const raw = JSON.stringify(data, (_, value) => {
      if (value === undefined || typeof value === "function" || typeof value === "symbol" ||
          typeof value === "number" && !Number.isFinite(value) || value instanceof Promise) {
        throw new TypeError("Expected JSON signal data")
      }
      return value
    })
    const size = Buffer.byteLength(raw)
    bytes += size
    if (size > (64 << 10) || bytes > (1 << 20) || inbox.size >= 256) {
      throw new RangeError("Signal size or run inbox limit exceeded")
    }
    inbox.set(id, { at, output: `{"status":"received","data":${raw}}` })
  }
  return inbox
}

function nameOf(target: Target) {
  const name = typeof target === "string" ? target : target?.[handler]
  if (typeof name !== "string" || !name.trim()) throw new TypeError("Expected a step, snapshot, exec or a handler name")
  return name
}

function interruptionPlan(fixtures: readonly InterruptionFixture[], handlers: Map<string, Override["run"]>) {
  if (!Array.isArray(fixtures)) throw new TypeError("Expected an array of interruption fixtures")
  const plan = new Map<string, Set<number>>()
  for (const fixture of fixtures) {
    if (fixture?.after !== "execution" || Object.keys(fixture).some(k => k !== "step" && k !== "after" && k !== "attempt")) {
      throw new TypeError('Expected an interruption fixture with after: "execution"')
    }
    const { step, attempt = 1 } = fixture
    const name = nameOf(step)
    if (!Number.isSafeInteger(attempt) || attempt < 1) throw new RangeError("Expected a positive integer interruption attempt")
    if (!handlers.has(name)) throw new Error(`No mock for interrupted handler "${name}"`)
    let attempts = plan.get(name)
    if (!attempts) plan.set(name, attempts = new Set())
    if (attempts.has(attempt)) throw new Error(`Duplicate interruption for "${name}" attempt ${attempt}`)
    attempts.add(attempt)
  }
  return plan
}

/** Replace a registered handler with a function, a JSON fixture or a failure. */
export function mock<A extends unknown[], O>(target: Reference<A, O>, fixture: NoInfer<Fixture<A, O>>): Override
export function mock<I, O>(target: string, fixture: Fixture<[I], O>): Override
export function mock<A extends unknown[], O>(target: string, fixture: (...args: A) => O): Override
export function mock(target: Target, fixture: unknown): Override {
  return {
    handler: nameOf(target),
    run(args, info) {
      if (fixture instanceof Error) throw fixture
      return typeof fixture === "function" ? fixture(...args, info) : fixture
    },
  }
}

export type Invocation = Info & {
  kind: Kind
  handler: string
  parent: number
  data: number[]
  control: number[]
  status: "pending" | "passed" | "failed" | "blocked" | "interrupted"
  scheduling?: {
    environment?: EnvironmentSpec
    resources: { cpuMillis: number, memory: number, disk: number }
    requires?: import("../internal/orchestration/scheduling.ts").Requirements
    concurrency?: { group: string, limit: number }
    preferredCPUMillis: number
    preemption?: string
  }
}

type Payload<A extends unknown[]> = A extends [] ? null : A extends [infer I] ? I : A
export type Call<I, O, A extends unknown[] = Args<I>> = AttemptInfo & { readonly args: A, readonly input: I } & (
  | { readonly status: "passed", readonly output: O, readonly error?: never }
  | { readonly status: "failed", readonly error: unknown, readonly output?: never }
  | { readonly status: "interrupted", readonly output?: never, readonly error?: never }
)

type History = Map<string, Call<unknown, unknown, unknown[]>[]>

// Keep only the history alive when the caller retains a simulation result.
function callsFor(history: History) {
  function calls<A extends unknown[], O>(target: Reference<A, O>): readonly Call<Payload<A>, O, A>[]
  function calls<I = unknown, O = unknown>(target: string): readonly Call<I, O, unknown[]>[]
  function calls(target: Target) {
    return history.get(nameOf(target)) ?? []
  }
  return calls
}

const context = new AsyncLocalStorage<{ host: Host, parent: number }>()
runtime.current = () => context.getStore()?.host

type Request = {
  row: Invocation
  environment?: EnvironmentInfo
  attempt: number
  idempotencyKey: string
  interruptions?: Set<number>
  recovery: RecoveryPolicy
  recovered?: boolean
  retry?: Retry
  payload: string
  arity: number
  resolve: (output: string) => void
  reject: (reason: string) => void
}

type Outcome<T> = { status: "passed", output: T } | { status: "failed", error: unknown }

// Record in dispatch order, but deliver each result when its handler finishes.
// Keep call history separate from mutable fixture and pipeline values.
async function invoke(request: Request, run: Override["run"], history: History, elapsedMs: number) {
  const { row, payload, arity, resolve, reject, retry } = request
  const { handler, name, id } = row
  let records = history.get(handler)
  if (!records) history.set(handler, records = [])
  const index = records.length++
  const args = (value: unknown) => arity === 0 ? [] : arity === 1 ? [value] : value as unknown[]
  const input = JSON.parse(payload)
  const info = { id, name, attempt: ++request.attempt, elapsedMs, idempotencyKey: request.idempotencyKey }
  if (request.environment) Object.assign(info, request.environment)
  const call = { ...info, input, args: args(input) }
  const execute = () => run(args(JSON.parse(payload)), info)
  // Reserve the interruption in dispatch order. Neither a return value nor
  // a thrown error survives the gap between execution and commit.
  if (request.interruptions?.delete(info.attempt)) {
    try { await execute() } catch { /* lost outcome */ }
    records[index] = { ...call, status: "interrupted" }
    if (request.recovery === "repeat" && !request.recovered) {
      request.recovered = true
      return 0
    }
    row.status = "interrupted"
    return "stop"
  }
  let eligible = true
  try {
    const value = await execute()
    eligible = false
    const result = JSON.stringify(value ?? null)
    if (result === undefined) throw new TypeError("Expected a JSON result")
    records[index] = { ...call, status: "passed", output: JSON.parse(result) }
    row.status = "passed"
    resolve(result)
  } catch (error) {
    records[index] = { ...call, status: "failed", error }
    const canceled = error instanceof Error && ["AbortError", "TimeoutError"].includes(error.name)
    const attempt = request.attempt - (request.recovered ? 1 : 0)
    if (eligible && !canceled && retry && attempt < retry.attempts) {
      const multiplier = retry.exponential ? 2 ** (attempt - 1) : 1
      return Math.min(retry.delayMs * multiplier, retry.maxDelayMs)
    }
    row.status = "failed"
    reject(error instanceof Error ? error.message : String(error))
  }
}

/** Resolve a lazy production task with mock handlers, signals and interruptions. */
export async function simulate<T>(root: Task<T>, options: SimulationOptions = {}) {
  const { runId = "simulation" } = options
  checkSignalText(runId, "run ID")
  let environments = options.environments === undefined ? undefined : environmentOverrides(options.environments)
  let workspaceEnvironments: Map<number, string> | undefined
  let inbox = options.signals === undefined ? undefined : signalInbox(options.signals)
  const handlers = new Map<string, Override["run"]>()
  for (const { handler, run } of options.overrides ?? []) {
    if (handlers.has(handler)) throw new Error(`Duplicate mock for "${handler}"`)
    handlers.set(handler, run)
  }
  const interruptions = options.interruptions === undefined ? undefined : interruptionPlan(options.interruptions, handlers)

  const trace: Invocation[] = []
  const measurements: Measurement[] = []
  const logs: LogEntry[] = []
  let series: Set<string> | undefined
  let bytes = 0
  const history: History = new Map()
  const queue: Request[] = []
  const policies = new Map<number, Retry>()
  let closed = false
  const host: Host = {
    runId,
    tasks: new WeakMap(),
    resolve: createResolver(),
    scope(next) {
      if (next !== undefined) context.enterWith({ host, parent: next })
      return context.getStore()!.parent
    },
    declare(kind, name, parent, data, control, handler) {
      if (closed) throw new Error("Simulation has finished")
      const id = trace.length + 1
      trace.push({ id, kind, name, parent, data, control, handler: kind === "signal" ? "" : handler || name, status: "pending" })
      return id
    },
    settle(id, status) {
      if (!closed) trace[id - 1].status = status
    },
    observe(raw) {
      if (closed) throw new Error("Simulation has finished")
      const size = Buffer.byteLength(raw)
      if (size > 8192 || bytes + size > (1 << 20) || measurements.length + logs.length >= 4096) {
        throw new RangeError("Telemetry limit exceeded")
      }
      const entry: Measurement | LogEntry = JSON.parse(raw)
      if (entry.kind === "log") {
        logs.push(entry)
      } else {
        // The SDK emits label keys in sorted order.
        const key = JSON.stringify([entry.kind, entry.name, entry.labels])
        series ??= new Set()
        if (series.size >= 256 && !series.has(key)) throw new RangeError("Metric series limit exceeded")
        series.add(key)
        measurements.push(entry)
      }
      bytes += size
    },
    retry(id, policy) {
      policies.set(id, policy)
    },
    schedule(id, raw) {
      trace[id - 1].scheduling = JSON.parse(raw)
    },
    request(id, payload, arity, recovery) {
      return new Promise((resolve, reject) => {
        const row = trace[id - 1]
        queue.push({
          row, payload, arity, resolve, reject, retry: policies.get(id), attempt: 0,
          recovery, interruptions: interruptions?.get(row.handler),
          idempotencyKey: row.kind === "step" ? hash("sha256", `nebula:step:v1\0${runId}\0${id}`) : "",
        })
        policies.delete(id)
      })
    },
  }

  let outcome: Outcome<T> | undefined
  let active = 0
  let scheduled = false
  const done = Promise.withResolvers<Outcome<T>>()

  // Coalesce completions and let promise continuations drain before dispatch.
  function scheduleTurn() {
    if (scheduled) return
    scheduled = true
    setImmediate(advance)
  }

  // Fire the next virtual deadline only after the current turn drains. A
  // retry reuses both the original JSON payload and the pending resolver.
  const timers: { at: number, request: Request, output?: string }[] = []
  const permits = new Map<string, { used: number, limit: number, waiting: Request[], head: number }>()
  let elapsedMs = 0
  let ordered = true

  function defer(request: Request, delay: number, output?: string) {
    timers.push({ at: elapsedMs + delay, request, output })
    ordered = false
  }

  function dispatch(request: Request) {
    const group = request.row.scheduling?.concurrency
    let permit = group && permits.get(group.group)
    if (group) {
      if (!permit) permits.set(group.group, permit = { used: 0, limit: group.limit, waiting: [], head: 0 })
      if (permit.used >= group.limit) {
        permit.waiting.push(request)
        return
      }
      permit.used++
    }
    active++
    void invoke(request, handlers.get(request.row.handler)!, history, elapsedMs).then(next => {
      active--
      if (next === "stop") {
        // Never reject the handler promise: orchestration cannot catch an
        // unknown result and dispatch follow-up effects.
        outcome = { status: "failed", error: new Error(`${request.row.name}: unknown result after interruption; refusing to repeat`) }
      }
      if (permit && group) {
        permit.used--
        if (permit.head < permit.waiting.length && outcome?.status !== "failed") dispatch(permit.waiting[permit.head++])
        if (!permit.used) permits.delete(group.group)
      }
      if (typeof next === "number" && outcome?.status !== "failed") {
        defer(request, next)
      }
      scheduleTurn()
    })
  }

  function advance() {
    scheduled = false
    // Validate the entire turn before invoking any mock. Configuration
    // errors must not reach orchestration as ordinary step failures.
    if (outcome?.status === "passed" && queue.length) {
      outcome = { status: "failed", error: new Error("pipeline returned with unjoined work") }
    }
    if (!outcome) {
      let limits: Map<string, number> | undefined
      for (const request of queue) {
        const { row } = request
        if (row.kind === "timer") {
          defer(request, Number(request.payload), "null")
          continue
        }
        if (row.kind === "signal") {
          const { key, timeoutMs } = JSON.parse(request.payload)
          const id = `${row.name}:${key}`
          inbox ??= new Map()
          const delivery = inbox.get(id)
          if (delivery === null) {
            outcome = { status: "failed", error: new Error(`Duplicate signal wait for "${id}"`) }
            break
          }
          inbox.set(id, null)
          if (delivery && delivery.at < elapsedMs + timeoutMs) {
            defer(request, Math.max(0, delivery.at - elapsedMs), delivery.output)
          } else {
            defer(request, timeoutMs, '{"status":"timeout"}')
          }
          continue
        }
        if (request.recovery === "repeat" && row.handler.startsWith("workspace.")) {
          outcome = { status: "failed", error: new Error("recovery is unavailable in a mutable workspace") }
          break
        }
        // As in the engine, bind a name on first demand for the whole run.
        // Substitutions are single-hop and never change the authored request.
        const spec = row.scheduling?.environment
        if (spec) {
          environments ??= new Map()
          let binding = environments.get(spec.name)
          if (!binding) {
            Object.freeze(spec)
            binding = { requestedEnvironment: spec, effectiveEnvironment: spec }
            environments.set(spec.name, binding)
          } else if (binding.requestedEnvironment.image !== spec.image || binding.requestedEnvironment.network !== spec.network) {
            outcome = { status: "failed", error: new Error(`Environment "${spec.name}" changed within the run`) }
            break
          }
          request.environment = binding
        }
        const group = row.scheduling?.concurrency
        if (group) {
          limits ??= new Map()
          const previous = permits.get(group.group)?.limit ?? limits.get(group.group)
          if (previous && previous !== group.limit) {
            outcome = { status: "failed", error: new Error(`Conflicting limits for concurrency group "${group.group}"`) }
            break
          }
          limits.set(group.group, group.limit)
        }
        if (!handlers.has(row.handler)) {
          outcome = { status: "failed", error: new Error(`No mock for "${row.handler}" (step "${row.name}")`) }
          break
        }
        // A caller may catch a workspace's rejection and request more
        // work before its last queued command reaches the host.
        if (row.handler === "workspace.exec" || row.handler === "workspace.snapshot") {
          const scope = trace[row.parent - 1]
          if (scope?.handler !== "workspace" || scope.status !== "pending") {
            outcome = { status: "failed", error: new Error(`workspace scope ${row.parent} returned with unjoined work`) }
            break
          }
          // A direct step("workspace.exec") must not bypass the scope's placement.
          workspaceEnvironments ??= new Map()
          const previous = workspaceEnvironments.get(row.parent)
          const name = spec?.name ?? ""
          if (previous === undefined) workspaceEnvironments.set(row.parent, name)
          else if (previous !== name) {
            outcome = { status: "failed", error: new Error("workspace cannot change environment") }
            break
          }
        }
      }
      if (!queue.length && !active && !timers.length) {
        outcome = { status: "failed", error: new Error("pipeline stalled: pending promise with no ready steps") }
      }
    }
    if (outcome?.status === "failed" || (outcome && !timers.length)) {
      if (!active) done.resolve(outcome)
      return
    }

    if (queue.length) {
      for (const request of queue) if (request.row.kind === "step") dispatch(request)
      queue.length = 0
    } else if (timers.length) {
      if (!ordered) {
        // As in the engine, a due signal precedes a timer at the same instant.
        timers.sort((a, b) => b.at - a.at ||
          Number(a.request.row.kind === "signal") - Number(b.request.row.kind === "signal") ||
          b.request.row.id - a.request.row.id)
        ordered = true
      }
      const { at, request, output } = timers.pop()!
      elapsedMs = at
      if (output !== undefined) {
        request.row.status = "passed"
        request.resolve(output)
      } else {
        dispatch(request)
      }
      scheduleTurn()
      return
    }
    if (timers.length) scheduleTurn()
  }

  void context.run({ host, parent: 0 }, async () => {
    try {
      const result = JSON.stringify((await root) ?? null)
      if (result === undefined) throw new TypeError("Pipeline did not return JSON")
      outcome ??= { status: "passed", output: JSON.parse(result) as T }
    } catch (error) {
      outcome ??= { status: "failed", error }
    }
  })
  // Mock handlers run outside any surrounding simulation's context.
  context.exit(scheduleTurn)
  const result = await done.promise
  closed = true
  if (result.status === "failed") {
    for (const row of trace) if (row.status === "pending") row.status = "blocked"
  }
  return { ...result, elapsedMs, trace, measurements, logs, calls: callsFor(history) }
}
