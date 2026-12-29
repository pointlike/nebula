// Sobek binds one resolver per VM. Node binds one per simulation.
import { bindTasks, hooks } from "../../sdk/runtime.ts"

export type Kind = "step" | "pipeline" | "child" | "join" | "timer" | "signal"
export const schedule = Symbol("schedule")
const makeTask = bindTasks(schedule, createResolver)
const ready = Promise.resolve()
type Pending<T> = { id: number, output: Promise<T> }
type Run<T> = (id: number, values: unknown[]) => Promise<T>
/** A lazy invocation. Await, return or pass it to another task to demand it.
 * Reusing the same handle shares one invocation within a run. */
export type Task<T> = PromiseLike<T> & { [schedule](demand: Demand): Pending<T> }
/** One branch of a `settled` or `mapSettled` result. Narrow by `status` before reading the value or error. */
export type Settled<T> = { status: "passed", value: T } | { status: "failed", error: unknown }
export type Args<I> = [I] extends [void] ? [] : [input: I]
export type Inputs<A extends unknown[]> = { [K in keyof A]: A[K] | Task<A[K]> }
/** A missing top-level run result is stored and delivered as JSON null. */
export type JsonResult<T> = T extends void ? null : T

// Guard the public handle on both hosts, including Node's reusable wrapper.
// JSON.stringify invokes this only at a boundary; in-memory joins stay lazy.
const taskJSON = {
  value() {
    throw new TypeError("Cannot serialize a Task as JSON; use await or all() to resolve it first")
  },
}

export function lazy<T>(kind: Kind, name: string, inputs: readonly unknown[], run: Run<T>, handler?: string): Task<T> {
  return Object.defineProperty(makeTask(kind, name, inputs, run, handler), "toJSON", taskJSON)
}

export type RecoveryOptions = {
  /** If the result is unknown, stop (default) or repeat this invocation once. */
  recovery?: "stop" | "repeat"
}
export type RecoveryPolicy = "" | "repeat"

// Keep the default policy absent on the wire, including an explicit "stop".
export function recoveryPolicy(recovery: RecoveryOptions["recovery"]): RecoveryPolicy {
  if (recovery === undefined || recovery === "stop") return ""
  if (recovery !== "repeat") throw new RangeError("recovery must be stop or repeat")
  return recovery
}

// A newly demanded task advances the sequential gate. Shared tasks and
// eager collections may have started independently; keep their outcomes
// alongside it until a new demand explicitly takes them as predecessors.
export type Control = {
  parent: number
  gate?: number
  shared?: Set<number>
  // Membership only: never copy a pipeline's history into a new demand.
  covered?: Set<number>
}

// One synchronous walk of a task and its inputs. Keep its snapshot separate
// from the live scope, which can change before the result arrives.
export type Demand = {
  parent: number
  gate?: number
  shared?: number[]
  inputs?: number[]
  barrier?: number
}

function capture(scope: Control): Demand {
  return { parent: scope.parent, gate: scope.gate, shared: scope.shared && Array.from(scope.shared) }
}

function consume(scope: Control, { gate, shared, inputs }: Demand) {
  if (!gate && !shared && !inputs) return
  const covered = scope.covered ??= new Set()
  if (gate) {
    covered.add(gate)
    if (scope.gate === gate) scope.gate = undefined
  }
  // An overlapping map may have finished since capture. Only remove the
  // gates that this demand actually included.
  if (shared) {
    for (const id of shared) {
      covered.add(id)
      scope.shared?.delete(id)
    }
    if (!scope.shared?.size) scope.shared = undefined
  }
  if (inputs) for (const input of inputs) covered.add(input)
}

function observe(scope: Control, id: number, demand?: Demand) {
  if (demand) {
    consume(scope, demand)
    scope.gate = id
  } else if (!scope.covered?.has(id)) {
    // A separate observer can resume before an already-started sibling.
    // Keep this outcome even if it is also the most recent delivery.
    if (scope.gate === id) scope.gate = undefined
    scope.shared ??= new Set()
    scope.shared.add(id)
  }
}

// Collapse a fan-in once rather than copying all its edges to every task in
// the next wave. Empty and single-predecessor collections need no new node.
function barrier(parent: number, name: string, control: number[], failed = false) {
  if (control.length === 1) return control[0]
  const id = hooks.__nebulaDeclare("join", name, parent, [], control, "")
  hooks.__nebulaSettle(id, failed ? "failed" : "passed")
  return id
}

function compact({ parent, gate, shared }: Demand) {
  if (!shared) return gate
  return barrier(parent, "control", gate ? [gate, ...shared] : shared)
}

// Each item starts with the same gates, regardless of which lane was free.
// Outside a run, map also works with ordinary Node callbacks.
export function collection(name: string) {
  const enter = hooks.__nebulaScope
  if (!enter) return
  const scope = enter()
  const { parent } = scope
  const entry = capture(scope)
  const gate = compact(entry)
  const completed: Control[] = []
  return {
    start() { return enter({ parent, gate }) },
    restore() { enter(scope) },
    completed,
    finish(failed: boolean) {
      // On early rejection only finished callbacks contribute. In-flight
      // work can drain without changing the caller's dependencies later.
      const ids = new Set<number>()
      let coversEntry = false
      for (const item of completed) {
        if (!item || (item.gate === gate && !item.shared)) continue
        if (item.gate) ids.add(item.gate)
        if (item.shared) for (const id of item.shared) ids.add(id)
        if (item.covered) {
          if (gate && item.covered.has(gate)) coversEntry = true
          const covered = scope.covered ??= new Set()
          for (const id of item.covered) covered.add(id)
        }
      }
      // Reusing a handle can leave the entry gate alongside it. Any new
      // work in another item already took that gate as a predecessor.
      if (gate && coversEntry) ids.delete(gate)
      if (!ids.size || (ids.size === 1 && gate && ids.has(gate))) return
      const inputs = Array.from(ids)
      const id = barrier(parent, name, inputs, failed)
      if (inputs.length > 1) entry.inputs = inputs
      consume(scope, entry)
      observe(scope, id)
    },
  }
}

export function createResolver() {
  // Native await avoids a fresh resolved promise and .then chain per task.
  // Keep the same jobs: defer execution, then adopt the promise it returned.
  async function start<T>(run: Run<T>, id: number, values: unknown[]) {
    await ready
    const result = run(id, values)
    await ready
    return await result
  }

  async function observed<T>(scope: Control, invocation: Pending<T>, next?: Demand) {
    try {
      return await invocation.output
    } finally {
      observe(scope, invocation.id, next)
    }
  }

  function lazy<T>(
    kind: Kind, name: string, inputs: readonly unknown[],
    run: Run<T>,
    handler = "",
  ): Task<T> {
    let pending: Pending<T> | undefined
    return {
      [schedule](demand) {
        if (pending) return pending
        const { parent } = demand
        // The first new invocation inside the input walk makes this a
        // fan-out. Reused inputs alone need neither a join nor a new ID.
        if (demand.shared && demand.inputs) demand.barrier ??= compact(demand)
        const deps: number[] = []
        const values = inputs.map(value => {
          if (value && typeof value === "object" && schedule in value) {
            demand.inputs ??= []
            const dependency = (value as Task<unknown>)[schedule](demand)
            deps.push(dependency.id)
            demand.inputs.push(dependency.id)
            return dependency.output
          }
          return value
        })
        const data = kind === "join" ? [] : deps
        const control = kind === "join" ? deps : []
        const gate = demand.barrier ?? demand.gate
        if (gate && !deps.includes(gate)) control.push(gate)
        if (demand.shared && !demand.barrier) {
          const direct = new Set(deps)
          for (const id of demand.shared) if (!direct.has(id)) control.push(id)
        }
        const id = hooks.__nebulaDeclare(kind, name, parent, data, control, handler)
        const output = start(run, id, values)
        return pending = { id, output }
      },
      // Promise assimilation reads `then` in the awaiting context, but calls
      // it in a later job. Capture the caller here, including for shared tasks.
      get then(): PromiseLike<T>["then"] {
        const scope = hooks.__nebulaScope!()
        return (resolve, reject) => {
          const next = pending ? undefined : capture(scope)
          const invocation = pending ?? this[schedule](next!)
          return observed(scope, invocation, next).then(resolve, reject)
        }
      },
    }
  }
  return lazy
}

export async function input(id: number, values: unknown[]) {
  try {
    if (values.length > 1) return await Promise.all(values)
    return values.length ? await values[0] : null
  } catch (error) {
    hooks.__nebulaSettle(id, "blocked")
    throw error
  }
}

export type StepFailure = {
  message: string
  kind: "handler" | "process" | "timeout" | "queue-timeout" | "canceled" |
    "invalid-input" | "invalid-result" | "indeterminate" | "unknown"
  attempt: number
  exitCode?: number
}

/** A terminal step failure delivered to orchestration. */
export class StepError extends Error {
  declare readonly kind: StepFailure["kind"]
  /** Display name, which may differ from the registered handler. */
  declare readonly step: string
  /** One-based physical attempt, or zero when no attempt started. */
  declare readonly attempt: number
  declare readonly exitCode?: number

  constructor(step: string, failure: StepFailure) {
    super(`${step}: ${failure.message}`)
    // Keep Error's string and JSON behavior, including inside settled results.
    Object.defineProperties(this, {
      kind: { value: failure.kind },
      step: { value: step },
      attempt: { value: failure.attempt },
    })
    if (failure.exitCode !== undefined) Object.defineProperty(this, "exitCode", { value: failure.exitCode })
  }
}

export function isStepError(error: unknown): error is StepError {
  return error instanceof StepError
}

export async function request<T>(id: number, name: string, value: unknown, stepArity?: number, recovery: RecoveryPolicy = ""): Promise<T> {
  let payload: string
  try {
    payload = JSON.stringify(value)
    if (payload === undefined) throw new TypeError(`${name}: expected a JSON input`)
  } catch (error) {
    hooks.__nebulaSettle(id, "failed")
    throw error
  }
  // Steps supply their handler arity for mocks. Timers, signals and child
  // runs have no handler; a child failure belongs to a separate run.
  const response = hooks.__nebulaRequest(id, payload, stepArity ?? 1, recovery)
  let output: string
  try {
    output = await response
  } catch (error) {
    const failure = error as StepFailure
    if (stepArity === undefined) throw new Error(`${name}: ${failure.message}`)
    throw new StepError(name, failure)
  }
  return JSON.parse(output)
}

export function step<A extends unknown[], O>(name: string) {
  async function run(id: number, values: unknown[]) {
    const result = request<O>(id, name, await input(id, values), values.length)
    // Match `return request(...)` even when serialization rejects immediately.
    await ready
    return await result
  }
  return (...args: Inputs<A>) => lazy<O>("step", name, args, run)
}

export function pipeline<A extends unknown[], O>(name: string, body: (...args: A) => O | PromiseLike<O>): (...args: Inputs<A>) => Task<O>
export function pipeline<O>(name: string, body: (...args: unknown[]) => O | PromiseLike<O>) {
  if (!name) throw new Error("Missing pipeline name")
  return (...args: unknown[]) => lazy<O>("pipeline", name, args, async (id, values) => {
    const value = await input(id, values)
    hooks.__nebulaScope!({ parent: id })
    try {
      const result = await (values.length > 1 ? body(...value as unknown[]) : values.length ? body(value) : body())
      hooks.__nebulaSettle(id, "passed")
      return result
    } catch (error) {
      hooks.__nebulaSettle(id, "failed")
      throw error
    }
  })
}

// Check the actual keys so an interface need not declare an index signature.
// For keyless inputs require a record ({} is valid, a function isn't).
type Tasks<T = object> = readonly Task<unknown>[] | Record<keyof T extends never ? string : keyof T, Task<unknown>>
type Results<T> = { -readonly [K in keyof T]: Awaited<T[K]> }
type Outcomes<T> = { -readonly [K in keyof T]: Settled<Awaited<T[K]>> }

/** Demand every task in parallel and return results by position or name.
 * Waits for every branch before throwing an AggregateError on failure. */
export function all<T extends unknown[]>(tasks: { [K in keyof T]: Task<T[K]> }): Task<T>
export function all<const T extends Tasks<T>>(tasks: T): Task<Results<T>>
export function all(tasks: Tasks) {
  return join("all", tasks)
}

/** Lazily demand every task in parallel. Wait for every branch and return
 * its value or original error by position or name. */
export function settled<const T extends Tasks<T>>(tasks: T): Task<Outcomes<T>>
export function settled(tasks: Tasks) {
  return join("settled", tasks)
}

function join(name: "all" | "settled", tasks: Tasks) {
  let keys: (string | symbol)[] | undefined
  if (!Array.isArray(tasks)) {
    if (!tasks || typeof tasks !== "object" || schedule in tasks || tasks instanceof Promise) {
      throw new TypeError(name + "() expects an array or object of Tasks")
    }
    const named = tasks as Record<PropertyKey, Task<unknown>>
    keys = Reflect.ownKeys(named).filter(key => Object.prototype.propertyIsEnumerable.call(named, key))
    tasks = keys.map(key => {
      const task = named[key]
      if (!task || typeof task !== "object" || !(schedule in task)) {
        throw new TypeError(`${name}() expected a Task at ${String(key)}`)
      }
      return task
    })
  }
  return lazy("join", name, tasks, async (id, values) => {
    const results = await Promise.allSettled(values)
    const errors: unknown[] = []
    function collect(result: PromiseSettledResult<unknown>) {
      if (name === "settled") return result.status === "fulfilled"
        ? { status: "passed", value: result.value }
        : { status: "failed", error: result.reason }
      if (result.status === "fulfilled") return result.value
      errors.push(result.reason)
    }
    // Define own data properties even for keys such as "__proto__".
    const output = keys
      ? Object.fromEntries(keys.map((key, i) => [key, collect(results[i])]))
      : results.map(collect)
    hooks.__nebulaSettle(id, errors.length ? "failed" : "passed")
    if (errors.length) throw new AggregateError(errors, errors.join("; "))
    return output
  })
}
