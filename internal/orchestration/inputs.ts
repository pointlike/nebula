type Options<T> = {
  label?: string
  description?: string
  placeholder?: string
  example?: T
  default?: T
  optional?: boolean
}
type Numeric = Options<number> & { min?: number, max?: number }
type Text = Options<string> & { minLength?: number, maxLength?: number, pattern?: string, multiline?: boolean }
type List<T> = Options<readonly T[]> & { minItems?: number, maxItems?: number }
type Field =
  | ({ type: "string" } & Text)
  | ({ type: "boolean" } & Options<boolean>)
  | ({ type: "number" | "integer" } & Numeric)
  | ({ type: "enum", values: readonly string[] } & Options<string>)
  | ({ type: "array", items: Field } & List<unknown>)
  | ({ type: "object", fields: Schema } & Options<Record<string, unknown>>)
export type Schema = { [name: string]: Field }

function field<T extends Field["type"], O>(type: T, options?: O): NoInfer<O> & { readonly type: T } {
  if (options !== undefined && !record(options)) throw new TypeError("Expected input options")
  return { ...options!, type }
}

/** Declare a pipeline's `inputs` schema. Callers may omit defaulted fields;
 * the pipeline body receives validated values, including literal enum choices. */
export const input = {
  string<const O extends Text = {}>(options?: O) {
    return field("string", options)
  },
  boolean<const O extends Options<boolean> = {}>(options?: O) {
    return field("boolean", options)
  },
  number<const O extends Numeric = {}>(options?: O) {
    return field("number", options)
  },
  integer<const O extends Numeric = {}>(options?: O) {
    return field("integer", options)
  },
  enum<const V extends readonly string[], const O extends Options<NoInfer<V[number]>> = {}>(values: V, options?: O) {
    return { ...field("enum", options), values } as const
  },
  array<const I extends Field, const O extends List<Value<NoInfer<I>, true>> = {}>(items: I, options?: O) {
    return { ...field("array", options), items } as const
  },
  object<const S extends Schema, const O extends Options<Supplied<NoInfer<S>>> = {}>(fields: S, options?: O) {
    return { ...field("object", options), fields } as const
  },
}

// Callers, examples and defaults may supply readonly arrays and omit defaults
// at any depth. The normalized values belong to the invocation and are mutable.
type Value<F, Raw extends boolean> = F extends { type: "enum", values: readonly (infer V)[] } ? V
  : F extends { type: "boolean" } ? boolean
  : F extends { type: "number" | "integer" } ? number
  : F extends { type: "array", items: infer I } ? Raw extends true ? readonly Value<I, true>[] : Value<I, false>[]
  : F extends { type: "object", fields: infer S } ? Raw extends true ? Supplied<S> : Params<S>
  : string
type Values<S, Raw extends boolean> = { -readonly [K in keyof S]: Value<S[K], Raw> }
type Defaulted<S> = { [K in keyof S]: S[K] extends { default: {} } ? K : never }[keyof S]
type Optional<S> = { [K in keyof S]: S[K] extends { optional: true } ? K : never }[keyof S]
type MaybeOptional<S> = { [K in keyof S]: "optional" extends keyof S[K]
  ? true extends S[K]["optional"] ? K : never : never }[keyof S]
type Omissible<T, K extends keyof T> = Omit<T, K> & Partial<Pick<T, K>>
export type Params<S> = Omissible<Values<S, false>, Exclude<MaybeOptional<S>, Defaulted<S>>>
export type Supplied<S> = keyof S extends never ? Record<string, never> : Omissible<Values<S, true>, Defaulted<S> | Optional<S>>
export type Arguments<S> = {} extends Supplied<S> ? [params?: Supplied<S>] : [params: Supplied<S>]

function record(value: unknown): value is Record<string, unknown> {
  if (!value || typeof value !== "object") return false
  const proto = Object.getPrototypeOf(value)
  return proto === Object.prototype || proto === null
}

// Count Unicode code points, not UTF-16 code units. Don't silently turn
// unpaired surrogates into replacement characters across the JSON boundary.
function codePoints(value: string, name: string) {
  if (!/[\ud800-\udfff]/.test(value)) return value.length
  let size = 0
  for (const char of value) {
    const cp = char.codePointAt(0)!
    if (cp >= 0xd800 && cp <= 0xdfff) throw new TypeError(`Invalid Unicode in input "${name}"`)
    size++
  }
  return size
}

const patterns = new WeakMap<Field, RegExp>()
const atom = /^(?:\\[dwDWnrt.\\^$|?*+(){}[\]/]|\[(?:[^\\[\]]|\\[dwDWnrt\\[\]\-])+\]|[^\\^$|?*+(){}[\]])/
const repetition = /^(?:[?+*]|\{(0|[1-9]\d{0,2}|1000)(?:,(0|[1-9]\d{0,2}|1000)?)?\})/

// The portable subset is a sequence of single-character atoms. A variable
// repeat must start in an anchored expression (or be the last token).
// Require a mandatory, disjoint literal immediately after each repeat except
// the last. JS then cannot backtrack over multiple splits of the same text.
export function compilePattern(name: string, pattern: string) {
  const invalid = () => new TypeError(`Invalid or unsupported input pattern for "${name}"`)
  if (typeof pattern !== "string" || !pattern || pattern.length > 256 || /[^\x20-\x7e]/.test(pattern)) throw invalid()
  function compile(source: string) {
    try {
      return new RegExp(source, "u")
    } catch {
      throw invalid()
    }
  }
  const anchored = pattern.startsWith("^")
  let rest = anchored ? pattern.slice(1) : pattern
  let ambiguous = false
  let width = 0
  while (rest && rest !== "$") {
    const token = atom.exec(rest)?.[0]
    if (!token || token === "[^]") throw invalid()
    rest = rest.slice(token.length)
    const repeat = repetition.exec(rest)
    width += Number(repeat?.[2] ?? repeat?.[1] ?? 1)
    if (width > 1024) throw invalid()
    if (!repeat) continue
    rest = rest.slice(repeat[0].length)
    if (repeat[1] && !repeat[0].includes(",")) continue // fixed width
    if (ambiguous || (!anchored && rest)) throw invalid()
    const separator = /^(?:\\([.\\^$|?*+(){}[\]/])|([^\\.^$|?*+(){}[\]]))(?![?*]|\{0)/.exec(rest)
    ambiguous = !separator || compile(token).test(separator[1] ?? separator[2])
  }
  return compile(pattern)
}

function bounds(min: number | undefined, max: number | undefined, valid: (n: number) => boolean) {
  return (min === undefined || valid(min)) && (max === undefined || valid(max)) &&
    (min === undefined || max === undefined || min <= max)
}

function count(n: number) {
  return Number.isSafeInteger(n) && n >= 0
}

const common = ["type", "optional", "label", "description", "placeholder", "default", "example"]
const options = {
  string: ["minLength", "maxLength", "multiline", "pattern"],
  number: ["min", "max"], integer: ["min", "max"], boolean: [],
  enum: ["values"], array: ["items", "minItems", "maxItems"], object: ["fields"],
}

// Snapshot the entire declaration, including composite defaults/examples.
// Count occurrences, not identities: shared or cyclic schemas must not expand
// without bound when the descriptor is serialized.
export function schema(inputs: Schema): Schema {
  let remaining = 1024
  const budget = { visits: maxVisits, chars: 1 << 20 }
  function text(value: string, name: string) {
    if (typeof value !== "string" || (budget.chars -= codePoints(value, name)) < 0) {
      throw new TypeError(`Invalid or oversized input definition for "${name}"`)
    }
  }
  function fields(raw: Schema, prefix: string, depth: number): Schema {
    if (!record(raw)) throw new TypeError(`Expected an inputs object at "${prefix}"`)
    return Object.freeze(Object.fromEntries(Object.entries(raw).map(([key, value]) => {
      const name = prefix + key
      text(key, name)
      if (!key.trim() || key.length > 256) throw new TypeError(`Invalid input name "${name}"`)
      return [key, read(name, value, depth)]
    })))
  }
  function read(name: string, value: Field, depth: number): Field {
    const invalid = () => new TypeError(`Invalid input definition for "${name}"`)
    if (depth > 16 || --remaining < 0) throw new RangeError(`Input schema too large at "${name}"`)
    if (!record(value)) throw invalid()
    const f = { ...value }
    if (f.optional !== undefined && typeof f.optional !== "boolean") throw invalid()
    for (const hint of [f.description, f.label, f.placeholder]) {
      if (hint !== undefined) text(hint, name)
    }
    switch (f.type) {
      case "enum": {
        if (!Array.isArray(f.values) || !f.values.length || f.values.length > 1024) throw invalid()
        const values = [...f.values]
        for (const value of values) text(value, name)
        if (new Set(values).size !== values.length) throw invalid()
        f.values = Object.freeze(values)
        break
      }
      case "integer":
      case "number":
        if (!bounds(f.min, f.max, f.type === "integer" ? Number.isSafeInteger : Number.isFinite)) throw invalid()
        break
      case "string":
        if (!bounds(f.minLength, f.maxLength, count) || (f.multiline !== undefined && typeof f.multiline !== "boolean")) throw invalid()
        if (f.pattern !== undefined) patterns.set(f, compilePattern(name, f.pattern))
        break
      case "array":
        if (!bounds(f.minItems, f.maxItems, count)) throw invalid()
        f.items = read(`${name}[]`, f.items, depth + 1)
        break
      case "object":
        f.fields = fields(f.fields, name + ".", depth + 1)
        break
      case "boolean": break
      default: throw invalid()
    }
    const allowed: string[] = options[f.type]
    if (Object.keys(f).some(key => !common.includes(key) && !allowed.includes(key))) throw invalid()
    for (const key of ["default", "example"] as const) {
      if (f[key] !== undefined) f[key] = checked(name, f, f[key], budget, true) as typeof f[typeof key]
    }
    return Object.freeze(f)
  }
  return fields(inputs, "", 1)
}

// Bound work and the output size even when many array elements inherit
// large defaults. Count schema visits and Unicode characters on both hosts.
const maxVisits = 100_000
type Budget = { visits: number, chars: number }

function range(name: string, n: number, min?: number, max?: number, unit = "") {
  if (min !== undefined && n < min) throw new RangeError(`Input "${name}" must be at least ${min}${unit}`)
  if (max !== undefined && n > max) throw new RangeError(`Input "${name}" must be at most ${max}${unit}`)
}

function checked(name: string, f: Field, value: unknown, budget: Budget, freeze: boolean): unknown {
  switch (f.type) {
    case "object": {
      if (!record(value)) throw new TypeError(`Input "${name}" must be an object`)
      const result = object(f.fields, value, name + ".", budget, freeze)
      return freeze ? Object.freeze(result) : result
    }
    case "array": {
      if (!Array.isArray(value)) throw new TypeError(`Input "${name}" must be an array`)
      range(name, value.length, f.minItems, f.maxItems, " items")
      if ((budget.visits -= value.length) < 0) throw new RangeError(`Input too large at "${name}"`)
      const result = []
      for (let i = 0; i < value.length; i++) result.push(checked(`${name}[${i}]`, f.items, value[i], budget, freeze))
      return freeze ? Object.freeze(result) : result
    }
    case "enum":
    case "string": {
      if (typeof value !== "string") throw new TypeError(`Input "${name}" must be a string`)
      const size = codePoints(value, name)
      if ((budget.chars -= size) < 0) throw new RangeError(`Input too large at "${name}"`)
      if (f.type === "enum") {
        if (!f.values.includes(value)) throw new TypeError(`Input "${name}" must be one of ${f.values.join(", ")}`)
      } else {
        range(name, size, f.minLength, f.maxLength, " characters")
        if (f.pattern !== undefined && !patterns.get(f)!.test(value)) throw new TypeError(`Input "${name}" must match ${f.pattern}`)
      }
      break
    }
    case "integer":
    case "number":
      if (typeof value !== "number" || !Number.isFinite(value)) throw new TypeError(`Input "${name}" must be a finite number`)
      if (f.type === "integer" && !Number.isSafeInteger(value)) throw new TypeError(`Input "${name}" must be a safe integer`)
      range(name, value, f.min, f.max)
      break
    case "boolean":
      if (typeof value !== "boolean") throw new TypeError(`Input "${name}" must be a boolean`)
  }
  return value
}

function object(fields: Schema, raw: Record<string, unknown>, prefix: string, budget: Budget, freeze: boolean) {
  for (const name of Object.keys(raw)) {
    if (!Object.prototype.hasOwnProperty.call(fields, name)) throw new TypeError(`Unknown input "${prefix}${name}"`)
  }
  const result: [string, unknown][] = []
  const entries = Object.entries(fields)
  if ((budget.visits -= entries.length) < 0) throw new RangeError(`Input too large at "${prefix}"`)
  for (const [name, field] of entries) {
    let value = Object.prototype.hasOwnProperty.call(raw, name) ? raw[name] : undefined
    if (value === undefined) {
      if (field.default === undefined && !field.optional) throw new TypeError(`Missing required input "${prefix}${name}"`)
      // Keep declarations as written. Expand defaults only for a real call.
      if (freeze || field.default === undefined) continue
      value = field.default
    }
    if ((budget.chars -= codePoints(name, name)) < 0) throw new RangeError(`Input too large at "${prefix}${name}"`)
    result.push([name, checked(prefix + name, field, value, budget, freeze)])
  }
  return Object.fromEntries(result)
}

export function validate(fields: Schema, raw: unknown = {}) {
  if (!record(raw)) throw new TypeError("Expected a pipeline input object")
  return object(fields, raw, "", { visits: maxVisits, chars: 16 << 20 }, false)
}
