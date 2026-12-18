import type { Step, Times } from "./model"

// All timestamps and durations on the wire are in microseconds.
export function duration(us?: number, ticking = false) {
  if (us == null) return "—"
  if (us <= 0) return "0s"
  if (us < 1000) return `${us}µs`
  if (us < 1e6) return `${+(us / 1000).toFixed(1)}ms`
  // Keep the live counter steady between seconds. Retain fractions on completion.
  if (us < 60e6) return `${ticking ? Math.floor(us / 1e6) : +(us / 1e6).toFixed(2)}s`
  const minutes = Math.floor(us / 60e6), seconds = Math.floor(us / 1e6) % 60
  if (minutes < 60) return `${minutes}m` + (seconds ? ` ${seconds}s` : "")
  return `${Math.floor(minutes / 60)}h` + (minutes % 60 ? ` ${minutes % 60}m` : "")
}

export function elapsed(item: Times, now: number, fallbackEnd?: number) {
  if (!item.startedAt) return "—"
  const end = item.endedAt || fallbackEnd
  if (end) return duration(end - item.startedAt)
  return item.status === "running" || item.status === "waiting" ? duration(now - item.startedAt, true) : "—"
}

export function queuedSince(step: Step, run: Times) {
  if (!step.startedAt && run.status === "running" && (step.status === "ready" || step.status === "dispatched")) {
    return step.queuedAt
  }
}

// A bar describes the interval itself. A received signal was a wait, and a
// failed attempt stays failed while the step waits for its retry deadline.
export function timelineState(step: Step) {
  if (step.kind === "signal" || step.kind === "child" || step.kind === "timer") return step.kind
  const last = step.history?.at(-1)
  return last && last.number === step.attempts ? last.status : step.status
}

export function age(us: number) {
  const seconds = Math.max(0, Math.floor(us / 1e6))
  if (seconds < 60) return `${seconds}s`
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m`
  return seconds < 86400 ? `${Math.floor(seconds / 3600)}h` : `${Math.floor(seconds / 86400)}d`
}
