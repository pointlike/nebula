import { createMemo, createSignal, For, Show } from "solid-js"
import { Activity, RefreshCw, Server, ShieldCheck, ShieldUser } from "@lucide/solid"
import { AdminStatus, AdminTable, Choice, tableFilter } from "../AdminUI"
import { post } from "../catalog"
import { cores } from "../cluster/types"
import { Meter } from "../cluster/ui"
import { createAction, request, size } from "../model"
import { createQuery } from "../query"
import { AdminInspector, AdminPage } from "./Layout"
import { agentStatus, canToggle, scopedAgents, type AgentAccess, type VisibleAgent } from "./accountState"

function AgentState(p: { agent: VisibleAgent }) {
  return <div class="ac-tags">
    <AdminStatus tone={p.agent.online && !p.agent.disabled ? "green" : "neutral"}>{agentStatus(p.agent)}</AdminStatus>
    <Show when={p.agent.draining}><AdminStatus tone="amber">Draining</AdminStatus></Show>
  </div>
}

function Allocation(p: { agent: VisibleAgent }) {
  const format = (key: string, value: number) => key === "cpuMillis" ? cores(value) : size(value)
  return <Show when={p.agent.online && p.agent.capacity && p.agent.used} fallback={<p>Allocation unavailable.</p>}>
    <dl class="ad-metadata ac-allocation">
      <For each={["cpuMillis", "memory", "disk"] as const}>{key => {
        const used = () => p.agent.used![key]
        const total = () => p.agent.capacity![key]
        return <div>
          <dt>{key === "cpuMillis" ? "CPU" : key === "memory" ? "Memory" : "Disk"}</dt>
          <dd>{format(key, used())} / {total() ? format(key, total()) : "Unmetered"}
            <Show when={total()}><Meter used={used()} total={total()} /></Show>
          </dd>
        </div>
      }}</For>
    </dl>
  </Show>
}

export default function ScopedAgents() {
  const agents = createQuery(() => true, () => request<VisibleAgent[]>("/api/agents"))
  const rows = createMemo(() => agents.error ? [] : agents.data || [])
  const table = tableFilter()
  const [selected, select] = createSignal("")
  const [filter, setFilter] = createSignal<AgentAccess>("")
  const [pool, setPool] = createSignal("")
  const [status, setStatus] = createSignal("")
  const current = createMemo(() => selected() ? rows().find(a => a.id === selected()) : undefined)
  const counts = createMemo(() => {
    let online = 0, use = 0, manage = 0
    const pools = new Set<string>()
    for (const a of rows()) {
      if (a.pool) pools.add(a.pool)
      if (a.online && !a.disabled) online++
      if (a.canUse) use++
      if (a.canManage) manage++
    }
    return { online, use, manage, pools: [...pools].sort() }
  })
  const filtered = createMemo(() => scopedAgents(rows(), filter(), pool(), status()))
  const narrowed = () => !!(filter() || pool() || status())
  function choose(key: AgentAccess) {
    setFilter(filter() === key ? "" : key)
    if (!key) {
      table.search("")
      setPool("")
      setStatus("")
    }
    table.move(0)
  }
  function state(value: string) {
    setStatus(value)
    table.move(0)
  }
  const action = createAction()
  const [message, notify] = createSignal("")
  const [target, setTarget] = createSignal("")
  const busy = () => action.busy() || agents.loading
  function refresh() {
    notify("")
    return action.run(agents.refetch)
  }
  function toggle(a: VisibleAgent) {
    if (!canToggle(a) || busy()) return
    setTarget(a.id)
    notify("")
    void action.run(async () => {
      await post("/api/control", { action: a.draining ? "undrain" : "drain", id: a.id })
      notify(`${a.draining ? "Resume" : "Drain"} requested for ${a.id}.`)
      await agents.refetch()
    })
  }
  const admission = (a: VisibleAgent) => a.draining ? "Resume" : "Drain"
  const access = (a: VisibleAgent) => ["view", a.canUse && "use", a.canManage && "manage"].filter(Boolean).join(", ")
  function Feedback() {
    return <>
      <Show when={action.error()}><div class="error" role="alert">{action.error()}</div></Show>
      <Show when={message()}><div class="ac-success" role="status">{message()}</div></Show>
    </>
  }
  return <AdminPage title="Agents" actions={
    <button class="icon" title="Refresh agents" aria-label="Refresh agents" onClick={refresh} disabled={busy()}><RefreshCw /></button>
  } inspector={
    <AdminInspector open={current()?.id || ""} title={selected()} icon={Server} close={() => select("")}>
      <Show when={current()}>{agent => <>
        <AgentState agent={agent()} />
        <dl class="ad-metadata ac-allocation">
          <div><dt>Pool</dt><dd>{agent().pool || "—"}</dd></div>
          <div><dt>Your access</dt><dd>{access(agent())}</dd></div>
        </dl>
        <h2>Allocated resources</h2>
        <Allocation agent={agent()} />
        <Show when={agent().canManage}>
          <h2>Admission</h2>
          <p>Draining blocks new placements. It doesn’t stop running work or mean the machine is safe to shut down.</p>
          <Show when={canToggle(agent())} fallback={<p>Only online, enabled agents can be drained or resumed.</p>}>
            <button class="launch-link ac-toggle" disabled={busy()} onClick={() => toggle(agent())}>{admission(agent())} agent</button>
          </Show>
        </Show>
        <Show when={target() === agent().id}><Feedback /></Show>
      </>}</Show>
    </AdminInspector>
  }>
    <Show when={agents.error}>{error =>
      <div class="error" role="alert">{error().message} <button onClick={refresh}>Retry</button></div>
    }</Show>
    <Show when={agents.loading}><p role="status">Loading agents…</p></Show>
    <Show when={!agents.error && agents.data}>
      <div class="ac-summary" role="group" aria-label="Agent filters">
        <button aria-pressed={!narrowed() && !table.query() ? "true" : "false"} onClick={() => choose("")}>
          <Server />Visible agents <strong>{rows().length}</strong> · {counts().pools.length} {counts().pools.length === 1 ? "pool" : "pools"}
        </button>
        <button aria-pressed={status() === "Online" ? "true" : "false"} onClick={() => state(status() === "Online" ? "" : "Online")}>
          <Activity />Online <strong>{counts().online}</strong>
        </button>
        <button aria-pressed={filter() === "use" ? "true" : "false"} onClick={() => choose("use")}>
          <ShieldCheck />Can use <strong>{counts().use}</strong>
        </button>
        <button aria-pressed={filter() === "manage" ? "true" : "false"} onClick={() => choose("manage")}>
          <ShieldUser />Can manage <strong>{counts().manage}</strong>
        </button>
      </div>
      <Show when={target() !== current()?.id}><Feedback /></Show>
      <div class="ad-list ac-agents">
        <AdminTable label="Agents and pools" filter={table} rows={filtered()} clear={narrowed() ? () => choose("") : undefined}
          columns={["Agent", "Status", "Pool", "CPU · memory allocated", "Your access", "Admission"]}
          placeholder="Search agent, pool or status…" searchText={a => `${a.id} ${a.pool} ${agentStatus(a)} ${a.draining ? "draining" : ""} ${access(a)}`}
          empty={rows().length ? "No agents match this filter." : "No visible agents."} tools={<>
            <div class="ac-choice">
              <Choice label="Pool" optional name="pool" placeholder="All pools" options={counts().pools} value={pool()}
                change={value => { setPool(value); table.move(0) }} />
            </div>
            <select aria-label="Agent status" value={status()} onChange={e => state(e.currentTarget.value)}>
              <option value="">All states</option>
              <option>Online</option><option>Draining</option><option>Offline</option><option>Disabled</option>
            </select>
          </>}>{a =>
          <><td><button class="ad-open ac-agent" aria-expanded={selected() === a.id ? "true" : "false"}
            onClick={() => select(selected() === a.id ? "" : a.id)}>
            <Server /><span>{a.id}</span></button></td>
            <td data-label="Status"><AgentState agent={a} /></td>
            <td data-label="Pool">{a.pool || "—"}</td>
            <td data-label="Allocated">{a.online && a.used ? `${cores(a.used.cpuMillis)} · ${size(a.used.memory)}` : "—"}</td>
            <td data-label="Your access">{access(a)}</td>
            <td class="ad-actions-cell" data-label="Admission"><Show when={canToggle(a)} fallback="—">
              <button class="link" aria-label={`${admission(a)} ${a.id}`} disabled={busy()} onClick={() => toggle(a)}>{admission(a)}</button>
            </Show></td></>
        }</AdminTable>
      </div>
      <p class="ac-intro">Only agents you can view are listed. Managing an agent lets you drain or resume it without granting permission to run work.</p>
    </Show>
  </AdminPage>
}
