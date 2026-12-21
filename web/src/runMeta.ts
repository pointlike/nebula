import { liveQuery } from "./liveQuery"
import { runPhase, type Run } from "./model"
import type { RunLabel } from "./runActivity"

type RunMeta = {
  labels?: Record<string, RunLabel>
  counts?: { all: number; active: number; failed: number; waiting: number }
}

// Enrich only the current authorized window. SSE remains the authority for
// membership and lifecycle; optional step hints can lag the journal.
export function createRunMeta(params: () => URLSearchParams | undefined, runs: () => Run[]) {
  const url = () => {
    const page = params()
    if (!page) return
    const query = new URLSearchParams(page)
    query.set("history", "1")
    return `/api/runs/meta?${query}`
  }
  const query = liveQuery<RunMeta>(url, () => JSON.stringify(runs().map(r => [r.id, runPhase(r), r.reason])), 30_000, 1000)
  return {
    result: query.result,
    // Missing counts in a completed response are unknown, not still loading.
    pending: () => !!params() && !query.failed() && !query.result(),
  }
}
