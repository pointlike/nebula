import { hooks } from "../../sdk/runtime.ts"
import { input, lazy, recoveryPolicy, request, step, type Inputs, type RecoveryOptions, type Task } from "./sdk.ts"
import { configure, type Scheduling } from "./scheduling.ts"
import { fileRequests, type FileBindings } from "./bindings.ts"

/** Nonnegative whole milliseconds, or a duration such as `"250ms"`, `"1.5s"` or `"2h"`. */
export type Duration = number | `${number}${"ms" | "s" | "m" | "h" | "d"}`
export type StepOptions<A extends unknown[] = []> = Scheduling<A> & RecoveryOptions & FileBindings & {
  environment?: never
  retry?: {
    /** Total attempts, including the first call but excluding recovery. */
    attempts: number
    delay?: Duration
    backoff?: "constant" | "exponential"
    maxDelay?: Duration
  }
}

export type Retry = { attempts: number, delayMs: number, maxDelayMs: number, exponential: boolean }

// Keep deadlines representable in both Go durations and JS Unix microseconds.
export function milliseconds(value: Duration): number {
  let ms: number
  if (typeof value === "number") {
    ms = value
  } else {
    const match = typeof value === "string" && /^(\d+(?:\.\d+)?)(ms|s|m|h|d)$/.exec(value)
    if (!match) throw new RangeError(`Invalid duration: ${value}`)
    const units: Record<string, number> = { ms: 1, s: 1000, m: 60000, h: 3600000, d: 86400000 }
    // Multiplication can turn 1.001s into 1000.9999999999999ms. Check
    // the conversion in the original unit before accepting the integer.
    const n = Number(match[1]), unit = units[match[2]]
    ms = Math.round(n * unit)
    if (ms / unit !== n) throw new RangeError(`Invalid duration: ${value} (expected whole milliseconds)`)
  }
  if (!Number.isSafeInteger(ms) || ms < 0 || ms > 3153600000000) {
    throw new RangeError(`Invalid duration: ${value} (expected whole milliseconds up to 36500 days)`)
  }
  return ms
}

/** Wait on a durable timer without holding an execution slot. Simulation advances virtual time. */
export function sleep(duration: Duration): Task<void> {
  const ms = milliseconds(duration)
  return lazy("timer", "sleep", [], async id => { await request(id, "sleep", ms) })
}

function retryPolicy({ attempts, delay = 0, backoff = "constant", maxDelay = 3153600000000 }: NonNullable<StepOptions["retry"]>) {
  if (!Number.isInteger(attempts) || attempts < 1 || attempts > 1000) {
    throw new RangeError("retry.attempts must be an integer from 1 to 1000")
  }
  if (backoff !== "constant" && backoff !== "exponential") {
    throw new RangeError("retry.backoff must be constant or exponential")
  }
  return { attempts, delayMs: milliseconds(delay), maxDelayMs: milliseconds(maxDelay), exponential: backoff === "exponential" }
}

function checkExtensionName(name: string) {
  // Match validHandler in internal/extension, including reserved namespaces.
  if (typeof name !== "string" || name.length > 128 || /^(workspace|nebula)\./i.test(name) ||
      !/^[A-Za-z0-9][A-Za-z0-9_-]*(\.[A-Za-z0-9][A-Za-z0-9_-]*)+$/.test(name)) {
    throw new TypeError("Expected a namespaced extension handler, e.g. acme.deploy")
  }
}

export function defineStep<A extends unknown[], O>(name: string, options?: StepOptions<A>) {
  if (!options) return step<A, O>(name)
  if (options.environment !== undefined) throw new TypeError("Only exec and workspace accept an environment")
  const bindings = fileRequests(options)
  if (bindings) checkExtensionName(name)
  const recovery = recoveryPolicy(options.recovery)
  const policy = options.retry && retryPolicy(options.retry)
  return (...args: Inputs<A>) => lazy<O>("step", name, args, async (id, values) => {
    const value = await input(id, values)
    configure(id, options, (values.length > 1 ? value : values.length ? [value] : []) as A, undefined, bindings)
    if (policy) hooks.__nebulaRetry(id, policy.attempts, policy.delayMs, policy.maxDelayMs, policy.exponential)
    return request<O>(id, name, value, values.length, recovery)
  })
}

type Decoder<T> = (value: unknown) => Exclude<T, PromiseLike<unknown>>
export type ExtensionOptions<I, O> = StepOptions<[input: NoInfer<I>]> & {
  /** Validate and normalize the resolved argument before scheduling and dispatch. */
  input: Decoder<I>
  /** Decode the handler's successful JSON response. Throwing rejects the task without retrying. */
  output: Decoder<O>
}

function decode<T>(decoder: Decoder<T>, raw: unknown): T {
  const value = decoder(raw)
  if (typeof (value as { then?: unknown } | null)?.then === "function") {
    if (value instanceof Promise) void value.catch(() => {})
    throw new TypeError("Expected a synchronous extension decoder")
  }
  return value
}

export function extension<I, O>(name: string, options: ExtensionOptions<I, O>) {
  checkExtensionName(name)
  if (typeof options?.input !== "function" || typeof options.output !== "function") {
    throw new TypeError("Expected extension input and output decoders")
  }
  const { input: decodeInput, output: decodeOutput } = options
  if (options.environment !== undefined) throw new TypeError("Only exec and workspace accept an environment")
  const bindings = fileRequests(options)
  const recovery = recoveryPolicy(options.recovery)
  const policy = options.retry && retryPolicy(options.retry)

  async function run(id: number, values: unknown[]) {
    const raw = await input(id, values)
    let value: I
    try {
      if (values.length !== 1) throw new TypeError(`${name}: expected one JSON argument`)
      value = decode(decodeInput, raw)
    } catch (error) {
      hooks.__nebulaSettle(id, "failed")
      throw error
    }
    configure(id, options, [value], undefined, bindings)
    if (policy) hooks.__nebulaRetry(id, policy.attempts, policy.delayMs, policy.maxDelayMs, policy.exponential)
    // The host has already committed the effect. Reject only the shared
    // task on a bad response; settling the invocation again is invalid.
    return decode(decodeOutput, await request(id, name, value, 1, recovery))
  }
  return (...args: Inputs<[input: I]>) => lazy<O>("step", name, args, run)
}
