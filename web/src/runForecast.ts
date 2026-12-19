import type { Estimate, WorkProgress } from "./forecast"
import type { Detail, Run, Step, Times } from "./model"
import { duration } from "./timing.ts"

const active = (item: Times) => !item.endedAt && (item.status === "running" || item.status === "waiting")

// SSE may already have announced a stop or suspension while /api/run is in flight.
export function liveRun(summary: Run, detail: Detail) {
  return active(summary) && active(detail) && !summary.canceling &&
    (summary.reason !== "signal" || detail.reason === "signal")
}

export function estimateFor(run: Detail, node?: Step): Estimate | undefined {
  if (!node) return run.forecast
  if (node.endedAt && node.status !== "waiting") return
  if (node.kind === "signal" || !["running", "waiting", "ready", "dispatched", "pending"].includes(node.status)) return
  return run.forecast?.steps?.[node.id]
}

function target(at: number, us?: number) {
  if (at > 0 && us != null && us > 0 && Number.isFinite(at + us)) return at + us
}

// A signal's deadline bounds the wait, not when it will be satisfied. Even a
// sibling still executing cannot tell us when the whole pipeline will finish.
export function finishTarget(run: Detail, node?: Step) {
  const f = run.forecast, estimate = estimateFor(run, node)
  if (!f || !estimate || !active(run) || run.reason === "signal" || estimate.source === "signal") return
  if (!node && (run.totals?.waiting || f.reason === "signal")) return
  const finish = target(f.at, estimate.remainingUs)
  // A path through a timer or a retry can include work after the next wake.
  // Don't present just the scheduled wake as the run's completion.
  const due = node ? node.deadline : run.wakeAt
  if ((estimate.source === "timer" || estimate.source === "retry") && due && finish && finish <= due) return
  return finish
}

export function startTarget(run: Detail, node?: Step) {
  const f = run.forecast
  if (!f || !active(run) || run.reason === "signal") return
  if (node) return target(f.at, estimateFor(run, node)?.startUs)
  if (run.phase === "queued" || run.queued) return target(f.at, f.queueUs)
}

export function timeLeft(us: number) {
  if (us <= 0) return "Past estimate"
  if (us < 1e6) return "<1s left"
  const seconds = us / 1e6
  const grain = seconds < 10 ? 1 : seconds < 60 ? 5 : seconds < 300 ? 15 : seconds < 3600 ? 60 : 300
  return `~${duration(Math.round(seconds / grain) * grain * 1e6)} left`
}

const clock = new Intl.DateTimeFormat("en-GB", { timeStyle: "short" })
const seconds = new Intl.DateTimeFormat("en-GB", { timeStyle: "medium" })
const day = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" })

export function forecastClock(target: number, at: number) {
  const short = target - at < 60e6
  const grain = short ? 1e6 : 60e6
  const end = new Date(Math.round(target / grain) * grain / 1000)
  const date = end.toDateString() === new Date(at / 1000).toDateString() ? "" : `${day.format(end)} `
  return date + (short ? seconds : clock).format(end)
}

export function workPercent(work?: WorkProgress) {
  if (!work || !(work.total > 0 && work.completed >= 0 && work.completed <= work.total)) return
  if (work.completed === work.total) return "100%"
  if (work.completed > 0 && work.completed < work.total / 100) return "<1%"
  return `${Math.min(99, Math.round(100 * work.completed / work.total))}%`
}

// Measure through the last report, not through the browser's current time.
const rate = new Intl.NumberFormat(undefined, { maximumSignificantDigits: 3 })
export function throughput(work: WorkProgress, startedAt?: number) {
  if (!startedAt || work.at <= startedAt || !work.completed) return
  const perSecond = work.completed * 1e6 / (work.at - startedAt)
  const [scale, interval]: [number, string] = perSecond >= 1 ? [1, "s"] : perSecond >= 1 / 60 ? [60, "min"] : [3600, "h"]
  return `${rate.format(perSecond * scale)} ${work.unit || "units"}/${interval}`
}
