import { createMemo, For, Show } from "solid-js"
import { Cpu, LayoutGrid, MemoryStick, Server } from "@lucide/solid"
import { size } from "../model"
import { allocation, dimensions, type Dimension, type MetricKey } from "./agentState"
import { cores, type Worker } from "./types"
import { Meter } from "./ui"

const resources = [
  { key: "slots", label: "Execution slots", icon: LayoutGrid },
  { key: "cpuMillis", label: "CPU allocated", icon: Cpu },
  { key: "memory", label: "Memory allocated", icon: MemoryStick },
] as const

function amount(n: number, key: Dimension) {
  if (key === "slots") return `${n}`
  if (key === "cpuMillis") return `${n / 1000}`
  return size(n)
}

function limit(n: number, key: Dimension) {
  return n ? amount(n, key) : key === "cpuMillis" ? "—" : "∞"
}

type Capacity = {
  agents: Worker[]; total?: number; available?: number
  choose?: (key: MetricKey) => void; active?: MetricKey | ""
}

// Agents passes the live, connected fleet (or registrations as a read-only
// fallback). Pools passes only connected members of configured pools.
export function CapacityStrip(p: Capacity) {
  function Summary(s: {
    metric: MetricKey; label: string; icon: typeof Cpu; used: number; total: number
    value: string; limit?: string; note: string
  }) {
    function Content() {
      return <>
        <span class="ag-label"><s.icon aria-hidden="true" />{s.label}</span>
        <span class="ag-reading">
          <span><strong>{s.value}</strong><Show when={s.limit}> / {s.limit}</Show></span>
          <span>{s.note}</span>
        </span>
        <Show when={s.total}><Meter used={s.used} total={s.total} /></Show>
      </>
    }
    return <Show when={p.choose} fallback={<div class="ag-summary" data-key={s.metric}><Content /></div>}>
      <button class="ag-summary" data-key={s.metric} onClick={() => p.choose?.(s.metric)}
        aria-pressed={p.active == null ? undefined : p.active === s.metric ? "true" : "false"}>
        <Content />
      </button>
    </Show>
  }
  return <div class="ag-capacity">
    <Summary metric="connected" label={p.available == null && p.total != null ? "Registered agents" : "Online agents"} icon={Server}
      value={p.total == null ? "—" : String(p.agents.length)} limit={p.available == null ? undefined : String(p.total)}
      used={p.agents.length} total={p.available == null ? 0 : p.total ?? 0}
      note={p.total == null ? "Checking fleet…" : p.available == null ? "Connection unknown" : `${p.available} available`} />
    <For each={resources}>{r => {
      const reading = createMemo(() => allocation(p.agents, r.key))
      const note = () => {
        if (p.total == null) return ""
        if (!p.agents.length) return "No capacity"
        const { used, total } = reading()
        if (!total) return r.key === "cpuMillis" ? "Unknown limit" : "Unmetered"
        return `${Math.round(used * 100 / total)}%`
      }
      return <Summary metric={r.key} label={r.label} icon={r.icon} used={reading().used} total={reading().total}
        value={p.agents.length ? amount(reading().used, r.key) : "—"}
        limit={p.agents.length ? (r.key === "cpuMillis" && reading().total ? cores(reading().total) : limit(reading().total, r.key)) : undefined}
        note={note()} />
    }}</For>
  </div>
}

function Allocation(p: { agents: Worker[]; dimension: Dimension; detail?: boolean }) {
  const values = createMemo(() => allocation(p.agents, p.dimension))
  const offline = () => p.agents.length === 1 && p.agents[0].connected === false
  const total = () => limit(values().total, p.dimension)
  const used = () => offline() || !p.agents.length ? "—" : amount(values().used, p.dimension)
  const label = () => p.dimension === "cpuMillis" ? "CPU · cores" : dimensions[p.dimension]
  // Segment small slot counts with a mask, without one DOM node per slot.
  const segments = () => p.dimension === "slots" && values().total > 1 && values().total <= 16
  return <div class="ag-allocation" data-dimension={p.dimension}
    role={p.detail ? undefined : "img"} aria-label={p.detail ? undefined : `${label()}: ${used()}${p.agents.length ? " / " + total() : ""}`}
    title={offline() ? "Offline · Last known capacity" : p.agents.length ? `${label()}: ${used()} allocated` : "No connected capacity"}>
    <span class="ag-dimension">{label()}</span>
    <span class="ag-value">{used()}<Show when={p.agents.length}> <span>/ {total()}</span></Show></span>
    <Show when={!offline() && values().total}>
      <span class="ag-meter" style={{ "--slot": segments() ? `${100 / values().total}%` : undefined }}>
        <Meter used={values().used} total={values().total} tone={p.dimension === "memory" ? "blue" : "violet"} />
      </span>
    </Show>
    <Show when={p.detail && values().reserved}>{n => <span class="ag-reserved">
      {p.dimension === "cpuMillis" ? cores(n()) : amount(n(), p.dimension)} reserved
    </span>}</Show>
  </div>
}

export function CapacityCells(p: { agents: Worker[] }) {
  return <For each={resources}>{r => <Allocation agents={p.agents} dimension={r.key} />}</For>
}

export function Allocations(p: { agents: Worker[] }) {
  return <div class="ag-breakdown"><For each={Object.keys(dimensions) as Dimension[]}>{dimension =>
    <Allocation agents={p.agents} dimension={dimension} detail />
  }</For></div>
}
