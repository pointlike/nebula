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
type Fixture<A extends unknown[], O, I = AttemptInfo> = O | Error | ((...args: [...A, info: I]) => O | PromiseLike<O>)

export type StepOverride = {
  readonly handler: string
  /** The index is the zero-based dispatch position in this handler's call history. */
  readonly run: (args: unknown[], info: AttemptInfo, index?: number) => unknown
}

export type ChildOverride = {
  readonly pipeline: Function
  readonly run: (args: unknown[], info: ChildInfo) => unknown
}

export type Override = StepOverride | ChildOverride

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

/** Replace a registered handler with a function, a JSON fixture or a failure. */
export function mock<A extends unknown[], O>(target: Reference<A, O>, fixture: NoInfer<Fixture<A, O>>): StepOverride
export function mock<I, O>(target: string, fixture: Fixture<[I], O>): StepOverride
export function mock<A extends unknown[], O>(target: string, fixture: (...args: A) => O): StepOverride
export function mock(target: Target, fixture: unknown): StepOverride {
  return { handler: nameOf(target), run: (args, info) => runFixture(fixture, args, info) }
}

/** Replace child runs of this pipeline with a value, failure or function of
 * the resolved arguments and ChildInfo. Inline calls still execute the body. */
export function mockChild<A extends unknown[], O>(
  pipeline: Pipeline<A, O>, fixture: NoInfer<Fixture<A, O, ChildInfo>>,
): ChildOverride {
  const { inputs } = pipelineMetadata(pipeline)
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
export function mockSequence<A extends unknown[], O>(target: Reference<A, O>, ...fixtures: Sequence<NoInfer<Fixture<A, O>>>): StepOverride
export function mockSequence<I, O>(target: string, ...fixtures: Sequence<Fixture<[I], O>>): StepOverride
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
 * Combine mocks or whole sets by handler name or pipeline identity. Later entries win, leaving
 * the originals intact: `overrides: mockSet(defaults, mock(read, "custom"))`.
 * Passing a plain array to simulate still rejects duplicate handlers.
 */
export function mockSet(...parts: (Override | readonly Override[])[]): readonly Override[] {
  const mocks = new Map<string | Function, Override>()
  for (const entry of parts.flat()) {
    mocks.set("pipeline" in entry ? entry.pipeline : entry.handler, entry)
  }
  return Object.freeze([...mocks.values()])
}
