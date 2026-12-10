// The only host operation is requesting a named step with a JSON payload.
declare function __nebulaRequest(name: string, input: string): Promise<string>

export type Task<T> = PromiseLike<T>

function lazy<T>(start: () => Promise<T>): Task<T> {
  let result: Promise<T> | undefined
  return {
    then(resolve, reject) {
      result ??= Promise.resolve().then(start)
      return result.then(resolve, reject)
    },
  }
}

type Args<I> = [I] extends [void] ? [] : [input: I | Task<I>]

export function step<I = void, O = void>(name: string) {
  return (...args: Args<I>) => lazy<O>(async () => {
    const input = args.length ? await args[0] : null
    const payload = JSON.stringify(input)
    if (payload === undefined) throw new TypeError(`${name}: expected a JSON input`)
    const output = await __nebulaRequest(name, payload).catch(message => {
      throw new Error(message)
    })
    return JSON.parse(output)
  })
}

export function pipeline<I = void, O = void>(name: string, body: (input: I) => O | PromiseLike<O>) {
  if (!name) throw new Error("Missing pipeline name")
  return (...args: Args<I>) => lazy<O>(async () => body(await args[0] as I))
}

export function all<T extends unknown[]>(tasks: { [K in keyof T]: Task<T[K]> }): Task<T> {
  return lazy(async () => {
    const results = await Promise.allSettled(tasks)
    const errors = results.filter(r => r.status === "rejected").map(r => r.reason)
    if (errors.length) throw new AggregateError(errors, errors.join("; "))
    return results.map(r => r.status === "fulfilled" ? r.value : undefined) as T
  })
}
