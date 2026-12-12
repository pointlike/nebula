import type { EnvironmentSpec, LocalEnvironment } from "../internal/orchestration/environment.ts"
import type { Reference } from "./index.ts"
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
  /** Stable across physical attempts of the same invocation in this run. */
  readonly idempotencyKey: string
}
type Fixture<A extends unknown[], O> = O | Error | ((...args: [...A, info: AttemptInfo]) => O | PromiseLike<O>)

export type Override = {
  readonly handler: string
  /** The index is the zero-based dispatch position in this handler's call history. */
  readonly run: (args: unknown[], info: AttemptInfo, index?: number) => unknown
}

export function nameOf(target: Target) {
  const name = typeof target === "string" ? target : target?.[handler]
  if (typeof name !== "string" || !name.trim()) throw new TypeError("Expected a step, snapshot, exec or a handler name")
  return name
}

function runFixture(fixture: unknown, args: unknown[], info: AttemptInfo) {
  if (fixture instanceof Error) throw fixture
  return typeof fixture === "function" ? fixture(...args, info) : fixture
}

/** Replace a registered handler with a function, a JSON fixture or a failure. */
export function mock<A extends unknown[], O>(target: Reference<A, O>, fixture: NoInfer<Fixture<A, O>>): Override
export function mock<I, O>(target: string, fixture: Fixture<[I], O>): Override
export function mock<A extends unknown[], O>(target: string, fixture: (...args: A) => O): Override
export function mock(target: Target, fixture: unknown): Override {
  return { handler: nameOf(target), run: (args, info) => runFixture(fixture, args, info) }
}

type Sequence<F> = [first: F, ...rest: F[]]

/**
 * Use one fixture per physical call in dispatch order, repeating the last.
 * Each simulation starts at the first fixture. Retries and interrupted calls
 * consume entries too. For example, `mockSequence(read, Error("busy"), "ok")`.
 */
export function mockSequence<A extends unknown[], O>(target: Reference<A, O>, ...fixtures: Sequence<NoInfer<Fixture<A, O>>>): Override
export function mockSequence<I, O>(target: string, ...fixtures: Sequence<Fixture<[I], O>>): Override
export function mockSequence(target: string, ...fixtures: Sequence<unknown>): Override
export function mockSequence(target: Target, ...fixtures: unknown[]): Override {
  if (!fixtures.length) throw new TypeError("Expected at least one mock fixture")
  return {
    handler: nameOf(target),
    run(args, info, index = 0) {
      return runFixture(fixtures[Math.min(index, fixtures.length - 1)], args, info)
    },
  }
}

/**
 * Combine mocks or whole sets by handler name. Later entries win, leaving
 * the originals intact: `overrides: mockSet(defaults, mock(read, "custom"))`.
 * Passing a plain array to simulate still rejects duplicate handlers.
 */
export function mockSet(...parts: (Override | readonly Override[])[]): readonly Override[] {
  const mocks = new Map<string, Override>()
  for (const part of parts) {
    if ("handler" in part) mocks.set(part.handler, part)
    else for (const entry of part) mocks.set(entry.handler, entry)
  }
  return Object.freeze([...mocks.values()])
}
