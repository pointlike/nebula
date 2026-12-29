import type { EnvironmentSpec, LocalEnvironment } from "../internal/orchestration/environment.ts"
import type { BindingRequest } from "../internal/orchestration/bindings.ts"
import type { Pipeline, Reference } from "./index.ts"
import { handler } from "./runtime.ts"

export type Target = Reference<unknown[], unknown> | string
export type Info = { readonly id: number, readonly name: string }
export type EnvironmentInfo = {
  /** Image requested by exec or its enclosing workspace, before any substitution. */
  readonly requestedEnvironment: EnvironmentSpec
  /** The requested image, its replacement, or local(). Absent for unconfigured operations. */
  readonly effectiveEnvironment: EnvironmentSpec | LocalEnvironment
}
export type AttemptInfo = Info & (EnvironmentInfo | {
  readonly requestedEnvironment?: never
  readonly effectiveEnvironment?: never
}) & {
  readonly attempt: number
  readonly elapsedMs: number
  /** Requested file bindings, sorted by environment name. No values or paths. */
  readonly bindings?: readonly BindingRequest[]
  /** Stable across physical attempts of the same invocation in this run. */
  readonly idempotencyKey: string
}
export type ChildInfo = Info & {
  /** Stable identity of the separate run, derived from parentRunId and id. */
  readonly runId: string
  readonly parentRunId: string
  /** Dispatch time relative to the start of the parent run. */
  readonly elapsedMs: number
}
export type JSONValue = null | boolean | number | string | readonly JSONValue[] | { readonly [key: string]: JSONValue }
// Broad types also accept functions. Keep the value branch JSON-only in
// those cases so callbacks must match the declared fixture signature.
type FixtureValue<T> = unknown extends T ? JSONValue : object extends T ? T & JSONValue : T
type Response<A extends unknown[], O, I = AttemptInfo> = O | Error | ((...args: [...A, info: I]) => O | PromiseLike<O>)
type StepResponse<A extends unknown[], Wire> = Response<A, FixtureValue<Wire>>

// Child dispatch drops trailing undefined values. Only a fixed tuple has
// an unambiguous metadata slot, unless a schema reserves the input slot.
type FixedArity<A extends unknown[]> = A["length"] extends 0 ? true
  : [A] extends [[infer Last]] ? undefined extends Last ? false : true
  : [A] extends [[unknown, ...infer Rest]] ? FixedArity<Rest> : false
type ChildResponse<A extends unknown[], O, N> =
  | { withArgs: (args: A, info: ChildInfo) => O | PromiseLike<O> }
  | ((unknown extends N ? FixedArity<A> : true) extends true
    ? Response<A, FixtureValue<O>, ChildInfo> : FixtureValue<O> | Error)

/** Give a reusable value or callback the same types it would get inside mock() or mockChild(). */
export type Fixture<T> = T extends Reference<infer A, infer Wire> ? StepResponse<A, Wire>
  : T extends Pipeline<infer A, infer O, infer N> ? ChildResponse<A, O, N> : never

export type StepOverride = {
  readonly handler: string
  /** Restrict a command mock to one display name. */
  readonly name?: string
  /** The index is the zero-based dispatch position in this handler's call history. */
  readonly run: (args: unknown[], info: AttemptInfo, index?: number) => unknown
}

export type ChildOverride = {
  readonly pipeline: Function
  readonly run: (args: unknown[], info: ChildInfo) => unknown
}

export type FixtureStep = {
  readonly handler: string
  readonly replies: readonly (StepOverride["run"] | undefined)[]
  readonly repeat: boolean
}

export type Override = StepOverride | ChildOverride | FixtureStep

export function nameOf(target: Target | Function) {
  const name = typeof target === "string" ? target : target && handler in target && target[handler]
  if (typeof name !== "string" || !name.trim()) throw new TypeError("Expected a step, snapshot, exec or a handler name")
  return name
}

export function pipelineMetadata(target: Function) {
  const metadata = typeof target === "function" && "__nebulaMetadata" in target
    ? target.__nebulaMetadata as { name: string, inputs?: unknown } : undefined
  if (typeof metadata?.name !== "string" || !metadata.name.trim()) throw new TypeError("Expected a pipeline")
  return metadata
}

function runFixture(fixture: unknown, args: unknown[], info: AttemptInfo | ChildInfo) {
  if (fixture instanceof Error) throw fixture
  return typeof fixture === "function" ? fixture(...args, info) : fixture
}

/** Replace a registered handler with a function, a raw JSON response or a failure. */
export function mock<A extends unknown[], Wire>(target: Reference<A, Wire>, fixture: NoInfer<StepResponse<A, Wire>>): StepOverride
export function mock<I, O>(target: string, fixture: Response<[I], O>): StepOverride
export function mock<A extends unknown[], O>(target: string, fixture: (...args: A) => O): StepOverride
export function mock(target: Target, fixture: unknown): StepOverride {
  return { handler: nameOf(target), run: (args, info) => runFixture(fixture, args, info) }
}

/** Replace child runs with a value, failure or callback. Use
 * `{ withArgs: (args, info) => ... }` for optional or rest arguments.
 * Fixed-arity and schema pipelines also accept positional callbacks. */
export function mockChild<A extends unknown[], O, N = unknown>(
  pipeline: Pipeline<A, O, N>, fixture: NoInfer<ChildResponse<A, O, N>>,
): ChildOverride {
  const { inputs } = pipelineMetadata(pipeline)
  if (fixture && typeof fixture === "object" && "withArgs" in fixture && typeof fixture.withArgs === "function") {
    const { withArgs } = fixture
    return { pipeline, run: (args, info) => withArgs(args as A, info) }
  }
  return {
    pipeline,
    run(args, info) {
      // An omitted schema argument still occupies the first fixture parameter.
      return runFixture(fixture, inputs && !args.length ? [undefined] : args, info)
    },
  }
}

type Sequence<F> = [first: F, ...rest: F[]]

/**
 * Use one fixture per physical call in dispatch order, repeating the last.
 * Each simulation starts at the first fixture. Retries and interrupted calls
 * consume entries too. For example, `mockSequence(read, Error("busy"), "ok")`.
 */
export function mockSequence<A extends unknown[], Wire>(target: Reference<A, Wire>, ...fixtures: Sequence<NoInfer<StepResponse<A, Wire>>>): StepOverride
export function mockSequence<I, O>(target: string, ...fixtures: Sequence<Response<[I], O>>): StepOverride
export function mockSequence(target: string, ...fixtures: Sequence<unknown>): StepOverride
export function mockSequence(target: Target, ...fixtures: unknown[]): StepOverride {
  if (!fixtures.length) throw new TypeError("Expected at least one mock fixture")
  return {
    handler: nameOf(target),
    run(args, info, index = 0) {
      return runFixture(fixtures[Math.min(index, fixtures.length - 1)], args, info)
    },
  }
}

/**
 * Combine mocks or whole sets by handler, command name or pipeline identity. Later entries win, leaving
 * the originals intact: `overrides: mockSet(defaults, mock(read, "custom"))`.
 * Passing a plain array to simulate still rejects duplicate handlers.
 */
export function mockSet(...parts: (Override | readonly Override[])[]): readonly Override[] {
  const mocks = new Map<string | Function, Override>()
  for (const entry of parts.flat()) {
    const key = "pipeline" in entry ? entry.pipeline
      : JSON.stringify([entry.handler, "name" in entry ? entry.name : undefined])
    mocks.set(key, entry)
  }
  return Object.freeze([...mocks.values()])
}

// Immutable lookup tables are shared by all runs. Only recorded fixtures
// match an arbitrary display name; ordinary mocks remain handler-specific.
export function mockRegistry(overrides: readonly Override[] = []) {
  const handlers = new Map<string, StepOverride | FixtureStep>()
  const children = new Map<Function, ChildOverride["run"]>()
  let named: Map<string, Map<string, StepOverride>> | undefined
  let recorded: Map<string, FixtureStep> | undefined
  for (const entry of overrides) {
    if ("pipeline" in entry) {
      if (children.has(entry.pipeline)) throw new Error(`Duplicate child mock for "${pipelineMetadata(entry.pipeline).name}"`)
      children.set(entry.pipeline, entry.run)
    } else if ("name" in entry && entry.name !== undefined) {
      named ??= new Map()
      let names = named.get(entry.handler)
      if (!names) named.set(entry.handler, names = new Map())
      if (names.has(entry.name)) throw new Error(`Duplicate mock for "${entry.handler}" (step "${entry.name}")`)
      names.set(entry.name, entry)
    } else {
      if (handlers.has(entry.handler)) throw new Error(`Duplicate mock for "${entry.handler}"`)
      handlers.set(entry.handler, entry)
      if ("replies" in entry) (recorded ??= new Map()).set(entry.handler, entry)
    }
  }
  return {
    children,
    step(handler: string, name: string) {
      return named?.get(handler)?.get(name) ?? recorded?.get(name) ?? handlers.get(handler)
    },
    // At interruption setup a command's display name is not yet known.
    has(handler: string) {
      return handlers.has(handler) || !!named?.has(handler) || !!recorded && (
        handler === "exec" || handler === "workspace.exec" ||
        handler === "workspace.snapshot" && recorded.has("snapshot"))
    },
  }
}
