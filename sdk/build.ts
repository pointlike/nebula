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

export type SnapshotFunction = typeof capture & Handler<string, Artifact>
export type ExecFunction = typeof command & Handler<ExecInput, Artifact | void>
export type WorkspaceFunction = typeof scoped & {
  exec: Handler<WorkspaceExec, void>
  snapshot: Handler<WorkspaceSnapshot, Artifact>
}

/** Capture a directory relative to `--allow-read DIR`. Use slash-separated paths or "." for the whole root.
 * Pass the same task to multiple commands to share it. */
export const snapshot: SnapshotFunction = Object.assign(capture, { [handler]: "snapshot" })
/** Run an argv command on an authorized agent. Specify `outputs` to collect a tree artifact. */
export const exec: ExecFunction = Object.assign(command, { [handler]: "exec" })

/** Run operations in a private, mutable directory on one agent. Mock `workspace.exec` and `workspace.snapshot` in tests. */
export const workspace: WorkspaceFunction = Object.assign(scoped, {
  exec: { [handler]: "workspace.exec" },
  snapshot: { [handler]: "workspace.snapshot" },
})
