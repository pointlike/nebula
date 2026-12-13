import { AssertionError } from "node:assert"
import { getCallSites, inspect, isDeepStrictEqual } from "node:util"
import type { Pipeline, Reference } from "./index.ts"
import type { Call, ChildRun, Invocation, SimulationResult } from "./testing.ts"
import { nameOf, pipelineMetadata, type Info, type Target } from "./testing-mocks.ts"

function clip(text: string, limit = 240) {
  return text.length > limit ? text.slice(0, limit) + "…" : text
}

// Only walk the stack when an assertion fails. Keep the location even in
// runners that print just error.message rather than the AssertionError stack.
function location() {
  const [here, ...frames] = getCallSites(5)
  const caller = frames.find(site => site.scriptId !== here.scriptId)
  return caller ? `\nAt ${caller.scriptName.slice(-320)}:${caller.lineNumber}:${caller.columnNumber}` : ""
}

function describe({ id, name }: Info) {
  return `#${id} "${clip(name)}"`
}

function preview<T>(items: readonly T[], format: (item: T) => string) {
  if (!items.length) return "none"
  const first = items.slice(0, 6).map(format)
  if (items.length > first.length) first.push(`… ${items.length - first.length} more`)
  return first.join(", ")
}

const missing = Symbol("missing")

function show(value: unknown): string {
  if (value === missing) return "<missing>"
  // inspect limits strings and arrays but not the number of object keys.
  if (object(value) && !Array.isArray(value)) {
    const keys = Object.keys(value)
    const source = value
    if (keys.length > 6) value = Object.fromEntries([...keys.slice(0, 6).map(k => [k, source[k]]), ["…", keys.length - 6]])
  }
  return clip(inspect(value, { depth: 0, maxArrayLength: 6, maxStringLength: 160, customInspect: false }))
}

function failure(error: unknown) {
  return error instanceof Error ? clip(`${error.name}: ${error.message}`) : show(error)
}

function object(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null
}

// Descend only into the first unequal branch. The args tuple, including
// single-array inputs, is the root. Keep the full values on AssertionError.
function difference(expected: unknown, actual: unknown, path = "args", depth = 0): string {
  if (depth < 32 && object(expected) && object(actual) && Array.isArray(expected) === Array.isArray(actual)) {
    const key = Object.keys(expected).find(k => !Object.hasOwn(actual, k) || !isDeepStrictEqual(expected[k], actual[k]))
      ?? Object.keys(actual).find(k => !Object.hasOwn(expected, k))
    if (key !== undefined) {
      const property = Array.isArray(expected) ? `[${key}]`
        : /^[a-zA-Z_$][\w$]*$/.test(key) ? `.${key}` : `[${JSON.stringify(key)}]`
      return difference(Object.hasOwn(expected, key) ? expected[key] : missing,
        Object.hasOwn(actual, key) ? actual[key] : missing, path + clip(property, 80), depth + 1)
    }
  }
  if (typeof expected === "string" && typeof actual === "string" && Math.max(expected.length, actual.length) > 160) {
    let offset = 0
    while (offset < expected.length && expected[offset] === actual[offset]) offset++
    if (offset > 100) {
      const context = (text: string) => show("…" + text.slice(offset - 40, offset + 80))
      return `First difference at ${path} (string offset ${offset}).\nExpected: ${context(expected)}\nReceived: ${context(actual)}`
    }
  }
  return `First difference at ${path}.\nExpected: ${show(expected)}\nReceived: ${show(actual)}`
}

/**
 * Assert a physical call count or the exact argument tuples in dispatch
 * order, including retries. For example, `assertCalls(result, send, [["v1", 2]])`.
 */
export function assertCalls<A extends unknown[]>(
  result: SimulationResult, target: Reference<A, unknown> | string, expected: number | readonly Readonly<NoInfer<A>>[],
) {
  const name = nameOf(target)
  checkCalls(result, name, result.calls(name), expected, assertCalls)
}

/** Check the count or resolved argument tuples of direct child runs in dispatch order. */
export function assertChildRuns<A extends unknown[], O>(
  result: SimulationResult, pipeline: Pipeline<A, O>, expected: number | readonly Readonly<NoInfer<A>>[],
) {
  checkCalls(result, pipelineMetadata(pipeline).name, result.calls(pipeline), expected, assertChildRuns)
}

type Recorded = Call<unknown, unknown, unknown[]> | ChildRun<unknown[], unknown>

function details(call: Recorded) {
  const label = "runId" in call ? `run ${call.runId}` : `attempt ${call.attempt}`
  return `${label} at ${call.elapsedMs}ms`
}

function checkCalls(
  result: SimulationResult, name: string, calls: readonly Recorded[],
  expected: number | readonly (readonly unknown[])[], assertion: typeof assertCalls | typeof assertChildRuns,
) {
  const child = assertion === assertChildRuns
  const noun = child ? "child run" : "call"
  const count = typeof expected === "number" ? expected : expected.length
  let message: string
  if (calls.length === count) {
    if (typeof expected === "number") return
    const index = calls.findIndex((call, i) => !isDeepStrictEqual(call.args, expected[i]))
    if (index < 0) return
    const call = calls[index]
    message = `Unexpected arguments for "${clip(name)}" ${noun} ${index + 1} (${describe(call)}, ${details(call)}, ${call.status}). ` +
      difference(expected[index], call.args)
  } else {
    message = `Expected ${count} ${noun}${count === 1 ? "" : "s"} to "${clip(name)}", received ${calls.length}.`
    if (calls.length) {
      message += "\nCalls: " + preview(calls, call =>
        `${describe(call)} ${details(call)} (${call.status}) ${show(call.args)}` +
        (call.status === "failed" ? `: ${failure(call.error)}` : ""))
    } else {
      const steps = result.trace.filter(row => child
        ? row.kind === "child" && row.name === name : row.kind === "step" && row.handler === name)
      message += "\nTrace: " + preview(steps.length ? steps : result.trace, row => `${describe(row)} (${row.status})`)
    }
  }
  if (result.status === "failed") message += `\nSimulation failed: ${failure(result.error)}`
  throw new AssertionError({
    message: clip(message, 2048) + location(), actual: typeof expected === "number" ? calls.length : calls.map(call => call.args),
    expected, operator: assertion.name, stackStartFn: assertion,
  })
}

type Endpoint<A extends unknown[]> = Target | Info | Pipeline<A, unknown>

function selector<A extends unknown[]>(target: Endpoint<A>) {
  if (typeof target === "object" && "id" in target) {
    return { label: describe(target), matches: (row: Invocation) => row.id === target.id && row.name === target.name }
  }
  if (typeof target === "function" && "__nebulaMetadata" in target) {
    const { name } = pipelineMetadata(target)
    return { label: `pipeline "${clip(name)}"`, matches: (row: Invocation) => row.kind === "pipeline" && row.name === name }
  }
  const name = nameOf(target)
  return {
    label: `"${clip(name)}"`,
    matches: (row: Invocation) => typeof target === "string" ? row.name === name : row.kind === "step" && row.handler === name,
  }
}

/**
 * Assert at least one direct dependency, optionally restricted to data or
 * control. Use a step reference for a handler, a pipeline for inline calls
 * by name, a string for any invocation name, or a call/trace row for a specific ID.
 * `assertDependsOn(result, publish, compile, "data")` checks publish's inputs.
 */
export function assertDependsOn<A extends unknown[], B extends unknown[]>(
  result: SimulationResult, consumer: Endpoint<A>, prerequisite: Endpoint<B>, kind?: "data" | "control",
) {
  const to = selector(consumer), from = selector(prerequisite)
  const rows = result.trace.filter(to.matches)
  const lookup = (id: number) => result.trace[id - 1]
  const matches = (id: number) => from.matches(lookup(id))
  if (rows.some(row => kind ? row[kind].some(matches) : row.data.some(matches) || row.control.some(matches))) return

  const edge = (id: number) => describe(lookup(id))
  const expected = `${to.label} to depend on ${from.label} via a direct ${kind ?? "data or control"} edge`
  const actual = rows.length
    ? preview(rows, row => `${describe(row)} data: [${preview(row.data, edge)}] control: [${preview(row.control, edge)}]`)
    : `No matching consumer. Trace: ${preview(result.trace, describe)}`
  throw new AssertionError({
    message: `Expected ${expected}.\nActual: ${clip(actual, 2048)}${location()}`, actual, expected, stackStartFn: assertDependsOn,
  })
}
