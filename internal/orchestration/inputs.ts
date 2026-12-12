type Options<T> = { description?: string, default?: T, optional?: boolean }
type Numeric = Options<number> & { min?: number, max?: number }
type Field =
  | ({ type: "string" } & Options<string>)
  | ({ type: "boolean" } & Options<boolean>)
  | ({ type: "number" } & Numeric)
  | ({ type: "enum", values: readonly string[] } & Options<string>)
export type Schema = Record<string, Field>

function field<T extends Field["type"], O>(type: T, options?: O) {
  if (options !== undefined && !record(options)) throw new TypeError("Expected input options")
  return { ...options!, type } as const
}

/** Declare a pipeline's `inputs` schema. Callers may omit defaulted fields;
 * the pipeline body receives validated values, including literal enum choices. */
export const input = {
  string<const O extends Options<string> = {}>(options?: O) {
    return field("string", options)
  },
  boolean<const O extends Options<boolean> = {}>(options?: O) {
    return field("boolean", options)
  },
  number<const O extends Numeric = {}>(options?: O) {
    return field("number", options)
  },
  enum<const V extends readonly string[], const O extends Options<NoInfer<V[number]>> = {}>(values: V, options?: O) {
    return { ...field("enum", options), values } as const
  },
}

type Value<F> = F extends { type: "enum", values: readonly (infer V)[] } ? V
  : F extends { type: "boolean" } ? boolean : F extends { type: "number" } ? number : string
type Values<S> = { -readonly [K in keyof S]: Value<S[K]> }
type Defaulted<S> = { [K in keyof S]: S[K] extends { default: string | number | boolean } ? K : never }[keyof S]
type Optional<S> = { [K in keyof S]: S[K] extends { optional: true } ? K : never }[keyof S]
type Omissible<S, K extends keyof S> = Omit<Values<S>, K> & Partial<Pick<Values<S>, K>>
export type Params<S> = Omissible<S, Exclude<Optional<S>, Defaulted<S>>>
type Supplied<S> = keyof S extends never ? Record<string, never> : Omissible<S, Defaulted<S> | Optional<S>>
export type Arguments<S> = {} extends Supplied<S> ? [params?: Supplied<S>] : [params: Supplied<S>]

function record(value: unknown): value is Record<string, unknown> {
  if (!value || typeof value !== "object") return false
  const proto = Object.getPrototypeOf(value)
  return proto === Object.prototype || proto === null
}

function check(name: string, field: Field, value: unknown) {
  if (field.type === "enum") {
    if (typeof value !== "string" || !field.values.includes(value)) {
      throw new TypeError(`Input "${name}" must be one of ${field.values.join(", ")}`)
    }
  } else if (field.type === "number") {
    if (typeof value !== "number" || !Number.isFinite(value)) throw new TypeError(`Input "${name}" must be a finite number`)
    if (field.min !== undefined && value < field.min) throw new RangeError(`Input "${name}" must be at least ${field.min}`)
    if (field.max !== undefined && value > field.max) throw new RangeError(`Input "${name}" must be at most ${field.max}`)
  } else if (typeof value !== field.type) {
    throw new TypeError(`Input "${name}" must be a ${field.type}`)
  }
}

// Copy and validate once at definition time. Neither changing an options
// object later nor mutating a previous invocation can change this schema.
export function schema(inputs: Schema): Schema {
  if (!record(inputs)) throw new TypeError("Expected an inputs object")
  return Object.freeze(Object.fromEntries(Object.entries(inputs).map(([name, value]) => {
    const invalid = () => new TypeError(`Invalid input definition for "${name}"`)
    if (!name.trim() || !record(value)) throw invalid()
    const field = { ...value }
    const keys = ["type", "optional", "description", "default"]
    if (field.description !== undefined && typeof field.description !== "string") throw invalid()
    if (field.optional !== undefined && typeof field.optional !== "boolean") throw invalid()
    if (field.type === "enum") {
      keys.push("values")
      if (!Array.isArray(field.values) || !field.values.length) throw invalid()
      const values = [...field.values]
      if (values.some(v => typeof v !== "string") || new Set(values).size !== values.length) throw invalid()
      field.values = Object.freeze(values)
    } else if (field.type === "number") {
      keys.push("min", "max")
      const { min, max } = field
      if ((min !== undefined && !Number.isFinite(min)) || (max !== undefined && !Number.isFinite(max)) ||
          (min !== undefined && max !== undefined && min > max)) throw invalid()
    } else if (field.type !== "string" && field.type !== "boolean") {
      throw invalid()
    }
    if (Object.keys(field).some(key => !keys.includes(key))) throw invalid()
    if (field.default !== undefined) check(name, field, field.default)
    return [name, Object.freeze(field)]
  })))
}

export function validate(fields: Schema, raw: unknown = {}) {
  if (!record(raw)) throw new TypeError("Expected a pipeline input object")
  for (const name of Object.keys(raw)) {
    if (!Object.prototype.hasOwnProperty.call(fields, name)) throw new TypeError(`Unknown input "${name}"`)
  }
  const result: [string, unknown][] = []
  for (const [name, field] of Object.entries(fields)) {
    let value = Object.prototype.hasOwnProperty.call(raw, name) ? raw[name] : undefined
    if (value === undefined) {
      if (field.default !== undefined) value = field.default
      else if (field.optional) continue
      else throw new TypeError(`Missing required input "${name}"`)
    }
    check(name, field, value)
    result.push([name, value])
  }
  return Object.fromEntries(result)
}
