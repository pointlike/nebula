import type { Detail, Run, Step } from "./model"

export type Rerun = {
  source: string; root: string; mode: "all" | "failed" | "selected"; steps?: number[]; only?: boolean
}
export type RerunDraft = { mode: "failed" } | { mode: "selected"; step?: number }
export type RerunRequest = { source: string } & (
  { mode: "all" | "failed" } | { mode: "selected"; steps: number[]; only?: boolean }
)
export type Decision = { id: number; name: string; action: "run" | "reuse" | "skip"; reason: string }
export type RerunPlan = Rerun & { decisions: Decision[] }

// The feed can announce completion before the final trace (including its
// diagnostic flag) arrives. An interrupted run is still resumable.
export function canRerun(run: Run, detail: Detail, admin: boolean, launchable: boolean) {
  return admin && launchable && run.version > 0 && !!run.project && !!run.pipeline && !!run.revision &&
    run.source !== "child" && !detail.rerun?.only && run.status === detail.status &&
    ["passed", "failed", "canceled"].includes(run.status)
}

export function selectableStep(node: Step) {
  return node.kind === "step" && !!(node.attempts || node.reusedFrom)
}

export function selectiveRequest(source: string, draft: RerunDraft, selected: ReadonlySet<number>, downstream: boolean): RerunRequest | undefined {
  if (draft.mode === "failed") return { source, mode: "failed" }
  if (!selected.size) return
  const steps = Array.from(selected).sort((a, b) => a - b)
  return { source, mode: "selected", steps, ...(!downstream && { only: true }) }
}

export function impact(decisions: Decision[]) {
  const counts = { run: 0, reuse: 0, skip: 0 }
  for (const decision of decisions) counts[decision.action]++
  return counts
}

export function attemptLabel(rerun?: Rerun) {
  if (!rerun) return "Original"
  if (rerun.only) return "Isolated diagnostic"
  return { all: "All steps", failed: "Failed steps", selected: "Selected steps" }[rerun.mode]
}
