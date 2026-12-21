import type { Feed } from "./history"
import type { Me } from "./session"

export const personal = (me: Me) => me.managed && !!me.name && !me.name.startsWith("system:")

export function destinationAccess(feed: Feed, admin: boolean, me?: Me) {
  const reports = feed.ready && !feed.runner
  const account = me && personal(me)
  return {
    always: true, coordinator: feed.coordinator, reports,
    simulate: reports && (!feed.coordinator || admin), admin, manage: admin && me?.managed,
    scoped: feed.coordinator && !admin && !!me, account: !!me, local: me && !me.managed,
    personal: account, password: account && me.hasPassword && me.session,
  }
}

export function currentDestination<T extends { path: string }>(pages: T[], hash: string, section: string) {
  // Run IDs and pipeline detail paths belong to their section. Only these
  // two sections have separately permissioned destinations below the root.
  let path = section
  if (section === "@access" || section === "@cluster") {
    const [route, query] = hash.split("?", 2)
    const child = route.split("/", 2)[1]
    if (child) path += "/" + child
    if (path === "@access/me") path = "@access"
    if (path === "@access/agents") return pages.find(item => item.path === path || item.path === "@cluster")
    if (path === "@access/tokens" && query && new URLSearchParams(query).has("all")) path += "?all"
  }
  return pages.find(item => item.path === path)
}

export const runFilters = ["active", "running", "queued", "waiting", "passed", "failed", "canceled", "interrupted"]

// "Active" combines several display phases and is a lifecycle status on the API.
export function filterRuns(params: URLSearchParams, project?: string, phase?: string) {
  if (project) params.set("project", project)
  if (phase) params.set(phase === "active" ? "status" : "phase", phase)
}

export type RunCriteria = { q: string; pipeline: string; source: string; range: string; revision: string }

export function runsHref(project?: string, phase?: string, criteria?: Partial<RunCriteria>) {
  const params = new URLSearchParams()
  if (project) params.set("project", project)
  if (phase) params.set("phase", phase)
  for (const key of ["q", "pipeline", "source", "range", "revision"] as const) {
    const value = criteria?.[key]
    if (value) params.set(key, value)
  }
  return "#@runs" + (params.size ? `?${params}` : "")
}

export function projectHref(path: string, project?: string) {
  if (!project) return `#${path}`
  return path === "@pipelines" ? `#${path}/${encodeURIComponent(project)}` : `#${path}?${new URLSearchParams({ project })}`
}

// Pipeline pages and their breadcrumb must agree on the catalog key, even
// on nested tabs with their own query parameters.
export function pipelineKey(hash: string) {
  const [section, project, pipeline] = hash.split("?", 1)[0].split("/", 3)
  return section === "@pipelines" && project && pipeline ? `${project}/${pipeline}` : ""
}

// A pipeline has a path-based identity. Only these other destinations take
// their navigation scope from the query (settings also has a project editor).
export function workspaceRoute(hash: string, coordinator: boolean) {
  const [path, search] = hash.split("?", 2)
  const [root, segment] = path.split("/", 2)
  const section = hash.startsWith("@") ? root : !hash && coordinator ? "@overview" : "@runs"
  const query = new URLSearchParams(search)
  const project = section === "@pipelines" ? segment :
    ["@overview", "@triggers", "@sources", "@runs"].includes(root) ? query.get("project") : undefined
  const filter = root === "@runs" && query.get("phase")
  const phase = filter && runFilters.includes(filter) ? filter : ""
  const list = section === "@runs" && (!path || root === "@runs")
  return { section, project: project || undefined, phase, list }
}
