import { createMemo, createSignal, For, Show } from "solid-js"
import { actions, type Action, type FleetAPI } from "../fleet"
import { FleetPager, pageSize } from "../FleetPager"
import { label, size } from "../model"
import { cores, type View, type Worker } from "./types"
import { Badge, Meter } from "./ui"
import { allocation, blocker, dimensions, type Dimension, status } from "./agentState"

export type AgentView = Pick<View, "now" | "confirm" | "refresh"> & { api: FleetAPI; local: boolean; upgrading: Set<string> }

const tones = {
  available: "green", offline: "neutral", draining: "amber", verifying: "amber", maintenance: "blue", unhealthy: "red", quarantined: "red",
} as const

export function AgentStatus(p: { agent: Worker }) {
  const state = () => status(p.agent)
  return <Badge tone={tones[state() as keyof typeof tones]}>{label(state())}</Badge>
}

export function Pager(p: { count: number; start: number; move: (offset: number) => void; subject: string }) {
  return <Show when={p.count > pageSize}><FleetPager {...p} /></Show>
}

export function createPage<T>(rows: () => T[]) {
  const [offset, move] = createSignal(0)
  const start = () => offset() < rows().length ? offset() : 0
  const items = createMemo(() => rows().slice(start(), start() + pageSize))
  return { items, start, move }
}

const consequences: Record<Action, string> = {
  enter: "Stop new placements and let active commands and pinned workspaces finish. Wait for the Maintenance state before stopping an agent.",
  exit: "Allow new placements once any other holds clear. Keep the affected agents online.",
  drain: "Block new work, including pinned workspace continuations. Active commands keep running. A drain alone never clears an agent to stop.",
  undrain: "Remove the manual drain. Other holds remain in effect. Pinned workspaces may resume.",
  quarantine: "Block placements and workspace continuations independently of other holds. Active commands keep running. Resolve the issue before release.",
  release: "Allow placements again if no other holds remain. Release only after resolving the issue that prompted quarantine.",
}

export function HoldButton(p: { view: AgentView; agents: Worker[]; action: Action; applied?: () => void }) {
  const blocked = () => p.agents.some(a => blocker(a, p.action, p.view.upgrading))
  const disabled = () => p.view.api.disabled() || !p.agents.length || blocked()
  function ask() {
    if (disabled()) return
    const { api, confirm, refresh } = p.view
    const applied = p.applied
    const action = p.action, ids = p.agents.map(a => a.id)
    const target = ids.length === 1 ? ids[0] : `${ids.length} agents`
    const message = (ids.length > 1 ? `Applies to ${ids.join(", ")}. ` : "") + consequences[action]
      + (action === "enter" || action === "drain" || action === "quarantine" ? " Holds survive restarts." : "")
    confirm(`${actions[action]} for ${target}?`, message, actions[action], () => {
      void api.update(action, ids, () => {
        applied?.()
        refresh()
      })
    })
  }
  return <button class={p.applied ? "primary" : "launch-link"} data-action={p.action}
    disabled={disabled()} title={consequences[p.action]} onClick={ask}>{p.applied ? "Apply" : actions[p.action]}</button>
}

function amount(n: number, key: Dimension) {
  if (key === "slots") return `${n}`
  if (key === "cpuMillis") return `${n / 1000}`
  return size(n)
}

export function Allocation(p: { agents: Worker[]; dimension: Dimension }) {
  const values = createMemo(() => allocation(p.agents, p.dimension))
  const offline = () => p.agents.length === 1 && p.agents[0].connected === false
  const total = () => values().total ? amount(values().total, p.dimension) : p.dimension === "cpuMillis" ? "—" : "∞"
  const used = () => amount(values().used, p.dimension)
  return <div class="ag-allocation" data-dimension={p.dimension}
    title={offline() ? "Offline · Last known capacity" : `${dimensions[p.dimension]}: ${used()} allocated`}>
    <span class="ag-dimension">{dimensions[p.dimension]}</span>
    <span class="ag-value">{offline() ? "—" : used()} <span>/ {total()}</span></span>
    <Show when={!offline() && values().total}>
      <Meter used={values().used} total={values().total} tone={p.dimension === "memory" ? "blue" : "violet"} />
    </Show>
    <Show when={values().reserved}>{n => <span class="ag-reserved">
      {p.dimension === "cpuMillis" ? cores(n()) : amount(n(), p.dimension)} reserved
    </span>}</Show>
  </div>
}

export function Allocations(p: { agents: Worker[] }) {
  return <div class="ag-breakdown"><For each={Object.keys(dimensions) as Dimension[]}>{dimension =>
    <Allocation agents={p.agents} dimension={dimension} />
  }</For></div>
}
