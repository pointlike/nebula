import { hooks, pipelines, registerPipeline } from "../../sdk/runtime.ts"
import { collection, input, lazy, pipeline as compose, request, type Args, type Inputs, type Settled, type Task } from "./sdk.ts"
import { schema, validate, type Arguments, type Params, type Schema } from "./inputs.ts"
import type { Environment } from "./environment.ts"
import type { BindingRequest } from "./bindings.ts"
import { milliseconds, type Duration } from "./duration.ts"

export type Priority = "critical" | "high" | "normal" | "low" | "idle"
type Bytes = number | `${number}${"KiB" | "MiB" | "GiB" | "TiB"}`
export type Resources = {
  cpu?: number | { min: number, preferred: number }
  memory?: Bytes
  disk?: Bytes
}
export type Requirements = { os?: string, arch?: string, labels?: readonly string[], pool?: string }
export type Scheduling<A extends unknown[] = []> = {
  /** Execution budget per physical attempt, excluding time in the queue. */
  timeout?: Duration
  /** From ready to authorization, independently for each attempt. */
  queueTimeout?: Duration
  resources?: Resources
  requires?: Requirements
  concurrency?: { group: string | ((...args: A) => string), limit: number }
  preemption?: "never" | "restart"
}
export type PipelineOptions<A extends unknown[] = []> = {
  title?: string
  description?: string
  /** Default execution budget per turn, including queue time. */
  timeout?: Duration
  /** Maximum wait for a run group and default queue limit for each step. */
  queueTimeout?: Duration
  /** Maximum simultaneous step attempts in a run. */
  jobs?: number
  priority?: Priority
  queue?: string
  concurrency?: {
    group: string | ((...args: A) => string)
    policy?: "queue" | "reject" | "latest" | "cancel-previous"
  }
}
type Untyped<A extends unknown[]> = PipelineOptions<A> & { inputs?: never }

declare const parameters: unique symbol
declare const normalized: unique symbol
/** A callable pipeline declaration. Call it for a nested task or pass it to `child` for a separate run. */
export type Pipeline<A extends unknown[], O, N = unknown> = {
  readonly [parameters]: A
  readonly [normalized]: N
  (...args: Inputs<A>): Task<O>
}

function positive(value: number, name: string) {
  if (!Number.isSafeInteger(value) || value <= 0) throw new RangeError(`Invalid ${name}`)
  return value
}
function limit(value: Duration | undefined, name: string) {
  return value === undefined ? undefined : positive(milliseconds(value), name)
}
function bytes(value: Bytes | undefined) {
  if (value === undefined) return 0
  if (typeof value === "number") return positive(value, "byte count")
  const match = /^(\d+(?:\.\d+)?)(KiB|MiB|GiB|TiB)$/.exec(value)
  if (!match) throw new RangeError(`Invalid memory or disk size: ${value}`)
  return positive(Number(match[1]) * 1024 ** ("KMGT".indexOf(match[2][0]) + 1), "byte count")
}

function group<A extends unknown[]>(selector: string | ((...args: A) => string), args: A) {
  const name = typeof selector === "function" ? selector(...args) : selector
  if (typeof name !== "string" || !name.trim()) throw new TypeError("Expected a concurrency group name")
  return name
}

// Environment and file requests travel with placement, never in the JSON handler input.
export function configure<A extends unknown[]>(
  id: number, options: Scheduling<A>, args: A, environment?: Environment, bindings?: readonly BindingRequest[],
) {
  const { resources, requires, concurrency, preemption, timeout, queueTimeout } = options
  if (!resources && !requires && !concurrency && !preemption && !environment && !bindings && timeout === undefined && queueTimeout === undefined) return
  try {
    const cpu = resources?.cpu ?? 1
    const millis = (n: number) => {
      const value = positive(Math.round(n * 1000), "CPU request")
      if (value / 1000 !== n) throw new RangeError("CPU must be a whole number of millicores")
      return value
    }
    const cpuMillis = millis(typeof cpu === "number" ? cpu : cpu.min)
    const preferredCPUMillis = typeof cpu === "number" ? 0 : millis(cpu.preferred)
    if (preferredCPUMillis && preferredCPUMillis < cpuMillis) throw new RangeError("preferred CPU is below min")
    if (preemption && preemption !== "never" && preemption !== "restart") throw new RangeError("Invalid preemption policy")
    hooks.__nebulaSchedule(id, JSON.stringify({
      resources: { cpuMillis, memory: bytes(resources?.memory), disk: bytes(resources?.disk) },
      preferredCPUMillis, requires, preemption, environment, bindings,
      timeoutMs: limit(timeout, "timeout"), queueTimeoutMs: limit(queueTimeout, "queueTimeout"),
      concurrency: concurrency && { group: group(concurrency.group, args), limit: positive(concurrency.limit, "concurrency limit") },
    }))
  } catch (error) {
    hooks.__nebulaSettle(id, "failed")
    throw error
  }
}

/** Define a callable pipeline with validated inputs. The body receives defaults from `options.inputs`. */
export function pipeline<S extends Schema, O>(
  name: string, body: (params: Params<S>) => O | PromiseLike<O>,
  options: PipelineOptions<[Params<S>]> & { inputs: S },
): Pipeline<Arguments<S>, O, Params<S>>
/** Define a callable pipeline. Each call creates a lazy task with the body's inferred arguments and result. */
export function pipeline<A extends unknown[], O>(name: string, body: (...args: A) => O | PromiseLike<O>, options?: Untyped<A>): Pipeline<A, O>
/** Define a pipeline with explicit input and output types. Default-export it to run it from the CLI. */
export function pipeline<I, O = void>(name: string, body: (input: I) => O | PromiseLike<O>, options?: Untyped<Args<I>>): Pipeline<Args<I>, O>
export function pipeline<A extends unknown[], O>(name: string, body: (...args: A) => O | PromiseLike<O>, options?: PipelineOptions<A> & { inputs?: Schema }) {
  if (typeof name !== "string" || !name.trim() || typeof body !== "function") throw new TypeError("Expected a pipeline name and body")
  const { title, description, priority, queue, concurrency, jobs } = options ?? {}
  if (jobs !== undefined && positive(jobs, "jobs") > 1_000_000) throw new RangeError("jobs exceeds 1000000")
  const timeoutMs = limit(options?.timeout, "timeout")
  const queueTimeoutMs = limit(options?.queueTimeout, "queueTimeout")
  if (title !== undefined && typeof title !== "string") throw new TypeError("Expected a pipeline title")
  if (description !== undefined && typeof description !== "string") throw new TypeError("Expected a pipeline description")
  if (queue !== undefined && (typeof queue !== "string" || !queue.trim())) throw new TypeError("Invalid run queue")
  if (priority !== undefined && !["critical", "high", "normal", "low", "idle"].includes(priority)) throw new RangeError("Invalid run priority")
  if (concurrency?.policy !== undefined && !["queue", "reject", "latest", "cancel-previous"].includes(concurrency.policy)) throw new RangeError("Invalid run policy")
  if (concurrency && typeof concurrency.group !== "function") group(concurrency.group, [])
  const inputs = options?.inputs === undefined ? undefined : schema(options.inputs)
  const invoke = compose(name, options ? (...args: A) => {
    if (inputs) {
      if (args.length > 1) throw new TypeError("Expected one pipeline input object")
      args = [validate(inputs, args[0])] as A
    }
    // Both the group selector and the body see the same validated defaults.
    // Nested pipelines inherit their owning run's scheduling policy.
    if (hooks.__nebulaScope!().parent === 1) {
      hooks.__nebulaPolicy(JSON.stringify({
        priority, queue, queueTimeoutMs, jobs,
        group: concurrency && group(concurrency.group, args), policy: concurrency?.policy,
      }))
    }
    return body(...args)
  } : body)
  registerPipeline?.(invoke, name, jobs, timeoutMs)
  // Discovery reads only the default export, even in a module that defines
  // several pipelines. Keep executable options out of the descriptor.
  return Object.defineProperty(invoke, "__nebulaMetadata", {
    value: Object.freeze({ name, title, description, queue, priority, inputs, timeoutMs, queueTimeoutMs, jobs }),
  }) as Pipeline<A, O>
}

/** Lazily run a module-level pipeline from this bundle as a separate child run.
 * Direct Task arguments resolve in the parent before the child starts.
 * The resolved arguments and the child's result cross a JSON boundary. */
export function child<A extends unknown[], O>(pipeline: Pipeline<A, O>, ...args: NoInfer<Inputs<A>>): Task<O> {
  const declaration = pipelines.get(pipeline)
  if (!declaration) throw new TypeError("child() requires a module-level pipeline")
  const { name, target, jobs, timeoutMs } = declaration
  return lazy("child", name, args, async (id, values) => {
    const value = await input(id, values)
    const args = values.length > 1 ? value as unknown[] : values.length ? [value] : []
    if (target === undefined) return hooks.__nebulaChild(id, pipeline, args) as Promise<O>
    return request<O>(id, name, { target, args, jobs, timeoutMs })
  })
}

/** Run up to `concurrency` operations at once and return results in input order.
 * Stops requesting new work on failure. Use `mapSettled` to continue after failures. */
export function map<I, O>(items: readonly I[], options: { concurrency: number }, fn: (item: I, index: number) => O | PromiseLike<O>): Promise<O[]> {
  return collect("map", items, options, fn)
}

async function collect<I, O>(name: string, items: readonly I[], options: { concurrency: number }, fn: (item: I, index: number) => O | PromiseLike<O>): Promise<O[]> {
  const count = positive(options.concurrency, "map concurrency")
  const results: O[] = []
  const group = items.length ? collection(name) : undefined
  let index = 0
  let stopped = false
  async function lane() {
    while (!stopped && index < items.length) {
      const i = index++
      const item = group?.start()
      try {
        results[i] = await fn(items[i], i)
      } catch (error) {
        stopped = true
        throw error
      } finally {
        if (group && item) group.completed[i] = item
      }
    }
  }
  const lanes = Array.from({ length: Math.min(count, items.length) }, lane)
  // The synchronous prefixes of the lanes entered item scopes. Restore the
  // caller before yielding, including when it starts another collection.
  group?.restore()
  try {
    await Promise.all(lanes)
  } finally {
    group?.finish(stopped)
  }
  return results
}

/** Run up to `concurrency` operations at once. Continue after failures and
 * return each value or original error in input order. */
export function mapSettled<I, O>(items: readonly I[], options: { concurrency: number }, fn: (item: I, index: number) => O | PromiseLike<O>): Promise<Settled<O>[]> {
  return collect<I, Settled<O>>("mapSettled", items, options, async (item, index) => {
    try {
      return { status: "passed", value: await fn(item, index) }
    } catch (error) {
      return { status: "failed", error }
    }
  })
}
