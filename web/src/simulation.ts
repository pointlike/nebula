import type { Resources } from "./model"

type Agent = {
  id: string; pool: string; os: string; arch: string; labels: string[]; handlers: string[]
  capacity: Resources; reserved: Resources; maxConcurrent: number
  container?: boolean; network?: boolean; containerOnly?: boolean
}
export type Workload = {
  from: number; to: number; runs: number; steps: number; agents: Agent[]; pipelines: string[]; names: string[]
  warnings: string[]; rejected: number; changes?: number; firstArrivalUs?: number; firstAgent?: string; longestStep?: string
}
export type Metrics = {
  arrivals: number; completed: number; passed: number; failed: number; indeterminate: number; unfinished: number
  attempts: number; retries: number; recoveries: number; preemptions: number; throughput: number
  p50Us: number; p95Us: number; p99Us: number; queueUs: number; wastedUs: number
  maxBacklog: number; backlog: number; blocked: number; growingQueue?: boolean
  serviceRecoveryUs?: number; workloadRecoveryUs?: number; recoveryUs?: number; unrecovered?: boolean
}
export type Point = { atUs: number; running: number; queued: number }
export type TraceEvent = Point & {
  type: string; run?: number; pipeline?: string; step?: string; invocation?: number; agent?: string; detail?: string
}
export type Result = Metrics & {
  agents?: { id: string; pool: string; attempts: number; busyUs: number; utilization: number }[]
  steps?: { name: string; attempts: number; executionUs: number; queueUs: number; criticalUs: number }[]
  pipelines?: { pipeline: string; arrivals: number; completed: number; failed: number; p95Us: number }[]
  waiting?: Record<string, number>; series?: (Point & { completed: number })[]
  trace?: TraceEvent[]; truncated?: boolean; warnings?: string[]
}
export type SimulationReport = {
  name?: string; durationUs: number; seed: number; observed?: Metrics; baseline: Metrics; candidate: Result
  calibration?: { metric: string; actual: number; simulated: number; errorPct?: number }[]
  comparisons?: (Metrics & { kind: string; target: string; stalled?: string[] })[]
  distribution?: {
    iterations: number; passRate: number; indeterminateRisk: number; p50RecoveryUs: number
    p95RecoveryUs: number; p99RecoveryUs: number; p95Backlog: number
  }
  violations?: string[]; warnings?: string[]; findings?: string[]
}

export const faultTargets = {
  disconnect: ["agent", "pool"], drain: ["agent", "pool"], crash: ["agent", "pool"],
  failure: ["step"], timeout: ["step"], latency: ["step", "storage"], outage: ["service"], burst: ["pipeline"],
} as const
export type FaultType = keyof typeof faultTargets
export type Target = typeof faultTargets[FaultType][number]
type Fault = { type: FaultType; at: string; duration: string; scope: Target; target: string; value: number }
type Expectations = {
  p95Duration?: string; maxBacklog?: number; maxUnfinished?: number; indeterminateRuns?: number; failedRuns?: number
  recoveryTime?: string; minThroughput?: number
}
// The editor and saved scenarios hold only overrides, never a workload or report.
export type Draft = {
  name: string; duration: string; frequency: number; transferSpeed: number; seed: number; iterations: number
  workload: { name: string; frequency: number }[]; steps: { name: string; multiplier: number }[]
  fleet: { name: string; replicas?: number; extraReplicas?: number; slots?: number }[]
  agents: { id: string; remove: boolean; slots?: number; cpuMillis?: number }[]
  faults: Fault[]; sweep: string; nMinusOne: boolean; sensitivity: boolean; expectations: Expectations
}
export const defaults = (): Draft => ({
  name: "", duration: "", frequency: 1, transferSpeed: 1, seed: 1, iterations: 1,
  workload: [], steps: [], fleet: [], agents: [], faults: [],
  sweep: "", nMinusOne: false, sensitivity: false, expectations: {},
})

function overrides<T extends { name: string }>(rows: T[], kind: string) {
  const values = Object.fromEntries(rows.map(({ name, ...value }) => [name, value]))
  if (Object.keys(values).length !== rows.length) throw new Error(`Use only one override per ${kind}.`)
  return values
}

// Translate editor rows to the Go Scenario wire format at submission time.
export function scenario(d: Draft, w: Workload) {
  if (!Number.isSafeInteger(d.seed)) throw new Error("Enter a whole number for the seed within JavaScript’s safe integer range.")
  if (!Number.isInteger(d.iterations) || d.iterations < 1 || d.iterations > 100) throw new Error("Use 1 to 100 iterations.")
  const sweep = d.sweep.trim() ? d.sweep.trim().split(/[\s,]+/).map(Number) : []
  if (sweep.length > 24 || sweep.some(v => !(v >= 0.0001 && v <= 10000))) {
    throw new Error("Enter up to 24 positive traffic multipliers, for example 1, 1.5, 2.")
  }
  const remove = d.agents.map(a => a.id)
  if (new Set(remove).size !== remove.length) throw new Error("Use only one override per agent.")
  const agents = d.agents.length ? new Map(w.agents.map(row => [row.id, row])) : undefined
  const add = d.agents.filter(a => !a.remove).map(a => {
    const agent = agents?.get(a.id)
    if (!agent) throw new Error(`Agent ${a.id} is missing from this workload.`)
    return {
      ...agent, id: `${a.id}~replacement`, maxConcurrent: a.slots ?? agent.maxConcurrent,
      capacity: { ...agent.capacity, cpuMillis: a.cpuMillis ?? agent.capacity.cpuMillis },
    }
  })
  const faults = d.faults.map(({ type, at, duration, scope, target, value }) => ({
    type, at: at.trim(), duration: duration.trim() || undefined, [scope]: target,
    probability: type === "failure" || type === "timeout" ? value : undefined,
    multiplier: type === "latency" || type === "burst" ? value : undefined,
  }))
  return {
    name: d.name.trim(), duration: d.duration.trim() || undefined, seed: d.seed, iterations: d.iterations,
    frequency: d.frequency, transferSpeed: d.transferSpeed, workload: overrides(d.workload, "pipeline"),
    fleet: overrides(d.fleet, "pool"), remove, add, steps: overrides(d.steps, "step"),
    faults, sweep, nMinusOne: d.nMinusOne, sensitivity: d.sensitivity, expectations: d.expectations,
  }
}
