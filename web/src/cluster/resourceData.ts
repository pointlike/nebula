import type { Pipeline } from "../catalog"
import type { AdminState as State, ResourcePolicy as Policy } from "../admin/settings"

export type { State, Policy }
export type Kind = "queues" | "pools"

export function policy(state: State | undefined, kind: Kind, name: string) {
  const policies = state?.config[kind]
  if (policies && Object.hasOwn(policies, name)) return policies[name]
}

export type Edit = {
  action: "create" | "edit" | "archive" | "revive"
  name: string; description?: string; weight?: number; limit?: number
}

// Each write replaces one complete resource at the revision the operator saw.
// Never round-trip unrelated config, or let "create" replace an archived name.
export function resourceChange(state: State, kind: Kind, edit: Edit) {
  const { action, name, weight, limit } = edit
  const previous = policy(state, kind, name)
  const noun = kind === "queues" ? "queue" : "pool"
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$/.test(name)) {
    throw new Error("Start with a letter or digit. Use up to 100 letters, digits, dots, underscores or hyphens.")
  }
  if (action === "create" && previous) throw new Error(`This ${noun} already exists${previous.archived ? ". Revive it from its details" : ""}.`)
  if (action !== "create" && !previous) throw new Error(`This ${noun} no longer exists.`)
  if (state.owners?.[`${kind}/${name}`]) throw new Error(`Edit the manifest to change this ${noun}.`)
  let value: Policy
  if (action === "archive" || action === "revive") {
    value = { ...previous, archived: action === "archive" }
  } else {
    if (limit == null || !Number.isSafeInteger(limit) || limit < 0) throw new Error("Enter a nonnegative whole number for the limit.")
    if (kind === "queues" && (!weight || !Number.isSafeInteger(weight) || weight < 1)) throw new Error("Queue weight must be a positive whole number.")
    const description = edit.description?.trim()
    value = kind === "queues" ? { description, weight, maxConcurrentRuns: limit } : { description, maxAgents: limit }
    if (previous?.archived) value.archived = true
  }
  return { version: state.version, config: { [kind]: { [name]: value } } }
}

export function relatedPipelines(state: State, pipelines: Pipeline[], kind: Kind, name: string) {
  const { projects, settings } = state.config
  if (kind === "pools") {
    const listed = new Set(Object.entries(projects ?? {}).filter(([, p]) => p.allowedPools?.includes(name)).map(([id]) => id))
    return pipelines.filter(p => listed.has(p.project))
  }
  return pipelines.filter(p => {
    const project = projects && Object.hasOwn(projects, p.project) ? projects[p.project] : undefined
    return (p.queue || p.metadata.queue || project?.defaultQueue || settings?.defaultQueue || "default") === name
  })
}
