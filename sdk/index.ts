import { step as define, type Args, type Inputs, type Task } from "../internal/orchestration/sdk.ts"
import { handler } from "./runtime.ts"

export { pipeline, all, type Task } from "../internal/orchestration/sdk.ts"
// Compatibility exports. New pipelines import build operations from @nebula/sdk/build.
export { snapshot as source, exec, type Artifact, type ExecInput } from "./build.ts"

// The registry name identifies a handler, even for separately declared
// references to the same step. Keep its input/output types for test doubles.
declare const signature: unique symbol
export type Reference<A extends unknown[], O> = {
  readonly [handler]: string
  readonly [signature]?: [A, O]
}
export type Handler<I, O> = Reference<Args<I>, O>
type Step<A extends unknown[], O> = Reference<A, O> & ((...args: Inputs<A>) => Task<O>)
type Signature = (...args: never[]) => unknown

// Each handler has one wire shape. An optional or rest parameter would
// also make the position of invocation metadata in mocks ambiguous.
type FixedName<A extends unknown[]> = number extends A["length"] ? never : A extends Required<A> ? string : never

export function step(name: string): Step<[], void>
export function step<F extends Signature>(name: FixedName<Parameters<F>>): Step<Parameters<F>, Awaited<ReturnType<F>>>
export function step<I>(name: [I] extends [Signature] ? never : string): Step<Args<I>, void>
export function step<I, O>(name: string): Step<Args<I>, O>
export function step(name: string) {
  return Object.assign(define(name), { [handler]: name })
}
