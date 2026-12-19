import {
  defineStep as define, extension as defineExtension, type ExtensionOptions, type StepOptions,
} from "../internal/orchestration/durable.ts"
import type { Args, Inputs, Task } from "../internal/orchestration/sdk.ts"
import { handler } from "./runtime.ts"

export { sleep, type Duration, type ExtensionOptions, type RetryOptions, type RetryWhen, type StepOptions } from "../internal/orchestration/durable.ts"
export { all, settled, isStepError, StepError, type Settled, type Task } from "../internal/orchestration/sdk.ts"
export {
  input, type Schema as InputSchema, type Supplied as SuppliedInputs, type Params as InputParams,
} from "../internal/orchestration/inputs.ts"
export { secret, resource, type Secret, type Resource, type FileBindings } from "../internal/orchestration/bindings.ts"
export { environment, type Environment, type EnvironmentOptions, type EnvironmentSpec } from "../internal/orchestration/environment.ts"
export {
  pipeline, child, map, mapSettled,
  type Pipeline, type Resources, type Scheduling, type Requirements, type PipelineOptions, type Priority,
} from "../internal/orchestration/scheduling.ts"

// The registry name identifies a handler, even for separately declared
// references to the same step. Keep its input/output types for test doubles.
declare const signature: unique symbol
export type Reference<A extends unknown[], O> = {
  readonly [handler]: string
  readonly [signature]?: [A, O]
}
export type Handler<I, O> = Reference<Args<I>, O>
/** A callable handler reference. Each argument can be a value or a lazy dependency. */
export type Step<A extends unknown[], O> = Reference<A, O> & ((...args: Inputs<A>) => Task<O>)
type Signature = (...args: never[]) => unknown

// Each handler has one wire shape. An optional or rest parameter would
// also make the position of invocation metadata in mocks ambiguous.
type FixedName<A extends unknown[]> = number extends A["length"] ? never : A extends Required<A> ? string : never

/** Reference a registered handler with no arguments or result. Call it to create a lazy task. */
export function step(name: string, options?: StepOptions): Step<[], void>
/** Declare a handler by its fixed-arity signature, e.g. `step<(a: string, b: number) => string>("format")`. */
export function step<F extends Signature>(name: FixedName<Parameters<F>>, options?: StepOptions<Parameters<F>>): Step<Parameters<F>, Awaited<ReturnType<F>>>
/** Reference a handler that consumes one JSON value and returns no result. */
export function step<I>(name: [I] extends [Signature] ? never : string, options?: StepOptions<Args<I>>): Step<Args<I>, void>
/** Reference a registered handler by input and output types. Use `void` for no input. */
export function step<I, O>(name: string, options?: StepOptions<Args<I>>): Step<Args<I>, O>
export function step(name: string, options?: StepOptions<never[]>) {
  return Object.assign(define(name, options), { [handler]: name })
}

/** Reference a namespaced handler such as `acme.deploy` with one JSON argument.
 * Both decoders run synchronously on demand. The operator supplies the handler. */
export function extension<const I, const O>(name: string, options: ExtensionOptions<I, O>): Step<[input: I], O> {
  return Object.assign(defineExtension(name, options), { [handler]: name })
}
