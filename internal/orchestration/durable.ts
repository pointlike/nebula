import { hooks } from "../../sdk/runtime.ts"
import { input, lazy, recoveryPolicy, request, step, type Inputs, type RecoveryOptions, type Task } from "./sdk.ts"
import { configure, type Scheduling } from "./scheduling.ts"
import { fileRequests, type FileBindings } from "./bindings.ts"
import { milliseconds, type Duration } from "./duration.ts"

export { milliseconds, type Duration } from "./duration.ts"

export type RetryWhen = {
  kinds?: readonly ("handler" | "process")[]
  /** Restricts process failures only. Without kinds, only these process exits match. */
  exitCodes?: readonly number[]
}

export type RetryOptions = {
  retry?: {
    /** Total attempts, including the first call but excluding recovery. */
    attempts: number
    delay?: Duration
    backoff?: "constant" | "exponential"
    maxDelay?: Duration
    /** Deterministically spread waits over the upper half of the capped delay. */
    jitter?: boolean
    when?: RetryWhen
  }
}

export type StepOptions<A extends unknown[] = []> = Scheduling<A> & RecoveryOptions & FileBindings & RetryOptions & {
  environment?: never
}

export type Retry = RetryWhen & { attempts: number, delayMs: number, maxDelayMs: number, exponential: boolean, jitter: boolean }

/** Wait on a durable timer without holding an execution slot. Simulation advances virtual time. */
export function sleep(duration: Duration): Task<void> {
  const ms = milliseconds(duration)
  return lazy("timer", "sleep", [], async id => { await request(id, "sleep", ms) })
}

function retryList<T>(values: readonly T[] | undefined, limit: number, valid: (item: T) => boolean, message: string) {
  if (values === undefined) return
  if (!Array.isArray(values) || !values.length || values.length > limit) throw new RangeError(message)
  // Validate exactly the snapshot the host receives, including sparse entries.
  const copy = [...values]
  if (new Set(copy).size !== copy.length || !copy.every(valid)) throw new RangeError(message)
  return copy
}

function retryFilter(when: RetryWhen): RetryWhen {
  if (!when || typeof when !== "object" || Array.isArray(when) ||
      when.kinds === undefined && when.exitCodes === undefined ||
      Object.keys(when).some(k => k !== "kinds" && k !== "exitCodes")) {
    throw new TypeError("retry.when expects kinds or exitCodes")
  }
  const kinds = retryList(when.kinds, 2, k => k === "handler" || k === "process",
    "retry.when.kinds must be a nonempty list of distinct handler or process kinds")
  const exitCodes = retryList(when.exitCodes, 255, code => Number.isInteger(code) && code >= 1 && code <= 255,
    "retry.when.exitCodes must be a nonempty list of distinct integers from 1 to 255")
  if (exitCodes && kinds && !kinds.includes("process")) throw new RangeError("retry.when.exitCodes requires the process kind")
  return { kinds, exitCodes }
}

// Capture the policy at declaration, but bind it only when the task is demanded.
export function retryPolicy(retry: RetryOptions["retry"]) {
  if (retry === undefined) return
  if (!retry || typeof retry !== "object" || Array.isArray(retry)) throw new TypeError("Expected a retry policy")
  const { attempts, delay = 0, backoff = "constant", maxDelay = 3153600000000, jitter = false, when } = retry
  if (!Number.isInteger(attempts) || attempts < 1 || attempts > 1000) {
    throw new RangeError("retry.attempts must be an integer from 1 to 1000")
  }
  if (backoff !== "constant" && backoff !== "exponential") {
    throw new RangeError("retry.backoff must be constant or exponential")
  }
  if (typeof jitter !== "boolean") throw new TypeError("retry.jitter must be a boolean")
  const delayMs = milliseconds(delay), maxDelayMs = milliseconds(maxDelay)
  const filter = when === undefined ? undefined : retryFilter(when)
  return (id: number) => hooks.__nebulaRetry(
    id, attempts, delayMs, maxDelayMs, backoff === "exponential", jitter, filter?.kinds, filter?.exitCodes,
  )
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
  const retry = retryPolicy(options.retry)
  return (...args: Inputs<A>) => lazy<O>("step", name, args, async (id, values) => {
    const value = await input(id, values)
    configure(id, options, (values.length > 1 ? value : values.length ? [value] : []) as A, undefined, bindings)
    retry?.(id)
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
  const retry = retryPolicy(options.retry)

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
    retry?.(id)
    // The host has already committed the effect. Reject only the shared
    // task on a bad response; settling the invocation again is invalid.
    return decode(decodeOutput, await request(id, name, value, 1, recovery))
  }
  return (...args: Inputs<[input: I]>) => lazy<O>("step", name, args, run)
}
