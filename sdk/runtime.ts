import type { Retry } from "../internal/orchestration/durable.ts"
import { isEnvironment } from "../internal/orchestration/environment.ts"
import type { schedule as key, Control, Kind, RecoveryPolicy, Task, createResolver } from "../internal/orchestration/sdk.ts"

export const handler = Symbol("handler")

// Sobek supplies hook functions on a fresh VM. In Node the test adapter
// installs one async-context lookup; no run or mock registry is global.
export type Host = {
  runId: string
  policy: (options: { jobs?: number, queueTimeoutMs?: number }) => void
  resolve: ReturnType<typeof createResolver>
  tasks: WeakMap<Task<unknown>, Task<unknown>>
  scope: (next?: Control) => Control
  declare: (kind: Kind, name: string, parent: number, data: number[], control: number[], handler: string) => number
  settle: (id: number, status: "passed" | "failed" | "blocked") => void
  observe: (record: string) => void
  progress: (completed: number, total: number, unit?: string) => void
  retry: (id: number, policy: Retry) => void
  schedule: (id: number, options: string) => void
  request: (id: number, input: string, arity: number, recovery: RecoveryPolicy) => Promise<string>
  child: (id: number, pipeline: Function, args: unknown[]) => Promise<unknown>
}

export const runtime: { current: () => Host | undefined } = {
  current: () => undefined,
}

function current() {
  const host = runtime.current()
  if (!host) throw new Error("Resolve a task inside simulate()")
  return host
}

export const hooks = {
  get __nebulaRunID() { return runtime.current()?.runId },
  __nebulaSchedule(id: number, options: string) { current().schedule(id, options) },
  __nebulaPolicy(options: string) { current().policy(JSON.parse(options)) },
  get __nebulaScope() { return runtime.current()?.scope },
  get __nebulaDeclare() { return current().declare },
  get __nebulaSettle() { return current().settle },
  get __nebulaObserve() { return current().observe },
  get __nebulaProgress() { return current().progress },
  __nebulaRetry(
    id: number, attempts: number, delayMs: number, maxDelayMs: number, exponential: boolean,
    jitter: boolean, kinds?: Retry["kinds"], exitCodes?: Retry["exitCodes"],
  ) {
    current().retry(id, { attempts, delayMs, maxDelayMs, exponential, jitter, kinds, exitCodes })
  },
  get __nebulaRequest() { return current().request },
  get __nebulaChild() { return current().child },
}

// Only Sobek assigns wire ordinals. The simulator passes the callable
// itself, without keeping test declarations alive between simulations.
export const pipelines = new WeakMap<Function, { name: string, target?: number, jobs?: number, timeoutMs?: number }>()
export function registerPipeline(pipeline: Function, name: string, jobs?: number, timeoutMs?: number) {
  if (!runtime.current()) pipelines.set(pipeline, { name, jobs, timeoutMs })
}

// Reusable pipeline arguments are copied per simulation. Declarations may
// also be nested in an options object; JSON alone would lose their identity.
function copyArgument(value: object): unknown {
  if (isEnvironment(value)) return value
  const copy = JSON.parse(JSON.stringify(value))
  function restore(source: Record<string, unknown>, target: Record<string, unknown>) {
    for (const key of Object.keys(target)) {
      const child = target[key]
      if (!child || typeof child !== "object") continue
      const original = source[key]
      if (!original || typeof original !== "object") continue
      if (isEnvironment(original)) target[key] = original
      else restore(original as Record<string, unknown>, child as Record<string, unknown>)
    }
  }
  if (copy && typeof copy === "object") restore(value as Record<string, unknown>, copy)
  return copy
}

// Bind even a module-level handle to a fresh resolver on first demand
// in each run. All consumers in that run get the same native SDK task.
export function bindTasks(schedule: typeof key, _create: typeof createResolver): Host["resolve"] {
  return function lazy<T>(
    kind: Kind, name: string, inputs: readonly unknown[],
    execute: (id: number, values: unknown[]) => Promise<T>, handler?: string,
  ): Task<T> {
    const reusable = kind === "pipeline" && !runtime.current()
    const task: Task<T> = {
      [schedule](demand) {
        return bind()[schedule](demand)
      },
      get then() {
        return bind().then
      },
    }
    function bind() {
      const host = current()
      let bound = host.tasks.get(task)
      if (!bound) {
        const args = reusable ? inputs.map(value =>
          value !== null && typeof value === "object" && !(schedule in value)
            ? copyArgument(value) : value
        ) : inputs
        bound = host.resolve(kind, name, args, execute, handler)
        host.tasks.set(task, bound)
      }
      return bound as Task<T>
    }
    return task
  }
}
