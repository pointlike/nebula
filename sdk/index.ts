import { step as define, source as snapshot, exec as command, type Artifact, type Build } from "../internal/orchestration/sdk.ts"
import { handler } from "./runtime.ts"

export { pipeline, all, type Artifact, type Task } from "../internal/orchestration/sdk.ts"

// The registry name identifies a handler, even for separately declared
// references to the same step. Keep its input/output types for test doubles.
declare const signature: unique symbol
export type Handler<I, O> = {
  readonly [handler]: string
  readonly [signature]?: [I, O]
}

export function step<I = void, O = void>(name: string) {
  const target: Handler<I, O> = { [handler]: name }
  return Object.assign(define<I, O>(name), target)
}

export type ExecInput = Omit<Build, "input" | "outputs"> & {
  input?: Artifact
  outputs?: Build["outputs"]
}

export const source = Object.assign(snapshot, { [handler]: "source" } as Handler<void, Artifact>)
export const exec = Object.assign(command, { [handler]: "exec" } as Handler<ExecInput, Artifact | void>)
