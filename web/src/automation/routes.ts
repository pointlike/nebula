import type { Item, Page } from "./types"

// The four views share two permissioned sidebar destinations. Keep scoped
// trigger links under their pipeline and honor old bookmarked detail URLs.
export function route(hash: string, scoped = "") {
  const [path, search] = hash.split("?")
  const query = new URLSearchParams(search)
  const sources = path.startsWith("@sources")
  const old = query.get("id")
  const page: Page = path.endsWith("/test") ? "test" : sources ? "sources"
    : path.endsWith("/edit") || query.has("new") || query.has("edit") ? "edit"
    : path.endsWith("/activity") ? "activity"
    : path.endsWith("/upcoming") ? "upcoming" : "triggers"
  if (old) {
    if (sources) query.set("detail", old)
    else if (page === "edit") query.set("trigger", old)
    else query.set("inspect", "trigger:" + old)
  }
  for (const k of ["id", "new", "edit"]) query.delete(k)

  function href(change: Record<string, string>, target = page) {
    const next = new URLSearchParams(query)
    if (target !== page) next.delete("inspect")
    if (target !== "edit") next.delete("from")
    if (target !== "test") for (const k of ["source", "load"]) next.delete(k)
    if (target !== "test" && target !== "edit") next.delete("trigger")
    if (target !== "sources" || "detail" in change) {
      for (const k of ["detail", "events", "eventPage", "name"]) next.delete(k)
    }
    if ("project" in change) {
      for (const k of ["triggerPage", "sourcePage", "activitySource", "activityTrigger", "activityPipeline", "activityPage", "agendaDay", "agendaPage"]) next.delete(k)
    }
    for (const [k, v] of Object.entries(change)) {
      if (v) next.set(k, v)
      else next.delete(k)
    }
    const root = target === "sources" || target === "test" && next.has("source") ? "@sources"
      : scoped && target !== "activity" && target !== "upcoming" ? scoped : "@triggers"
    const suffix = target === "sources" || target === "triggers" ? "" : "/" + target
    return "#" + root + suffix + (next.size ? "?" + next : "")
  }
  return { page, query, href }
}

export function activity(item?: Item) {
  return {
    activityTrigger: item && "pipeline" in item ? item.id : "",
    activitySource: item && !("pipeline" in item) ? item.id : "",
    activityPipeline: "", activityPage: "", activitySearch: "", activityRange: "", activityStatus: "", activityScope: "", inspect: "",
  }
}
