import { AsyncLocalStorage } from "node:async_hooks"
import { hash } from "node:crypto"
import { createResolver, type Args, type Control, type JsonResult, type Kind, type RecoveryPolicy, type StepFailure, type Task } from "../internal/orchestration/sdk.ts"
import { milliseconds, type Duration, type Retry } from "../internal/orchestration/durable.ts"
import { checkSignalName, checkSignalText, type Signal } from "../internal/orchestration/events.ts"
import { checkEnvironment, local, type EnvironmentOverride, type EnvironmentSpec, type LocalEnvironment } from "../internal/orchestration/environment.ts"
import { bindingOf, type BindingRequest, type Resource, type Secret } from "../internal/orchestration/bindings.ts"
import type { Pipeline, Reference } from "./index.ts"
import type { LogEntry, Measurement, Progress } from "./telemetry.ts"
import { runtime, type Host } from "./runtime.ts"
import { Clock } from "./testing-clock.ts"
import { MissingFixture, missingReply } from "./testing-fixtures.ts"
import {
  mockRegistry, nameOf, type AttemptInfo, type ChildInfo, type EnvironmentInfo,
  type FixtureStep, type Info, type Override, type StepOverride, type Target,
} from "./testing-mocks.ts"

export type { LogEntry, Measurement, Progress } from "./telemetry.ts"
export type { BindingRequest }
export { local, type EnvironmentOverride, type LocalEnvironment }
export {
  simulateTrigger, simulateSource, simulateEvent, type TriggerResult, type SourceResult,
} from "../internal/orchestration/project.ts"
export { previewSchedule } from "./preview.ts"
export {
  mock, mockChild, mockSequence, mockSet, type AttemptInfo, type ChildInfo, type ChildOverride, type Fixture, type Override, type StepOverride,
} from "./testing-mocks.ts"
export { artifact, mockBuild, mockWorkspace } from "./testing-build.ts"
export { fixtureMocks, type FixtureFile } from "./testing-fixtures.ts"
export { assertCalls, assertChildRuns, assertDependsOn } from "./testing-assertions.ts"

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
  /** Available logical bindings. Omit to allow any request; [] grants none. */
  bindings?: readonly (Secret | Resource)[]
  /** One replacement per environment name, e.g. [builder.replaceWith(local())]. */
  environments?: readonly EnvironmentOverride[]
  signals?: readonly SignalFixture[]
  interruptions?: readonly InterruptionFixture[]
  /** Cancel before sleeps, receipts and retries due at or after this virtual
   * time from run start. Active mocks drain first. Returns a failed result
   * with an AbortError that pipeline code cannot catch. */
  cancelAt?: Duration
  /** The named run exposed as run.id. Defaults to "simulation". */
  runId?: string
}

function bindingTable(refs: readonly (Secret | Resource)[]) {
  if (!Array.isArray(refs)) throw new TypeError("Expected an array of binding references")
  const table = new Map<string, string | undefined>()
  for (const ref of refs) {
    const binding = bindingOf(ref)
    if (!binding) throw new TypeError("Expected a binding created by secret() or resource()")
    if (table.has(binding.name)) throw new Error(`Duplicate binding for "${binding.name}"`)
    table.set(binding.name, binding.type)
  }
  return table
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

// Index early arrivals once without advancing the clock for unused fixtures.
function signalInbox(fixtures: readonly SignalFixture[]) {
  if (!Array.isArray(fixtures)) throw new TypeError("Expected an array of signal fixtures")
  const inbox = new Map<string, Delivery>()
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

function interruptionPlan(fixtures: readonly InterruptionFixture[], mocks: ReturnType<typeof mockRegistry>) {
  if (!Array.isArray(fixtures)) throw new TypeError("Expected an array of interruption fixtures")
  const plan = new Map<string, Set<number>>()
  for (const fixture of fixtures) {
    if (fixture?.after !== "execution" || Object.keys(fixture).some(k => k !== "step" && k !== "after" && k !== "attempt")) {
      throw new TypeError('Expected an interruption fixture with after: "execution"')
    }
    const { step, attempt = 1 } = fixture
    const name = nameOf(step)
    if (!Number.isSafeInteger(attempt) || attempt < 1) throw new RangeError("Expected a positive integer interruption attempt")
    if (!mocks.has(name)) throw new Error(`No mock for interrupted handler "${name}"`)
    let attempts = plan.get(name)
    if (!attempts) plan.set(name, attempts = new Set())
    if (attempts.has(attempt)) throw new Error(`Duplicate interruption for "${name}" attempt ${attempt}`)
    attempts.add(attempt)
  }
  return plan
}

export type Invocation = Info & {
  kind: Kind
  handler: string
  /** Last sample for assertions. Production progress is live only. */
  progress?: Progress
  childId?: string
  parent: number
  data: number[]
  control: number[]
  status: "pending" | "passed" | "failed" | "blocked" | "interrupted"
  scheduling?: {
    timeoutMs?: number
    queueTimeoutMs?: number
    environment?: EnvironmentSpec
    bindings?: readonly BindingRequest[]
    resources: { cpuMillis: number, memory: number, disk: number }
    requires?: import("../internal/orchestration/scheduling.ts").Requirements
    concurrency?: { group: string, limit: number }
    preferredCPUMillis: number
    preemption?: string
  }
}

type Payload<A extends unknown[]> = number extends A["length"] ? unknown :
  A extends [] ? null : A extends [infer I] ? I : A extends [unknown?] ? A[0] | null : A
type Completed<O> =
  | { readonly status: "passed", readonly output: O, readonly error?: never }
  | { readonly status: "failed", readonly error: unknown, readonly output?: never }
export type Call<I, O, A extends unknown[] = Args<I>> = AttemptInfo & { readonly args: A, readonly input: I } & (
  | Completed<O>
  | { readonly status: "interrupted", readonly output?: never, readonly error?: never }
)
export type ChildRun<A extends unknown[], O> = ChildInfo & Completed<O> & {
  readonly args: A
  readonly input: Payload<A>
  /** The child's own trace, telemetry and calls. Absent for mockChild fixtures. */
  readonly result?: SimulationResult<O>
}

type History = Map<string, Call<unknown, unknown, unknown[]>[]>
type ChildHistory = Map<Function, ChildRun<unknown[], unknown>[]>

// Keep only the history alive when the caller retains a simulation result.
function callsFor(history: History, children?: ChildHistory) {
  function calls<A extends unknown[], O>(target: Pipeline<A, O>): readonly ChildRun<A, JsonResult<O>>[]
  function calls<A extends unknown[], Wire>(target: Reference<A, Wire>): readonly Call<Payload<A>, Wire, A>[]
  function calls<I = unknown, O = unknown>(target: string): readonly Call<I, O, unknown[]>[]
  function calls(target: Target | Function): readonly (Call<unknown, unknown, unknown[]> | ChildRun<unknown[], unknown>)[] {
    if (typeof target === "function" && "__nebulaMetadata" in target) return children?.get(target) ?? []
    return history.get(nameOf(target)) ?? []
  }
  return calls
}

const context = new AsyncLocalStorage<{ host: Host, control: Control }>()
runtime.current = () => context.getStore()?.host

type Request = {
  row: Invocation
  mock?: StepOverride | FixtureStep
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
  reject: (reason: StepFailure) => void
}

type ChildRequest = {
  row: Invocation
  pipeline: Function
  payload: string
  resolve: (value: unknown) => void
  reject: (error: unknown) => void
}

type Outcome<T> = { status: "passed", output: T } | { status: "failed", error: unknown }

/** A completed simulation, including physical attempts and the logical graph. */
export type SimulationResult<T = unknown> = Outcome<T> & {
  runId: string
  elapsedMs: number
  trace: Invocation[]
  measurements: Measurement[]
  logs: LogEntry[]
  /** Physical step attempts or direct child runs in dispatch order. Extension outputs
   * are raw handler responses, even when decoding fails. Blocked tasks have no calls. */
  calls: ReturnType<typeof callsFor>
}

function cancellation(at: number): Outcome<never> {
  return { status: "failed", error: new DOMException(`Simulation canceled at ${at}ms`, "AbortError") }
}

function encodeResult(value: unknown) {
  const raw = JSON.stringify(value ?? null)
  if (raw === undefined) throw new TypeError("Expected a JSON result")
  return raw
}

// Sobek reports a rejected root promise as a pipeline failure. A mocked
// child instead supplies the failure message directly, like a mocked step.
function childFailure(name: string, error: unknown, mocked: boolean) {
  try {
    const message = mocked ? (error instanceof Error ? error.message : String(error)) : `pipeline failed: ${String(error)}`
    return new Error(`${name}: ${message}`)
  } catch {
    return new Error(`${name}: pipeline failed with an unprintable rejection`)
  }
}

// Use the same classification for retries and the final rejection. The
// original mock error (including its stack and custom fields) stays in calls.
type MockFailure = Pick<StepFailure, "kind" | "exitCode">
function mockFailure(error: unknown): MockFailure {
  try {
    const failure = error as { name?: string, kind?: string, exitCode?: number } | null
    if (failure?.name === "AbortError") return { kind: "canceled" }
    if (failure?.name === "TimeoutError") return { kind: "timeout" }
    const exitCode = failure?.exitCode
    const kind = failure?.kind ?? (exitCode === undefined ? "handler" : "process")
    switch (kind) {
      case "process": return { kind, exitCode: Number.isSafeInteger(exitCode) ? exitCode : undefined }
      case "handler": case "timeout": case "queue-timeout": case "canceled":
      case "indeterminate": case "invalid-input": case "invalid-result":
        return { kind }
      default: return { kind: "unknown" }
    }
  } catch {
    return { kind: "unknown" }
  }
}

function retryMatches({ kinds, exitCodes }: Retry, { kind, exitCode }: MockFailure) {
  if (kind === "handler") return kinds ? kinds.includes("handler") : !exitCodes
  return kind === "process" && (!kinds || kinds.includes("process")) &&
    (!exitCodes || exitCode !== undefined && exitCodes.includes(exitCode))
}

function retryDelay(retry: Retry, attempt: number, runId: string, id: number) {
  const multiplier = retry.exponential ? 2 ** (attempt - 1) : 1
  const delay = Math.min(retry.delayMs * multiplier, retry.maxDelayMs)
  if (!retry.jitter || delay <= 1) return delay
  // Match engine.Retry.JitterSeed and Backoff, including UTF-8 run IDs.
  const seed = hash("sha256", `nebula:retry:v1\0${runId}\0${id}`, "buffer").readUInt32BE()
  const sample = hash("sha256", `${seed}:${attempt}`, "buffer").readUIntBE(0, 6)
  return delay - sample % (Math.floor(delay / 2) + 1)
}

// Record in dispatch order, but deliver each result when its handler finishes.
// Keep call history separate from mutable fixture and pipeline values.
async function invoke(request: Request, run: StepOverride["run"], history: History, elapsedMs: number, runId: string) {
  const { row, payload, arity, resolve, reject, retry } = request
  const { handler, name, id } = row
  let records = history.get(handler)
  if (!records) history.set(handler, records = [])
  const index = records.length++
  const args = (value: unknown) => arity === 0 ? [] : arity === 1 ? [value] : value as unknown[]
  const input = JSON.parse(payload)
  const info = { id, name, attempt: ++request.attempt, elapsedMs, idempotencyKey: request.idempotencyKey }
  if (request.environment) Object.assign(info, request.environment)
  if (row.scheduling?.bindings) Object.assign(info, { bindings: row.scheduling.bindings })
  const call = { ...info, input, args: args(input) }
  const execute = () => run(args(JSON.parse(payload)), info, index)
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
    const result = encodeResult(value)
    records[index] = { ...call, status: "passed", output: JSON.parse(result) }
    row.status = "passed"
    resolve(result)
  } catch (error) {
    records[index] = { ...call, status: "failed", error }
    if (error instanceof MissingFixture) {
      row.status = "failed"
      return error
    }
    const failure: MockFailure = eligible ? mockFailure(error) : { kind: "invalid-result" }
    const attempt = request.attempt - (request.recovered ? 1 : 0)
    if (retry && attempt < retry.attempts && retryMatches(retry, failure)) {
      return retryDelay(retry, attempt, runId, id)
    }
    row.status = "failed"
    let message: string
    try {
      message = String(error instanceof Error ? error.message : error) || "step failed"
    } catch {
      message = "step failed with an unprintable rejection"
    }
    reject({ ...failure, message, attempt: failure.kind === "queue-timeout" ? 0 : request.attempt })
  }
}

type Permit = { used: number, limit: number, waiting: (() => void)[], head: number }
type Slots = Permit & { parent?: Slots }

function wake(permit: Permit) {
  while (permit.head < permit.waiting.length && permit.used < permit.limit) permit.waiting[permit.head++]()
  // A continuously busy group can span many child runs. Release consumed
  // closures without shifting the queue on every grant.
  if (permit.head >= 64 && permit.head * 2 >= permit.waiting.length) {
    permit.waiting = permit.waiting.slice(permit.head)
    permit.head = 0
  }
}

type Simulation = {
  clock: Clock
  permits: Map<string, Permit>
  mocks: ReturnType<typeof mockRegistry>
  bindings?: ReturnType<typeof bindingTable>
  environments?: ReturnType<typeof environmentOverrides>
  signals?: ReturnType<typeof signalInbox>
  interruptions?: ReturnType<typeof interruptionPlan>
}

/** Resolve a lazy production task with isolated mocks, signals and virtual time.
 * Each child gets a fresh run with the same fixtures, unless replaced by mockChild. */
export async function simulate<T>(root: Task<T>, options: SimulationOptions = {}): Promise<SimulationResult<T>> {
  const { runId = "simulation" } = options
  checkSignalText(runId, "run ID")
  const cancelAt = options.cancelAt === undefined ? Infinity : milliseconds(options.cancelAt)
  const mocks = mockRegistry(options.overrides)
  return simulateRun(() => root, runId, {
    clock: new Clock(cancelAt), permits: new Map(), mocks,
    bindings: options.bindings === undefined ? undefined : bindingTable(options.bindings),
    environments: options.environments === undefined ? undefined : environmentOverrides(options.environments),
    signals: options.signals === undefined ? undefined : signalInbox(options.signals),
    interruptions: options.interruptions === undefined ? undefined : interruptionPlan(options.interruptions, mocks),
  })
}

async function simulateRun<T>(
  root: () => Task<T>, runId: string, simulation: Simulation, depth = 0, parent?: AbortSignal, slots?: Slots,
): Promise<SimulationResult<T>> {
  const { clock, mocks, permits, bindings } = simulation
  let positions: Map<FixtureStep, number> | undefined
  const start = clock.now
  let environments: Map<string, EnvironmentInfo> | undefined
  let workspaceEnvironments: Map<number, string> | undefined
  let waits: Set<string> | undefined
  const interruptions = simulation.interruptions && new Map(
    Array.from(simulation.interruptions, ([name, attempts]) => [name, new Set(attempts)] as const),
  )
  const trace: Invocation[] = []
  const measurements: Measurement[] = []
  const logs: LogEntry[] = []
  let series: Set<string> | undefined
  let bytes = 0
  const history: History = new Map()
  let children: ChildHistory | undefined
  let descendants: AbortController | undefined
  const queue: (Request | ChildRequest)[] = []
  const policies = new Map<number, Retry>()
  let queueTimeoutMs: number | undefined
  let closed = false
  const host: Host = {
    runId,
    policy(options) {
      queueTimeoutMs = options.queueTimeoutMs
      // Like the standalone scheduler, children can narrow the inherited
      // budget but never acquire more slots than the entire tree owns.
      if (options.jobs && (!slots || options.jobs < slots.limit)) {
        slots = { used: 0, limit: options.jobs, waiting: [], head: 0, parent: slots }
      }
    },
    tasks: new WeakMap(),
    resolve: createResolver(),
    scope(next) {
      if (next) context.enterWith({ host, control: next })
      return context.getStore()!.control
    },
    declare(kind, name, parent, data, control, handler) {
      if (closed) throw new Error("Simulation has finished")
      const id = trace.length + 1
      trace.push({ id, kind, name, parent, data, control, handler: kind === "signal" || kind === "child" ? "" : handler || name, status: "pending" })
      return id
    },
    settle(id, status) {
      if (!closed) trace[id - 1].status = status
    },
    progress(completed, total, unit) {
      if (closed) throw new Error("Simulation has finished")
      const row = trace[host.scope().parent - 1]
      if (row?.kind !== "pipeline") throw new Error("Report progress inside a pipeline")
      if (row.status === "pending") row.progress = unit === undefined ? { completed, total } : { completed, total, unit }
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
        if (row.kind === "step" && queueTimeoutMs) {
          row.scheduling ??= { resources: { cpuMillis: 1000, memory: 0, disk: 0 }, preferredCPUMillis: 0 }
          row.scheduling.queueTimeoutMs ??= queueTimeoutMs
        }
        queue.push({
          row, payload, arity, resolve, reject, retry: policies.get(id), attempt: 0,
          recovery, interruptions: interruptions?.get(row.handler),
          idempotencyKey: row.kind === "step" ? hash("sha256", `nebula:step:v1\0${runId}\0${id}`) : "",
        })
        policies.delete(id)
      })
    },
    child(id, pipeline, args) {
      return new Promise((resolve, reject) => {
        const row = trace[id - 1]
        try {
          queue.push({ row, pipeline, payload: JSON.stringify(args), resolve, reject })
        } catch (error) {
          row.status = "failed"
          reject(error)
        }
      })
    },
  }

  let outcome: Outcome<T> | undefined
  let active = 0
  let timers = 0
  let canceledAt: number | undefined
  const done = Promise.withResolvers<Outcome<T>>()

  function defer(request: Request, delay: number, output?: string) {
    timers++
    clock.defer(delay, request.row, () => {
      if (!clock.canceled && outcome?.status !== "failed") {
        timers--
        if (output !== undefined) {
          request.row.status = "passed"
          request.resolve(output)
        } else {
          // A retry reuses the original JSON payload and pending resolver.
          dispatch(request)
        }
      }
      clock.schedule(advance)
    })
  }

  function dispatch(request: Request) {
    const group = request.row.scheduling?.concurrency
    let permit = group && permits.get(group.group)
    // Never hold a concurrency permit while waiting for a job slot, or
    // vice versa. A waiter rechecks all constraints before taking any.
    let blocked = permit && permit.used >= permit.limit ? permit : undefined
    for (let p = slots; p && !blocked; p = p.parent) if (p.used >= p.limit) blocked = p
    if (blocked) {
      active++
      blocked.waiting.push(() => {
        active--
        if (outcome?.status !== "failed" && !clock.canceled) dispatch(request)
        else clock.schedule(advance)
      })
      return
    }
    // A permit can delay a command past another request or retry. Consume
    // recorded replies at actual dispatch, independently of handler history.
    const mock = request.mock!
    let run: StepOverride["run"]
    if ("replies" in mock) {
      const index = positions?.get(mock) ?? 0
      const reply = mock.replies[index]
      if (!reply) {
        outcome = { status: "failed", error: missingReply(mock, index, request.row.name) }
        clock.schedule(advance)
        return "stop"
      }
      if (!mock.repeat) (positions ??= new Map()).set(mock, index + 1)
      run = reply
    } else {
      run = mock.run
    }
    if (group && !permit) permits.set(group.group, permit = { used: 0, limit: group.limit, waiting: [], head: 0 })
    if (permit) permit.used++
    for (let p = slots; p; p = p.parent) p.used++
    active++
    clock.mocks++
    void invoke(request, run, history, clock.now - start, runId).then(next => {
      active--
      clock.mocks--
      if (next instanceof MissingFixture) {
        outcome = { status: "failed", error: next }
      } else if (next === "stop") {
        // Never reject the handler promise: orchestration cannot catch an
        // unknown result and dispatch follow-up effects.
        outcome = { status: "failed", error: new Error(`${request.row.name}: unknown result after interruption; refusing to repeat`) }
      }
      for (let p = slots; p; p = p.parent) p.used--
      if (permit && group) {
        permit.used--
        wake(permit)
        if (!permit.used) permits.delete(group.group)
      }
      for (let p = slots; p; p = p.parent) wake(p)
      if (typeof next === "number" && outcome?.status !== "failed") {
        defer(request, next)
      }
      clock.schedule(advance)
    })
  }

  async function dispatchChild({ row, pipeline, payload, resolve, reject }: ChildRequest) {
    children ??= new Map()
    let records = children.get(pipeline)
    if (!records) children.set(pipeline, records = [])
    const index = records.length++
    const { id, name } = row
    const childId = row.childId = `child-${hash("sha256", `nebula:child:v1\0${runId}\0${id}`)}`
    const info = { id, name, runId: childId, parentRunId: runId, elapsedMs: clock.now - start }
    const args: unknown[] = JSON.parse(payload)
    const call = { ...info, args, input: args.length > 1 ? args : args.length ? args[0] : null }
    const mock = mocks.children.get(pipeline)
    let result: SimulationResult | undefined
    active++
    if (mock) clock.mocks++
    try {
      // The child, parent and recorded call must not share mutable JSON.
      const inputs = JSON.parse(payload)
      let output: unknown
      if (mock) {
        output = await mock(inputs, info)
      } else {
        descendants ??= new AbortController()
        result = await simulateRun(() => pipeline(...inputs), childId, simulation, depth + 1, descendants.signal, slots)
        if (result.status === "failed") throw result.error
        output = result.output
      }
      const raw = encodeResult(output)
      records[index] = { ...call, result, status: "passed", output: mock ? JSON.parse(raw) : output }
      row.status = "passed"
      resolve(JSON.parse(raw))
    } catch (error) {
      records[index] = { ...call, result, status: "failed", error }
      // Cancellation stops orchestration outside catch and settled joins.
      if (error instanceof MissingFixture) {
        row.status = "failed"
        outcome = { status: "failed", error }
      } else if (result?.trace.some(item => item.status === "interrupted")) {
        // An unknown effect leaves its owner unresolved. A settled join
        // cannot turn this into permission to run follow-up work.
        row.status = "interrupted"
        if (outcome?.status !== "failed") outcome = { status: "failed", error }
      } else if (!clock.canceled && !descendants?.signal.aborted) {
        row.status = "failed"
        reject(childFailure(name, error, !!mock))
      }
    } finally {
      if (mock) clock.mocks--
      active--
      clock.schedule(advance)
    }
  }

  function stop() {
    if (closed || outcome?.status === "failed") return
    canceledAt = clock.canceled ? clock.cancelAt : clock.now
    outcome = cancellation(canceledAt)
    clock.schedule(advance)
  }

  function advance() {
    if (clock.canceled) stop()
    // Like Sobek, drain already dispatched work after a race winner or
    // caught rejection. Only a new request at return time is unjoined.
    if (outcome?.status === "passed" && queue.length) {
      outcome = { status: "failed", error: new Error("pipeline returned with unjoined work") }
    }
    if (!outcome) {
      // Check the entire turn before any mock runs. Configuration errors
      // must not reach orchestration as ordinary step failures.
      const elapsedMs = clock.now - start
      let limits: Map<string, number> | undefined
      let checked: Map<FixtureStep, number> | undefined
      for (const request of queue) {
        const { row } = request
        if ("pipeline" in request) {
          if (depth >= 32) {
            outcome = { status: "failed", error: new Error(`invocation ${row.id}: maximum child depth of 32 exceeded`) }
            break
          }
          continue
        }
        if (row.kind === "timer") {
          defer(request, Number(request.payload), "null")
          continue
        }
        if (row.kind === "signal") {
          const { key, timeoutMs } = JSON.parse(request.payload)
          const id = `${row.name}:${key}`
          waits ??= new Set()
          if (waits.has(id)) {
            outcome = { status: "failed", error: new Error(`Duplicate signal wait for "${id}"`) }
            break
          }
          waits.add(id)
          const delivery = simulation.signals?.get(id)
          if (delivery && delivery.at < elapsedMs + timeoutMs) {
            defer(request, Math.max(0, delivery.at - elapsedMs), delivery.output)
          } else {
            defer(request, timeoutMs, '{"status":"timeout"}')
          }
          continue
        }
        if ((request.retry || request.recovery === "repeat") && row.handler.startsWith("workspace.")) {
          const policy = request.retry ? "retry" : "recovery"
          outcome = { status: "failed", error: new Error(`${policy} is unavailable in a mutable workspace`) }
          break
        }
        const files = row.scheduling?.bindings
        if (files) {
          const missing = bindings && files.find(({ name, type }) => !bindings.has(name) || bindings.get(name) !== type)
          if (missing) {
            outcome = { status: "failed", error: new Error(`Missing ${missing.type ?? "secret"} binding "${missing.name}" for step "${row.name}"`) }
            break
          }
          files.forEach(Object.freeze)
          Object.freeze(files)
        }
        // As in the engine, bind a name on first demand for the whole run.
        // Substitutions are single-hop and never change the authored request.
        const spec = row.scheduling?.environment
        if (spec) {
          environments ??= new Map(simulation.environments)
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
        const mock = mocks.step(row.handler, row.name)
        if (!mock) {
          outcome = { status: "failed", error: new MissingFixture(`No mock for "${row.handler}" (step "${row.name}")`) }
          break
        }
        if ("replies" in mock) {
          // Check that the entire turn has replies without reserving them.
          // Permits and retries can still change their dispatch order.
          const index = checked?.get(mock) ?? positions?.get(mock) ?? 0
          if (!mock.replies[index]) {
            outcome = { status: "failed", error: missingReply(mock, index, row.name) }
            break
          }
          if (!mock.repeat && queue.length > 1) (checked ??= new Map()).set(mock, index + 1)
        }
        request.mock = mock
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
      if (!queue.length && !active && !timers) {
        outcome = { status: "failed", error: new Error("pipeline stalled: pending promise with no ready steps") }
      }
    }
    if (outcome && (outcome.status === "failed" || !timers || clock.canceled)) {
      if (outcome.status === "failed") descendants?.abort()
      if (!active) done.resolve(outcome)
      return
    }

    for (const request of queue) {
      if ("pipeline" in request) void dispatchChild(request)
      else if (request.row.kind === "step" && dispatch(request) === "stop") break
    }
    queue.length = 0
  }

  parent?.addEventListener("abort", stop)
  if (!clock.canceled) void context.run({ host, control: { parent: 0 } }, async () => {
    try {
      const result = JSON.stringify((await root()) ?? null)
      if (result === undefined) throw new TypeError("Pipeline did not return JSON")
      outcome ??= { status: "passed", output: JSON.parse(result) as T }
    } catch (error) {
      outcome ??= { status: "failed", error }
    }
  })
  // Mock handlers run outside any surrounding simulation's context.
  context.exit(() => clock.schedule(advance))
  const result = await done.promise
  parent?.removeEventListener("abort", stop)
  closed = true
  if (result.status === "failed" || timers) {
    for (const row of trace) if (row.status === "pending") row.status = "blocked"
  }
  const elapsedMs = (canceledAt ?? clock.now) - start
  return { ...result, runId, elapsedMs, trace, measurements, logs, calls: callsFor(history, children) }
}
