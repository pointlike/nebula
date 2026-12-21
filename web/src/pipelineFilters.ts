import { runFilters } from "./navRoutes.ts"

// Catalog history searches the revision and trigger via q. Global history
// has different search semantics and also includes child runs.
export function pipelineFilters(hash: string) {
  const params = new URLSearchParams(hash.split("?", 2)[1])
  const phase = params.get("phase") ?? ""
  return { q: params.get("q") ?? "", phase: runFilters.includes(phase) ? phase : "" }
}

export function pipelineRunsHref(path: string, query = "", phase = "") {
  const params = new URLSearchParams()
  if (query.trim()) params.set("q", query.trim())
  if (phase) params.set("phase", phase)
  return `${path}/runs` + (params.size ? `?${params}` : "")
}
