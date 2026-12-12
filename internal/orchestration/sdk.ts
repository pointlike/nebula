// Sobek binds one resolver per VM. Node binds one per simulation.
import { bindTasks, hooks } from "../../sdk/runtime.ts"

export type Kind = "step" | "pipeline" | "child" | "join" | "timer" | "signal"
export const schedule = Symbol("schedule")
export const lazy = bindTasks(schedule, createResolver)
const ready = Promise.resolve()
type Pending<T> = { id: number, output: Promise<T> }
type Run<T> = (id: number, values: unknown[]) => Promise<T>
/** A lazy invocation. Await, return or pass it to another task to demand it.
 * Reusing the same handle shares one invocation within a run. */
export type Task<T> = PromiseLike<T> & { [schedule](parent: number): Pending<T> }
/** One branch of a `settled` or `mapSettled` result. Narrow by `status` before reading the value or error. */
export type Settled<T> = { status: "passed", value: T } | { status: "failed", error: unknown }
export type Args<I> = [I] extends [void] ? [] : [input: I]
export type Inputs<A extends unknown[]> = { [K in keyof A]: A[K] | Task<A[K]> }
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

export function createResolver() {
  // Keep the most recent explicit observation per pipeline. A join represents
  // all of its branches with one edge, rather than copying the whole history.
  const observed = new Map<number, number>()

  // Native await avoids a fresh resolved promise and .then chain per task.
  // Keep the same jobs: defer execution, then adopt the promise it returned.
  async function start<T>(run: Run<T>, id: number, values: unknown[]) {
    await ready
    const result = run(id, values)
    await ready
    return await result
  }

  function lazy<T>(
    kind: Kind, name: string, inputs: readonly unknown[],
    run: Run<T>,
    handler = "",
  ): Task<T> {
    let pending: Pending<T> | undefined
    return {
      [schedule](parent) {
        if (pending) return pending
        const deps: number[] = []
        const values = inputs.map(value => {
          if (value && typeof value === "object" && schedule in value) {
            const dependency = (value as Task<unknown>)[schedule](parent)
            deps.push(dependency.id)
            return dependency.output
          }
          return value
        })
        const data = kind === "join" ? [] : deps
        const control = kind === "join" ? deps : []
        const previous = observed.get(parent)
        if (previous && !deps.includes(previous)) control.push(previous)
        const id = hooks.__nebulaDeclare(kind, name, parent, data, control, handler)
        const output = start(run, id, values)
        return pending = { id, output }
      },
      // Promise assimilation reads `then` in the awaiting context, but calls
      // it in a later job. Capture the caller here, including for shared tasks.
      get then(): PromiseLike<T>["then"] {
        const parent = hooks.__nebulaScope()
        return (resolve, reject) => {
          const { id, output } = this[schedule](parent)
          return output.then(value => {
            observed.set(parent, id)
            return value
          }, error => {
            observed.set(parent, id)
            throw error
          }).then(resolve, reject)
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

export async function request<T>(id: number, name: string, value: unknown, arity = 1, recovery: RecoveryPolicy = ""): Promise<T> {
  let payload: string
  try {
    payload = JSON.stringify(value)
    if (payload === undefined) throw new TypeError(`${name}: expected a JSON input`)
  } catch (error) {
    hooks.__nebulaSettle(id, "failed")
    throw error
  }
  // Only the test adapter needs the arity: a single array and a tuple have
  // identical wire representations. Go receives one JSON payload either way.
  const output = await hooks.__nebulaRequest(id, payload, arity, recovery).catch(message => {
    throw new Error(`${name}: ${message}`)
  })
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
export function pipeline<I, O = void>(name: string, body: (input: I) => O | PromiseLike<O>): (...args: Inputs<Args<I>>) => Task<O>
export function pipeline<O>(name: string, body: (...args: unknown[]) => O | PromiseLike<O>) {
  if (!name) throw new Error("Missing pipeline name")
  return (...args: unknown[]) => lazy<O>("pipeline", name, args, async (id, values) => {
    const value = await input(id, values)
    hooks.__nebulaScope(id)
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

/** Demand every task in parallel and return results in input order.
 * Waits for every branch before throwing an AggregateError on failure. */
export function all<T extends unknown[]>(tasks: { [K in keyof T]: Task<T[K]> }): Task<T> {
  return lazy("join", "all", tasks, async (id, values) => {
    const results = await Promise.allSettled(values)
    const errors = results.filter(r => r.status === "rejected").map(r => r.reason)
    hooks.__nebulaSettle(id, errors.length ? "failed" : "passed")
    if (errors.length) throw new AggregateError(errors, errors.join("; "))
    return results.map(r => r.status === "fulfilled" ? r.value : undefined) as T
  })
}

type Outcomes<T extends readonly Task<unknown>[]> = { -readonly [K in keyof T]: Settled<Awaited<T[K]>> }

/** Lazily demand every task in parallel. Wait for every branch and return
 * its value or original error in input order, preserving tuple positions. */
export function settled<const T extends readonly Task<unknown>[]>(tasks: T): Task<Outcomes<T>> {
  return lazy("join", "settled", tasks, async (id, values) => {
    const results = await Promise.allSettled(values)
    hooks.__nebulaSettle(id, "passed")
    return results.map(r => r.status === "fulfilled"
      ? { status: "passed", value: r.value }
      : { status: "failed", error: r.reason }) as Outcomes<T>
  })
}
