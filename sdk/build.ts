import { snapshot as capture, exec as command, type Artifact, type Build } from "../internal/orchestration/build.ts"
import { __nebulaWorkspace as scoped, type WorkspaceExec, type WorkspaceSnapshot } from "../internal/orchestration/workspace.ts"
import type { Handler } from "./index.ts"
import { handler } from "./runtime.ts"

export type { Artifact }
export type { Workspace, WorkspaceExec, WorkspaceOptions, WorkspaceSnapshot } from "../internal/orchestration/workspace.ts"
export type ExecInput = Omit<Build, "input" | "outputs" | "recovery" | "environment"> & {
  input?: Artifact
  outputs?: Build["outputs"]
}

export const snapshot = Object.assign(capture, { [handler]: "source" } as Handler<void, Artifact>)
export const exec = Object.assign(command, { [handler]: "exec" } as Handler<ExecInput, Artifact | void>)

// Test references for the two operations, independent of any live scope.
export const workspace = Object.assign(scoped, {
  exec: { [handler]: "workspace.exec" } as Handler<WorkspaceExec, void>,
  snapshot: { [handler]: "workspace.snapshot" } as Handler<WorkspaceSnapshot, Artifact>,
})
