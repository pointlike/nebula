import { duration } from "../timing.ts"
import type { Metrics, SimulationReport } from "../simulation"

export const measures = {
  p95Us: "P95 duration", maxBacklog: "Peak backlog", completed: "Completed", throughput: "Throughput",
  failed: "Failed", indeterminate: "Indeterminate", unfinished: "Unfinished", passed: "Passed", arrivals: "Arrivals",
  p50Us: "P50 duration", p99Us: "P99 duration", queueUs: "Total queue time", backlog: "Final backlog",
  blocked: "No placement", wastedUs: "Wasted time", attempts: "Attempts", retries: "Retries",
  preemptions: "Preemptions", recoveries: "Recoveries",
}
export type Measure = keyof typeof measures
const percentile = (key: Measure) => key.startsWith("p") && key.endsWith("Us")
export const count = new Intl.NumberFormat(undefined, { maximumSignificantDigits: 6 }).format

// The engine counts failed and indeterminate runs as completions. A lower
// percentile is only a speedup when all the same work passed on both sides.
export function allPassed(m: Metrics) {
  return m.arrivals > 0 && m.completed === m.arrivals && !m.failed && !m.indeterminate && !m.unfinished && !m.blocked
}

export function value(key: Measure, m: Metrics) {
  if (percentile(key) && !m.completed) return "—"
  if (key === "completed") return `${count(m.completed)} / ${count(m.arrivals)}`
  if (key === "throughput") return `${count(m.throughput)}/h`
  return key.endsWith("Us") ? duration(m[key]) : count(m[key])
}

const signed = (n: number) => (n > 0 ? "+" : n < 0 ? "−" : "") + count(Math.abs(n))

export function delta(key: Measure, m: Metrics, ref: Metrics, sameDemand = true) {
  if (percentile(key) && (!m.completed || !ref.completed)) return { text: "—" }
  const diff = m[key] - ref[key]
  if (key === "completed" && m.arrivals !== ref.arrivals) {
    return { text: `${signed(diff)} / ${signed(m.arrivals - ref.arrivals)}` }
  }
  if (!diff) return { text: "No change" }
  const sign = diff > 0 ? "+" : "−"
  const magnitude = key.endsWith("Us") ? duration(Math.abs(diff)) : key === "throughput" && ref.throughput
    ? `${count(Math.abs(100 * diff / ref.throughput))}%` : count(Math.abs(diff))
  const comparable = sameDemand && m.arrivals === ref.arrivals && allPassed(m) && allPassed(ref)
  const lower = percentile(key) || key === "maxBacklog" || key === "backlog" || key === "blocked"
  const outcome = key === "unfinished" || key === "failed" || key === "indeterminate"
  const tone = (lower || outcome) && diff > 0 ? "red" : lower && comparable ? "green" : undefined
  return { text: sign + magnitude, tone }
}

// Calibration always uses the original window. A duration override can make
// the baseline an entirely different replay. Never fill gaps from it.
export function calibrationRows({ observed, calibration }: SimulationReport) {
  if (!observed) return []
  const keys: Measure[] = ["arrivals", "completed", "passed", "failed", "indeterminate", "unfinished",
    "throughput", "p50Us", "p95Us", "p99Us"]
  return keys.map(key => {
    const row = calibration?.find(r => r.metric === key)
    const format = (n: number) => percentile(key) ? duration(n) : count(n)
    return {
      name: key === "throughput" ? "Runs / hour" : measures[key],
      actual: percentile(key) && !observed.completed ? "—" : format(row?.actual ?? observed[key]),
      replay: row ? format(row.simulated) : "—",
      error: row?.errorPct == null ? "—" : `${signed(+row.errorPct.toFixed(2))}%`,
    }
  })
}
