import { snapshot as capture, exec as command, type Artifact, type Build } from "../internal/orchestration/build.ts"
import type { Handler } from "./index.ts"
import { handler } from "./runtime.ts"

export type { Artifact }
export type ExecInput = Omit<Build, "input" | "outputs"> & {
  input?: Artifact
  outputs?: Build["outputs"]
}

export const snapshot = Object.assign(capture, { [handler]: "source" } as Handler<void, Artifact>)
export const exec = Object.assign(command, { [handler]: "exec" } as Handler<ExecInput, Artifact | void>)
