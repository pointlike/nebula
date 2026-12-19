import type { Field } from "./catalog"
import { compilePattern } from "../../internal/orchestration/inputs.ts"

// Ordinary scalar names stay arg:key. Escape each segment separately so a
// field called "a/b" can coexist with field "b" inside object "a".
export function inputName(parent: string, key: string) {
  return (parent ? `${parent}/` : "arg:") + key.replaceAll("~", "~0").replaceAll("/", "~1")
}

export function initialValue(input: unknown, key: string, field: Field) {
  const values = input as Record<string, unknown> | undefined
  return values && Object.hasOwn(values, key) ? values[key] : field.default
}

// Optional/defaulted properties can be omitted. An array slot always has
// to contain a value, even if its item schema has a default for new rows.
export function required(field: Field, item = false, value?: unknown) {
  if (!item && field.optional) return false
  if (field.type === "string") return value !== "" && field.default === undefined && field.maxLength !== 0
  return item || field.default === undefined
}

export function quantity(count: number, unit: string) {
  return `${count} ${unit}${count === 1 ? "" : "s"}`
}

// Reserve the select's empty value for "unset", even when the schema
// explicitly offers "" (or the escape prefix itself) as a choice.
export function enumValue(value: string) {
  return value === "" || value.startsWith(":") ? ":" + value : value
}

export function parseInput(data: FormData, fields?: Record<string, Field>, form?: HTMLFormElement) {
  function invalid(name: string, message: string): never {
    const control = form?.elements.namedItem(name)
    if (control && control instanceof HTMLElement) {
      // The form already announces the error. A second native validation
      // popover can intercept the next click even after the value is fixed.
      control.setAttribute("aria-invalid", "true")
      control.focus()
      form?.addEventListener("input", () => control.removeAttribute("aria-invalid"), { once: true })
    }
    throw new Error(message)
  }
  if (!fields) {
    try { return JSON.parse(String(data.get("json"))) }
    catch { invalid("json", "Enter valid JSON for the pipeline input.") }
  }

  // Walk the schema, not the submitted keys. Read the controls once even
  // when the form includes a large collection of nested objects.
  const values = new Map(data)
  const patterns = new Map<string, RegExp>()
  function object(fields: Record<string, Field>, parent: string, path: string) {
    const result: Record<string, unknown> = Object.create(null)
    for (const [key, field] of Object.entries(fields)) {
      const value = read(field, inputName(parent, key), path + (field.label || key))
      if (value !== undefined) result[key] = value
    }
    return result
  }

  function read(field: Field, name: string, path: string, item = false): unknown {
    if (field.type === "object" || field.type === "array") {
      if (!item && field.optional && !values.has("include:" + name)) return
      if (field.type === "object") return object(field.fields, name, path + " › ")
      const count = Number(values.get(name))
      if (!Number.isSafeInteger(count) || count < (field.minItems ?? 0)) {
        invalid("add:" + name, `${path}: enter at least ${quantity(field.minItems ?? 0, "item")}.`)
      }
      if (field.maxItems !== undefined && count > field.maxItems) {
        invalid("add:" + name, `${path}: enter at most ${quantity(field.maxItems, "item")}.`)
      }
      return Array.from({ length: count }, (_, i) => read(field.items, `${name}/${i}`, `${path} [${i + 1}]`, true))
    }

    const value = String(values.get(name) ?? "")
    if (field.type === "boolean") {
      if (!item && field.optional && field.default === undefined && !value) return
      return value === "on" || value === "true"
    }
    if (!value) {
      if (required(field, item, values.get(name))) invalid(name, `${path}: enter a value.`)
      if (field.type !== "string" || (!item && field.optional)) return
    }
    if (field.type === "enum") {
      const choice = field.values.find(v => enumValue(v) === value)
      if (choice === undefined) invalid(name, `${path}: choose a value from the list.`)
      return choice
    }
    if (field.type === "string") {
      // The SDK counts Unicode code points and matches substrings, unlike
      // the HTML length and pattern attributes.
      const { minLength: min, maxLength: max } = field
      if (min !== undefined || max !== undefined) {
        let length = 0
        for (const _ of value) length++
        if (min !== undefined && length < min) invalid(name, `${path}: enter at least ${quantity(min, "character")}.`)
        if (max !== undefined && length > max) invalid(name, `${path}: enter at most ${quantity(max, "character")}.`)
      }
      if (field.pattern !== undefined) {
        let pattern = patterns.get(field.pattern)
        if (!pattern) {
          pattern = compilePattern(path, field.pattern)
          patterns.set(field.pattern, pattern)
        }
        if (!pattern.test(value)) invalid(name, `${path}: must match ${field.pattern}.`)
      }
      return value
    }
    const number = Number(value)
    if (!Number.isFinite(number)) invalid(name, `${path}: enter a number.`)
    if (field.type === "integer" && !Number.isSafeInteger(number)) invalid(name, `${path}: enter a safe integer.`)
    if (field.min !== undefined && number < field.min) invalid(name, `${path}: enter at least ${field.min}.`)
    if (field.max !== undefined && number > field.max) invalid(name, `${path}: enter at most ${field.max}.`)
    return number
  }

  return object(fields, "", "")
}
