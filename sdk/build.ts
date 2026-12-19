import { snapshot as capture, exec as command, type Artifact, type Build } from "../internal/orchestration/build.ts"
import { workspace as scoped, type WorkspaceExec, type WorkspaceSnapshot } from "../internal/orchestration/workspace.ts"
import type { FileBindings } from "../internal/orchestration/bindings.ts"
import type { Handler } from "./index.ts"
import { handler } from "./runtime.ts"

export type { Artifact }
export type { Workspace, WorkspaceExec, WorkspaceOptions, WorkspaceSnapshot } from "../internal/orchestration/workspace.ts"
export type ExecInput = Omit<Build, "input" | "outputs" | "recovery" | "retry" | "timeout" | "queueTimeout" | "environment" | keyof FileBindings> & {
  input?: Artifact
  outputs?: Build["outputs"]
}

/** Capture the `--source` tree in the artifact store. Pass the same task to multiple commands to share it. */
export const snapshot = Object.assign(capture, { [handler]: "snapshot" } as Handler<void, Artifact>)
/** Run an argv command on an authorized agent. Specify `outputs` to collect a tree artifact. */
export const exec = Object.assign(command, { [handler]: "exec" } as Handler<ExecInput, Artifact | void>)

/** Run operations in a private, mutable directory on one agent. Mock `workspace.exec` and `workspace.snapshot` in tests. */
export const workspace = Object.assign(scoped, {
  exec: { [handler]: "workspace.exec" } as Handler<WorkspaceExec, void>,
  snapshot: { [handler]: "workspace.snapshot" } as Handler<WorkspaceSnapshot, Artifact>,
})
