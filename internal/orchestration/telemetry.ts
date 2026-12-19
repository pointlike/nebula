import { hooks } from "../../sdk/runtime.ts"

export type Progress = {
  readonly completed: number
  readonly total: number
  readonly unit?: string
}

/** Report absolute counts for the current pipeline, synchronously. Only
 * the latest sample is visible while work is in flight. Counts and unit
 * are public; use a short identifier like "files", never a payload. */
export function progress(sample: Progress): void {
  if (!record(sample) || Object.keys(sample).some(k => k !== "completed" && k !== "total" && k !== "unit")) {
    throw new TypeError("Expected a progress sample")
  }
  const { completed, total, unit } = sample
  if (!Number.isSafeInteger(completed) || !Number.isSafeInteger(total) || total <= 0 || completed < 0 || completed > total) {
    throw new RangeError("Expected safe integer progress counts: 0 <= completed <= total, total > 0")
  }
  if (unit !== undefined && (typeof unit !== "string" || !/^[A-Za-z][A-Za-z0-9_-]{0,23}$/.test(unit))) {
    throw new TypeError("Invalid progress unit")
  }
  hooks.__nebulaProgress(completed, total, unit)
}

export type Measurement = {
  readonly kind: "counter" | "gauge" | "histogram"
  readonly name: string
  readonly description?: string
  readonly value: number
  readonly labels: Readonly<Record<string, string>>
}
type Scalar = string | number | boolean | null
export type LogFields = Readonly<Record<string, Scalar>>
export type LogEntry = {
  readonly kind: "log"
  readonly level: "debug" | "info" | "warn" | "error"
  readonly message: string
  readonly fields: LogFields
}

type Options<K extends string> = { labels?: readonly K[], description?: string }
type Labels<K extends string> = [K] extends [never] ? [] : [labels: Readonly<Record<K, string>>]
type Read = () => Measurement | LogEntry

// Each VM/simulation supplies a distinct sink. Even a module-level handle
// delivers once per run, without declaring an invocation or a control edge.
const deliveries = new WeakMap<typeof hooks.__nebulaObserve, WeakMap<Read, Promise<void>>>()
function defer(read: Read): PromiseLike<void> {
  return {
    then(resolve, reject) {
      const send = hooks.__nebulaObserve
      let seen = deliveries.get(send)
      if (!seen) deliveries.set(send, seen = new WeakMap())
      let pending = seen.get(read)
      if (!pending) {
        pending = Promise.resolve().then(() => send(JSON.stringify(read())))
        seen.set(read, pending)
      }
      return pending.then(resolve, reject)
    },
  }
}

function record(value: unknown): value is Record<string, unknown> {
  if (!value || typeof value !== "object") return false
  const proto = Object.getPrototypeOf(value)
  return proto === Object.prototype || proto === null
}

function validName(value: string) {
  return typeof value === "string" && /^[A-Za-z][A-Za-z0-9._-]{0,63}$/.test(value)
}

function validField(value: Scalar) {
  return value === null || typeof value === "boolean" || Number.isFinite(value) ||
    (typeof value === "string" && value.length <= 1024)
}

function metric<K extends string>(kind: Measurement["kind"], name: string, options: Options<K> = {}) {
  if (!validName(name)) throw new TypeError("Invalid metric name")
  if (!record(options) || Object.keys(options).some(k => k !== "labels" && k !== "description")) {
    throw new TypeError("Invalid metric options")
  }
  const { labels = [], description } = options
  if (description !== undefined && (typeof description !== "string" || description.length > 256)) {
    throw new TypeError("Invalid metric description")
  }
  if (!Array.isArray(labels) || labels.length > 8 || new Set(labels).size !== labels.length) {
    throw new TypeError("Expected up to 8 distinct metric labels")
  }
  const keys = [...labels].sort()
  if (!keys.every(validName)) throw new TypeError("Invalid metric label name")
  return (value: number, ...args: Labels<K>) => defer(() => {
    if (!Number.isFinite(value) || (kind === "counter" && value < 0)) {
      throw new RangeError(`Invalid ${kind} value`)
    }
    const supplied = args.length ? args[0] : {}
    if (!record(supplied) || Object.keys(supplied).length !== keys.length) {
      throw new TypeError(`Expected labels [${keys.join(", ")}] for ${name}`)
    }
    const labels: Record<string, string> = {}
    for (const key of keys) {
      const label = supplied[key]
      if (!Object.prototype.hasOwnProperty.call(supplied, key) || typeof label !== "string" || label.length > 128) {
        throw new TypeError(`Invalid label "${key}" for ${name}`)
      }
      labels[key] = label
    }
    return { kind, name, description, value, labels }
  })
}

/** Add a non-negative delta, or increment by one. Labels are public run data. */
export function counter<const K extends string = never>(name: string, options?: Options<K>) {
  const add = metric("counter", name, options)
  return { add, inc: (...labels: Labels<K>) => add(1, ...labels) }
}

/** Record the current value of a series. */
export function gauge<const K extends string = never>(name: string, options?: Options<K>) {
  return { set: metric("gauge", name, options) }
}

/** Record one sample, in the units chosen by the application. */
export function histogram<const K extends string = never>(name: string, options?: Options<K>) {
  const observe = metric("histogram", name, options)
  return { observe, record: observe }
}

function logger(level: LogEntry["level"]) {
  return (message: string, fields: LogFields = {}) => defer(() => {
    if (typeof message !== "string" || message.length > 2048 || !message.trim()) {
      throw new TypeError("Invalid log message")
    }
    if (!record(fields)) throw new TypeError("Expected a log fields object")
    const keys = Object.keys(fields)
    if (keys.length > 16) throw new TypeError("Expected up to 16 log fields")
    const values: Record<string, Scalar> = {}
    for (const key of keys) {
      const value = fields[key]
      if (!validName(key) || !validField(value)) throw new TypeError("Invalid log field")
      values[key] = value
    }
    return { kind: "log", level, message, fields: values }
  })
}

/** Public structured log entries, retained with the run even when previews are disabled. */
export const log = { debug: logger("debug"), info: logger("info"), warn: logger("warn"), error: logger("error") }
