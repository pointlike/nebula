import type { Run } from "./model"
import { runNote } from "./RunPhase"

export type RunLabel = { source?: Run["source"]; signal?: string; passed?: number; failed?: number; failedStep?: string }

const steps = (n: number) => `${n} step${n === 1 ? "" : "s"}`

export function failureNote(info?: RunLabel) {
  if (info?.failedStep) return `${info.failedStep} failed`
  return info?.failed ? `${steps(info.failed)} failed` : "Run failed"
}

export function runActivity(run: Run, info?: RunLabel) {
  if (run.canceling) return "Cancel requested"
  if (run.executing && !run.queued) return `${steps(run.executing)} executing`
  if (run.reason === "signal" && info?.signal) return `Awaiting “${info.signal}”`
  if (run.status === "failed") return run.version ? failureNote(info) : "Launch failed"
  if (run.status === "passed") return info?.passed ? `${steps(info.passed)} passed` : "Completed"
  if (run.status === "canceled") return "Run canceled"
  if (run.status === "interrupted") return "Heartbeat lost"
  return runNote(run) || "—"
}
