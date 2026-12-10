import type { schedule as key, Kind, Task, createResolver } from "../internal/orchestration/sdk.ts"

export const handler = Symbol("handler")

// Sobek supplies hook functions on a fresh VM. In Node the test adapter
// installs one async-context lookup; no run or mock registry is global.
export type Host = {
  root: Task<unknown>
  resolve: ReturnType<typeof createResolver>
  tasks: WeakMap<Task<unknown>, Task<unknown>>
  scope: (next?: number) => number
  declare: (kind: Kind, name: string, parent: number, data: number[], control: number[], handler: string) => number
  settle: (id: number, status: "passed" | "failed" | "blocked") => void
  request: (id: number, input: string) => Promise<string>
}

export const runtime: { current: () => Host } = {
  current() { throw new Error("Resolve a task inside simulate()") },
}

export const __nebulaScope: Host["scope"] = next => runtime.current().scope(next)
export const __nebulaDeclare: Host["declare"] = (...args) => runtime.current().declare(...args)
export const __nebulaSettle: Host["settle"] = (id, status) => runtime.current().settle(id, status)
export const __nebulaRequest: Host["request"] = (id, input) => runtime.current().request(id, input)

// Bind even a module-level handle to a fresh resolver on first demand
// in each run. All consumers in that run get the same native SDK task.
export function bindTasks(schedule: typeof key): Host["resolve"] {
  return function lazy<T>(
    kind: Kind, name: string, inputs: unknown[],
    execute: (id: number, values: Promise<unknown>[]) => Promise<T>, handler?: string,
  ): Task<T> {
    const task: Task<T> = {
      [schedule](parent) {
        return bind()[schedule](parent)
      },
      get then() {
        return bind().then
      },
    }
    function bind() {
      const host = runtime.current()
      let bound = host.tasks.get(task)
      if (!bound) {
        // The CLI decodes a fresh entry input for every run. Direct task
        // dependencies, unlike JSON input, stay lazy and retain identity.
        const input = inputs[0]
        const copy = task === host.root && kind === "pipeline" &&
          input !== null && typeof input === "object" && !(schedule in input)
        bound = host.resolve(kind, name, copy ? [JSON.parse(JSON.stringify(input))] : inputs, execute, handler)
        host.tasks.set(task, bound)
      }
      return bound as Task<T>
    }
    return task
  }
}
