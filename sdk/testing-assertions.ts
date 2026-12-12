import { AssertionError } from "node:assert"
import { inspect, isDeepStrictEqual } from "node:util"
import type { Pipeline, Reference } from "./index.ts"
import type { Call, ChildRun, Invocation, SimulationResult } from "./testing.ts"
import { nameOf, pipelineMetadata, type Info, type Target } from "./testing-mocks.ts"

function describe({ id, name }: Info) {
  return `#${id} "${name}"`
}

function preview<T>(items: readonly T[], format: (item: T) => string) {
  if (!items.length) return "none"
  const first = items.slice(0, 6).map(format)
  if (items.length > first.length) first.push(`… ${items.length - first.length} more`)
  return first.join(", ")
}

function show(value: unknown) {
  return inspect(value, { depth: 4, maxArrayLength: 10, maxStringLength: 160, customInspect: false })
}

function failure(error: unknown) {
  return error instanceof Error ? `${error.name}: ${error.message}` : show(error)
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
    message = `Unexpected arguments for "${name}" ${noun} ${index + 1} (${describe(call)}, ${details(call)}, ${call.status}).` +
      `\nExpected: ${show(expected[index])}\nReceived: ${show(call.args)}`
  } else {
    message = `Expected ${count} ${noun}${count === 1 ? "" : "s"} to "${name}", received ${calls.length}.`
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
    message, actual: typeof expected === "number" ? calls.length : calls.map(call => call.args),
    expected, operator: "deepStrictEqual", stackStartFn: assertion,
  })
}

type Endpoint = Target | Info

function selector(target: Endpoint) {
  if (typeof target === "object" && "id" in target) {
    return { label: describe(target), matches: (row: Invocation) => row.id === target.id && row.name === target.name }
  }
  const name = nameOf(target)
  return {
    label: `"${name}"`,
    matches: (row: Invocation) => typeof target === "string" ? row.name === name : row.kind === "step" && row.handler === name,
  }
}

/**
 * Assert at least one direct dependency, optionally restricted to data or
 * control. Use a step reference for a handler, a string for an invocation
 * name (including pipelines and joins), or a call/trace row for a specific ID.
 * `assertDependsOn(result, publish, compile, "data")` checks publish's inputs.
 */
export function assertDependsOn(result: SimulationResult, consumer: Endpoint, prerequisite: Endpoint, kind?: "data" | "control") {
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
    message: `Expected ${expected}.\nActual: ${actual}`, actual, expected, stackStartFn: assertDependsOn,
  })
}
