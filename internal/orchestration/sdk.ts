// Sobek provides these hooks directly. Node binds the same resolver per simulation.
import { __nebulaDeclare, __nebulaRequest, __nebulaScope, __nebulaSettle, bindTasks } from "../../sdk/runtime.ts" // @node

export type Kind = "step" | "pipeline" | "join"
const schedule = Symbol("schedule")
export { schedule } // @node
const lazy = bindTasks(schedule) // @node
type Pending<T> = { id: number, output: Promise<T> }
export type Task<T> = PromiseLike<T> & { [schedule](parent: number): Pending<T> }
type Args<I> = [I] extends [void] ? [] : [input: I | Task<I>]

export function createResolver() { // @node
  // Keep the most recent explicit observation per pipeline. A join represents
  // all of its branches with one edge, rather than copying the whole history.
  const observed = new Map<number, number>()

  function lazy<T>(
    kind: Kind, name: string, inputs: unknown[],
    run: (id: number, values: Promise<unknown>[]) => Promise<T>,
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
          return Promise.resolve(value)
        })
        const data = kind === "join" ? [] : deps
        const control = kind === "join" ? deps : []
        const previous = observed.get(parent)
        if (previous && !deps.includes(previous)) control.push(previous)
        const id = __nebulaDeclare(kind, name, parent, data, control, handler)
        const output = Promise.resolve().then(() => run(id, values))
        return pending = { id, output }
      },
      // Promise assimilation reads `then` in the awaiting context, but calls
      // it in a later job. Capture the caller here, including for shared tasks.
      get then(): PromiseLike<T>["then"] {
        const parent = __nebulaScope()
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
  return lazy // @node
} // @node

async function input(id: number, values: Promise<unknown>[]) {
  try {
    return values.length ? await values[0] : null
  } catch (error) {
    __nebulaSettle(id, "blocked")
    throw error
  }
}

async function request<T>(id: number, name: string, value: unknown): Promise<T> {
  let payload: string
  try {
    payload = JSON.stringify(value)
    if (payload === undefined) throw new TypeError(`${name}: expected a JSON input`)
  } catch (error) {
    __nebulaSettle(id, "failed")
    throw error
  }
  const output = await __nebulaRequest(id, payload).catch(message => {
    throw new Error(`${name}: ${message}`)
  })
  return JSON.parse(output)
}

export function step<I = void, O = void>(name: string) {
  return (...args: Args<I>) => lazy<O>("step", name, args, async (id, values) => {
    return request<O>(id, name, await input(id, values))
  })
}

export type Artifact = {
  readonly kind: "tree"
  readonly digest: string
  readonly size: number
}

export function source(): Task<Artifact> {
  return step<void, Artifact>("source")()
}

type Command = {
  input?: Artifact | Task<Artifact>
  argv: readonly [string, ...string[]]
  env?: Readonly<Record<string, string>>
}

export type Build = Command & {
  outputs: readonly [string, ...string[]]
  // Opt in only when the declared inputs determine the entire output tree.
  cache?: { tools?: readonly string[], version?: string }
}

export function exec(name: string, options: Build): Task<Artifact>
export function exec(name: string, options: Command & { outputs?: never, cache?: never }): Task<void>
export function exec(name: string, { input: tree, ...command }: Command & { outputs?: readonly string[] }) {
  return lazy<Artifact | void>("step", name, [tree], async (id, values) => {
    const ref = await input(id, values)
    return request<Artifact | void>(id, name, { ...command, input: ref })
  }, "exec")
}

export function pipeline<I = void, O = void>(name: string, body: (input: I) => O | PromiseLike<O>) {
  if (!name) throw new Error("Missing pipeline name")
  return (...args: Args<I>) => lazy<O>("pipeline", name, args, async (id, values) => {
    const value = await input(id, values)
    __nebulaScope(id)
    try {
      const result = await body(value as I)
      __nebulaSettle(id, "passed")
      return result
    } catch (error) {
      __nebulaSettle(id, "failed")
      throw error
    }
  })
}

export function all<T extends unknown[]>(tasks: { [K in keyof T]: Task<T[K]> }): Task<T> {
  return lazy("join", "all", tasks, async (id, values) => {
    const results = await Promise.allSettled(values)
    const errors = results.filter(r => r.status === "rejected").map(r => r.reason)
    __nebulaSettle(id, errors.length ? "failed" : "passed")
    if (errors.length) throw new AggregateError(errors, errors.join("; "))
    return results.map(r => r.status === "fulfilled" ? r.value : undefined) as T
  })
}
