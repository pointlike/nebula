import type { Identity } from "../catalog"
import type { Run } from "../model"
import { duration } from "../timing.ts"
import { change, display, measures } from "./overviewData.ts"
import { change as runChange } from "./runDetails.ts"
import { scope, type Stats, type Window } from "./types.ts"

type Cohort = Stats & {
  revision: string; firstAt: number; lastAt: number; latest: string; latestStatus: string
}
type Median = { count: number; timed: number; p50Us?: number }
type Step = { name: string; baseline?: Median; candidate?: Median }
export type RevisionReport = {
  revisions: { revision: string; lastAt: number; count: number }[]
  baseline?: Cohort; candidate?: Cohort; truncated?: boolean
  steps: Step[]; stepCount: number
}

// Keep a historical scope selectable after it leaves the catalog and feed.
// Prefer a recent run in the requested project when the route has no pipeline.
export function revisionPipelines(query: URLSearchParams, catalog: Identity[], runs: Run[]) {
  const project = query.get("project"), pipeline = query.get("pipeline")
  const choices = new Map<string, Identity>()
  function add(project?: string | null, pipeline?: string | null) {
    if (project && pipeline) choices.set(`${project}/${pipeline}`, { project, pipeline })
  }
  add(project, pipeline)
  for (const r of runs) if (r.revision) add(r.project, r.pipeline)
  for (const item of catalog) add(item.project, item.pipeline)
  const options = [...choices.values()]
  const selected = options.find(r => (!project || r.project === project) && (!pipeline || r.pipeline === pipeline))
  return { selected, options: options.sort((a, b) => scope(a).localeCompare(scope(b))) }
}

export function revisionURL(pipe: Identity | undefined, window: Window, baseRevision: string, candidateRevision: string) {
  if (!pipe || baseRevision && baseRevision === candidateRevision) return ""
  const fields = new URLSearchParams({
    project: pipe.project, pipeline: pipe.pipeline, from: String(window.from), to: String(window.to),
  })
  if (baseRevision) fields.set("baseRevision", baseRevision)
  if (candidateRevision) fields.set("candidateRevision", candidateRevision)
  return "/api/insights/revisions?" + fields
}

const metrics = ["success", "firstPass", "median", "duration", "queue", "cache"] as const
const count = new Intl.NumberFormat().format

// Relative changes are undefined for a zero baseline. Rates are compared
// in percentage points by the same measures used in the overview.
function relative(a?: number, b?: number) {
  const { relative, tone } = runChange(a, b)
  if (relative) return { text: relative, tone }
}

export function revisionMetrics(a: Stats, b: Stats) {
  return [
    ...metrics.map(m => ({
      name: measures[m].title, baseline: display(m, a), candidate: display(m, b), delta: change(m, b, a),
    })),
    { name: "Retries", baseline: count(a.retries), candidate: count(b.retries), delta: relative(a.retries, b.retries) },
  ]
}

export function stepMedian({ name, baseline: a, candidate: b }: Step) {
  const sample = (s?: Median) => s ? `${count(s.timed)} of ${count(s.count)} calls timed` : "No calls"
  return {
    name, baseline: duration(a?.p50Us), candidate: duration(b?.p50Us),
    baselineTitle: sample(a), candidateTitle: sample(b),
    delta: !a ? { text: "Added", tone: "blue" } : !b ? { text: "Removed", tone: "mute" } : relative(a.p50Us, b.p50Us),
  }
}
