import { defaults, type Draft, type Metrics, type SimulationReport, type Workload } from "../simulation.ts"
import type { Comparison } from "./analysis"

export type Study = { source: string; draft: Draft }
export type Run = Study & { report: SimulationReport; id: number }
export type History = Study & { metrics: Metrics; id: number; durationUs: number }
export type Template = { name: string; description: string; study: Study }
export type Engine = {
  run: (study: Study, finish: (reply: { report: SimulationReport } | { error: string }) => void) => void
  stop: () => void
}

export function scope(w: Workload) {
  return w.pipelines.length === 1 ? w.pipelines[0] : `${w.pipelines.length.toLocaleString()} pipelines`
}

// Only the latest run retains the full report. Never keep a trace in storage.
export function summarize(run: Run): History {
  const { id, source, draft, report } = run
  const { trace, series, agents, steps, pipelines, waiting, warnings, ...metrics } = report.candidate
  return { id, source, draft, durationUs: report.durationUs, metrics }
}

// Always start from the executed candidate, never the open editor. For a
// changing fleet, a count of distinct agents isn't the size of any snapshot.
export function apply(run: Run, change: Pick<Comparison, "kind" | "target">, w: Workload): Study {
  const { draft, source, report } = run
  const { kind, target } = change
  if (kind === "pool") {
    const row = { ...draft.fleet.find(f => f.name === target), name: target }
    if (row.replicas != null) row.replicas++
    else if (w.changes || row.extraReplicas) row.extraReplicas = (row.extraReplicas || 0) + 1
    else row.replicas = (report.candidate.agents?.filter(a => a.pool === target).length || 0) + 1
    return { source, draft: { ...draft, fleet: [...draft.fleet.filter(f => f.name !== target), row] } }
  }
  if (kind === "step") {
    const factor = draft.steps.find(s => s.name === target)?.multiplier ?? 1
    const row = { name: target, multiplier: factor * 4 / 5 }
    if (row.multiplier < .0001) throw Error("This change would take the duration multiplier below 0.0001.")
    return { source, draft: { ...draft, steps: [...draft.steps.filter(s => s.name !== target), row] } }
  }
  if (kind === "sweep") return { source, draft: { ...draft, frequency: Number(target) } }
  throw Error("Unsupported comparison")
}

export function experiments(w: Workload): Template[] {
  const templates: Template[] = []
  function add(name: string, description: string, patch: Partial<Draft>) {
    const draft = { ...defaults(), name, seed: 42, ...patch }
    templates.push({ name, description, study: { source: "history", draft } })
  }
  const expectations = { maxUnfinished: 0, failedRuns: 0, indeterminateRuns: 0 }
  // Start at an actual arrival instead of the often idle window boundary.
  const first = w.firstArrivalUs || 0
  const at = `${first / 1e6}s`
  const remaining = w.to - w.from - first
  const unit = remaining >= 2e6 ? 1e6 : remaining >= 2000 ? 1000 : 1
  const length = Math.min(300e6, Math.max(1, Math.floor(remaining / 2 / unit)) * unit)
  const duration = length === 300e6 ? "5m" : `${length / 1e6}s`
  const agent = w.firstAgent ?? w.agents[0]?.id
  const step = w.longestStep || w.names[0]
  const sensitivity = w.names.length + new Set(w.agents.map(a => a.pool)).size <= 256
  if (agent) add("Agent maintenance", `Drain ${agent} for ${duration} at the first arrival.`, {
    faults: [{ type: "drain", scope: "agent", target: agent, at, duration, value: 1 }], expectations, sensitivity,
  })
  add("Traffic increase", "Double arrivals and compare demand from 1× to 3×.", {
    frequency: 2, sweep: "1, 1.5, 2, 2.5, 3", expectations,
  })
  if (sensitivity && (w.agents.length || step)) add("Capacity planning", "Measure the effect of an extra agent in each pool and faster steps.", {
    sensitivity, expectations,
  })
  if (agent) add("Agent failure", `Crash ${agent} at the first arrival and check recovery.`, {
    faults: [{ type: "crash", scope: "agent", target: agent, at, duration, value: 1 }],
    expectations, nMinusOne: w.agents.length <= 256,
  })
  if (step) {
    add("Performance optimization", `Reduce ${step} duration by 20%.`, {
      steps: [{ name: step, multiplier: .8 }], sensitivity,
    })
    add("Reliability", `Give ${step} a 25% chance of failure across 20 seeded trials.`, {
      iterations: 20, faults: [{ type: "failure", scope: "step", target: step, at, duration: "", value: .25 }], expectations,
    })
  }
  add("Custom scenario", "Start with recorded traffic and capacity.", {})
  return templates
}
