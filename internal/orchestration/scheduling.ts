import { hooks } from "../../sdk/runtime.ts"
import { pipeline as compose, type Args, type Inputs, type Task } from "./sdk.ts"
import { schema, validate, type Arguments, type Params, type Schema } from "./inputs.ts"
import type { Environment } from "./environment.ts"

export type Priority = "critical" | "high" | "normal" | "low" | "idle"
type Bytes = number | `${number}${"KiB" | "MiB" | "GiB" | "TiB"}`
export type Resources = {
  cpu?: number | { min: number, preferred: number }
  memory?: Bytes
  disk?: Bytes
}
export type Requirements = { os?: string, arch?: string, labels?: readonly string[], pool?: string }
export type Scheduling<A extends unknown[] = []> = {
  resources?: Resources
  requires?: Requirements
  concurrency?: { group: string | ((...args: A) => string), limit: number }
  preemption?: "never" | "restart"
}
export type PipelineOptions<A extends unknown[] = []> = {
  title?: string
  description?: string
  priority?: Priority
  queue?: string
  concurrency?: {
    group: string | ((...args: A) => string)
    policy?: "queue" | "reject" | "latest" | "cancel-previous"
  }
}
type Untyped<A extends unknown[]> = PipelineOptions<A> & { inputs?: never }

function positive(value: number, name: string) {
  if (!Number.isSafeInteger(value) || value <= 0) throw new RangeError(`Invalid ${name}`)
  return value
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

// Only build operations supply an environment. It travels with placement,
// never in the JSON handler input.
export function configure<A extends unknown[]>(id: number, options: Scheduling<A>, args: A, environment?: Environment) {
  const { resources, requires, concurrency, preemption } = options
  if (!resources && !requires && !concurrency && !preemption && !environment) return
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
      preferredCPUMillis, requires, preemption, environment,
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
): (...args: Inputs<Arguments<S>>) => Task<O>
/** Define a callable pipeline. Each call creates a lazy task with the body's inferred arguments and result. */
export function pipeline<A extends unknown[], O>(name: string, body: (...args: A) => O | PromiseLike<O>, options?: Untyped<A>): (...args: Inputs<A>) => Task<O>
/** Define a pipeline with explicit input and output types. Default-export it to run it from the CLI. */
export function pipeline<I, O = void>(name: string, body: (input: I) => O | PromiseLike<O>, options?: Untyped<Args<I>>): (...args: Inputs<Args<I>>) => Task<O>
export function pipeline<A extends unknown[], O>(name: string, body: (...args: A) => O | PromiseLike<O>, options?: PipelineOptions<A> & { inputs?: Schema }) {
  if (typeof name !== "string" || !name.trim() || typeof body !== "function") throw new TypeError("Expected a pipeline name and body")
  const { title, description, priority, queue, concurrency } = options ?? {}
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
    if (hooks.__nebulaScope() === 1) {
      hooks.__nebulaPolicy(JSON.stringify({ priority, queue, group: concurrency && group(concurrency.group, args), policy: concurrency?.policy }))
    }
    return body(...args)
  } : body)
  // Discovery reads only the default export, even in a module that defines
  // several pipelines. Keep executable options out of the descriptor.
  return Object.defineProperty(invoke, "__nebulaMetadata", {
    value: Object.freeze({ name, title, description, queue, priority, inputs }),
  })
}

/** Run up to `concurrency` operations at once and return results in input order.
 * Stops requesting new work on failure. Use `all` to collect failures across every branch. */
export async function map<I, O>(items: readonly I[], options: { concurrency: number }, fn: (item: I, index: number) => O | PromiseLike<O>): Promise<O[]> {
  const count = positive(options.concurrency, "map concurrency")
  const results: O[] = []
  let index = 0
  let stopped = false
  async function lane() {
    while (!stopped && index < items.length) {
      const i = index++
      try {
        results[i] = await fn(items[i], i)
      } catch (error) {
        stopped = true
        throw error
      }
    }
  }
  await Promise.all(Array.from({ length: Math.min(count, items.length) }, lane))
  return results
}
