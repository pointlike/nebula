import { hooks } from "../../sdk/runtime.ts"
import { milliseconds, type Duration } from "./durable.ts"
import { lazy, request, type Task } from "./sdk.ts"

export type SignalResult<T> = { status: "received", data: T } | { status: "timeout" }

type WaitOptions = {
  /** Unique within this run and signal name. Up to 256 UTF-8 bytes. */
  key: string
  /** From first demand. Only receipts strictly before the deadline win. */
  timeout: Duration
}

export type Signal<T> = {
  /** Wait once per key and run. Share the returned task across consumers. */
  (options: WaitOptions): Task<SignalResult<T>>
  readonly signalName: string
}

export function checkSignalName(name: string) {
  if (typeof name !== "string" || !/^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$/.test(name)) {
    throw new TypeError("Invalid signal name")
  }
}

export function checkSignalText(value: string, field: string) {
  if (typeof value !== "string" || value.length > 256 || !/[^\s\u0085]/.test(value) || value.includes("\0")) {
    throw new TypeError(`Expected a nonblank ${field} without NUL, up to 256 UTF-8 bytes`)
  }
  // Sobek has no TextEncoder. Reject unpaired surrogates rather than
  // letting the JSON boundary silently change the correlation key.
  let bytes = 0
  for (const char of value) {
    const cp = char.codePointAt(0)!
    if (cp >= 0xd800 && cp <= 0xdfff) throw new TypeError(`Invalid Unicode in ${field}`)
    bytes += cp < 0x80 ? 1 : cp < 0x800 ? 2 : cp < 0x10000 ? 3 : 4
  }
  if (bytes > 256) throw new RangeError(`${field} exceeds 256 UTF-8 bytes`)
}

/** Decode the raw JSON synchronously on receipt. Decoder errors reject the
 * shared wait task; a timeout returns without calling the decoder. */
export function signal<const T>(name: string, decode: (raw: unknown) => Exclude<T, PromiseLike<unknown>>): Signal<T> {
  checkSignalName(name)
  if (typeof decode !== "function") throw new TypeError("Expected a signal decoder")
  function wait({ key, timeout }: WaitOptions) {
    checkSignalText(key, "signal key")
    if (timeout === undefined) throw new TypeError("Expected a signal timeout")
    const timeoutMs = milliseconds(timeout)
    return lazy<SignalResult<T>>("signal", name, [], async id => {
      const result = await request<SignalResult<unknown>>(id, name, { key, timeoutMs })
      if (result.status === "timeout") return result
      const data = decode(result.data)
      if (typeof (data as { then?: unknown } | null)?.then === "function") {
        if (data instanceof Promise) void data.catch(() => {})
        throw new TypeError("Expected a synchronous signal decoder")
      }
      return { status: "received", data }
    })
  }
  return Object.freeze(Object.assign(wait, { signalName: name }))
}

/** The current named run. Available during execution, never during discovery. */
export const run = Object.freeze({
  get id(): string {
    const id = hooks.__nebulaRunID
    if (!id) throw new Error("run.id is only available while executing a named run")
    return id
  },
})
