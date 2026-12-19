import type { Agent } from "../fleet"
import type { Resources, RunState, Usage } from "../model"

export type Worker = Agent
export type Live = RunState & { id: string; pipeline: string; queue: string; priority: string; group?: string }
type Attempt = { run: string; invocation: number; attempt: number }
type Capacity = { nextSlotUs?: Record<string, number>; nextStartUs?: number; drainUs?: number }
type Sample = { at: number; usage: Usage }
export type Work = Attempt & {
  id: string; pipeline: string; step: string; handler: string; queue: string
  state: string; agent?: string; since: number; queuedAt: number; startUs?: number
  priority: string; effectivePriority: string; preemptible?: boolean; preemptions?: number
  reason?: string; blocked?: Record<string, string>; sample?: Sample
  options: {
    resources: Resources; preferredCPUMillis?: number
    requires?: { pool?: string; os?: string; arch?: string; labels?: string[] }
    concurrency?: { group?: string; limit?: number }
    environment?: { name: string; network: string; pin?: { os: string; arch: string } }
    bindings?: Worker["bindings"]
  }
}
export type Queue = {
  name: string; weight: number; maxConcurrentRuns: number; paused: boolean
  activeRuns: number; running: number; waiting: number; oldestAt?: number
}
export type Infrastructure = {
  database: "postgres" | "sqlite"; databaseMicros: number; storage: "s3" | "local" | "none"
  leader: string; epoch: number; expires?: number; recovering: number
  replicas?: { id: string; lastSeen: number }[]
  history?: { leader: string; epoch: number; at: number }[]
  transfers: { uploaded: number; downloaded: number; failures: number }
}
export type Snapshot = {
  at: number; agents: Worker[]; queues: Queue[]; runs: Live[]
  active: Work[]; waiting: Work[]; total: number; selected?: Work
  history: { at: number; running: number; queued: number }[]
  infrastructure?: Infrastructure
  capacity?: Capacity
}
export type View = {
  data: Snapshot; now: number; busy: boolean; stale: boolean
  confirm: (title: string, message: string, action: string, apply: () => void) => void
  control: (action: string, id: string, value?: string) => void
  refresh: () => void
}

export const pageSize = 50
export const executing = (w: Pick<Work, "state">) => w.state === "running" || w.state === "stopping"
export const cores = (milli: number) => `${milli / 1000} ${milli === 1000 ? "core" : "cores"}`
export const bindingNames = (bindings: Worker["bindings"]) => bindings?.map(b => `${b.name} (${b.type || "secret"})`).join(", ")
const identity = (w: Attempt) => JSON.stringify([w.run, w.invocation, w.attempt])
const sampleKey = (w: Attempt & { agent?: string }) => JSON.stringify([w.run, w.invocation, w.attempt, w.agent])

type Lease = Omit<Work, "id" | "pipeline" | "sample" | "step" | "startUs"> & { step?: string }
export type Response = Omit<Snapshot, "active" | "waiting" | "selected" | "runs"> & {
  active: Lease[]; waiting: Lease[]; selected?: Lease
  runs: (Omit<Live, "pipeline"> & { pipeline?: string })[]
  usage?: (Attempt & Sample & { agent: string })[]
  capacity?: Capacity & { starts?: (Attempt & { startUs: number })[] }
}

// Join only this snapshot. A retry or a reassignment must not inherit a previous
// attempt's live usage. Standalone submissions need not have a catalog name.
export function snapshot(raw: Response): Snapshot {
  const runs = (raw.runs ?? []).map(r => ({
    ...r, pipeline: r.pipeline || "", queue: r.queue || "default", priority: r.priority || "normal",
  }))
  const names = new Map(runs.map(r => [r.id, r.pipeline]))
  const samples = new Map(raw.usage?.map(s => [sampleKey(s), s]))
  const starts = new Map(raw.capacity?.starts?.map(s => [identity(s), s.startUs]))
  function work(w: Lease): Work {
    const id = identity(w)
    return {
      ...w, id, pipeline: names.get(w.run) || "", step: w.step || w.handler,
      startUs: w.state === "queued" ? starts.get(id) : undefined,
      sample: w.agent && samples.size ? samples.get(sampleKey(w)) : undefined,
    }
  }
  return {
    at: raw.at, agents: raw.agents ?? [], queues: raw.queues ?? [], runs, infrastructure: raw.infrastructure,
    active: (raw.active ?? []).map(work), waiting: (raw.waiting ?? []).map(work), total: raw.total ?? 0,
    selected: raw.selected && work(raw.selected), history: raw.history ?? [], capacity: raw.capacity,
  }
}

function query(values: Record<string, string>) {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(values)) if (value) params.set(key, value)
  return params.size ? "?" + params : ""
}

export const agentsHref = (tool = "") => "#@cluster" + query({ tool })
export const poolHref = (pool = "") => "#@pools" + query({ pool })
export const agentHref = (agent: string, tab = "", tool = "") => "#@cluster" + query({ tool, agent, tab })
export const queueHref = (name = "", tab = "", offset = 0) =>
  "#@cluster/queues" + (name ? "/" + encodeURIComponent(name) : "") + (tab ? "/" + tab : "") + (offset ? `?offset=${offset}` : "")
export const workHref = (w: Attempt & Pick<Work, "queue" | "state">, tab = executing(w) ? "running" : "queued", offset = 0) =>
  queueHref(w.queue, tab) + query({ offset: offset ? String(offset) : "", run: w.run, invocation: String(w.invocation), attempt: String(w.attempt) })

export function clusterRoute(hash: string) {
  const [path, search] = hash.split("?", 2)
  const params = new URLSearchParams(search)
  const [, section, encoded, page] = path.split("/")
  const queues = section === "queues"
  let name = ""
  if (queues && encoded) {
    try { name = decodeURIComponent(encoded) } catch { /* Invalid links fall back to the inventory. */ }
  }
  const tab = queues ? (name && ["queued", "running", "runs"].includes(page) ? page : "") : params.get("tool") || ""
  const number = (key: string) => {
    const n = Number(params.get(key))
    return Number.isSafeInteger(n) && n > 0 ? n : 0
  }
  const offset = queues && tab === "queued" ? Math.floor(number("offset") / pageSize) * pageSize : 0
  const attempt = { run: params.get("run") || "", invocation: number("invocation"), attempt: number("attempt") }
  const selection = name && attempt.run && attempt.invocation && attempt.attempt ? attempt : undefined
  const selected = queues ? selection ? identity(selection) : "" : params.get("agent") || ""
  const detail = params.get("tab") || ""
  const base = queues ? queueHref(name, tab, offset) : agentsHref(tab)
  const request = new URLSearchParams({ view: queues ? "queues" : "agents" })
  if (name) {
    request.set("queue", name)
    request.set("limit", String(pageSize))
    if (offset) request.set("offset", String(offset))
  }
  const list = "/api/cluster?" + request
  if (selection) {
    request.set("selectedRun", selection.run)
    request.set("invocation", String(selection.invocation))
    request.set("attempt", String(selection.attempt))
  }
  return { queues, name, tab, offset, selected, selection, detail, base, list, url: "/api/cluster?" + request }
}

export function selectedWork(data: Snapshot | undefined, route: ReturnType<typeof clusterRoute>) {
  const { name, selected } = route
  if (!data || !selected || !name) return
  if (data.selected?.id === selected && data.selected.queue === name) return data.selected
  return data.active.find(w => w.id === selected && w.queue === name)
}
