import { createMemo, createSignal, For, onSettled, Show } from "solid-js"
import { ArrowLeft, Boxes, ChevronRight, CirclePlay, Cpu, ListOrdered, Server, ShieldCheck } from "@lucide/solid"
import { Allocations } from "./cluster/AgentControls"
import { platform, unique } from "./cluster/agentState"
import { PoolAgents } from "./cluster/PoolAgents"
import { poolDemand, poolMembers, type Group, type Registration } from "./cluster/poolData"
import { createPoll } from "./cluster/poll"
import { listSearch, localPage, Pager, SearchBox } from "./cluster/QueueList"
import {
  ConfigWarning, createManagement, Related, Reload, ResourceActions, ResourceInfo, type Management,
} from "./cluster/ResourceControls"
import { agentsHref, poolHref, queueHref, workHref, type Response, type Worker } from "./cluster/types"
import { Badge, Metric } from "./cluster/ui"
import "./cluster.css"
import "./cluster/agents.css"
import "./cluster/queues.css"
import "./cluster/pools.css"

const empty: Group = { members: [], connected: [], accepting: 0 }
const selection = () => new URLSearchParams(location.hash.split("?")[1]).get("pool") || ""

function createInventory() {
  const [fleet, setFleet] = createSignal<Worker[]>()
  const [registrations, setRegistrations] = createSignal<Registration[]>()
  const [work, setWork] = createSignal<ReturnType<typeof poolDemand>>()
  const agents = createPoll<{ agents: Worker[] }>(() => "/api/fleet", () => false, data => setFleet(data.agents ?? []))
  const registry = createPoll<Registration[]>(() => "/api/admin/agents", () => false, data => setRegistrations(data ?? []))
  // The queues view only pages a single queue. Bound the cross-queue sample
  // (which includes placement maps) independently of the size of the backlog.
  const steps = createPoll<Response>(() => "/api/cluster?limit=24", () => false, data => setWork(poolDemand(data)))
  onSettled(() => {
    const stop = [agents.watch(5000), registry.watch(15000), steps.watch(8000)]
    return () => stop.forEach(f => f())
  })
  const groups = createMemo(() => poolMembers(registrations() ?? [], fleet() ?? []))
  const current = () => !!fleet() && !!registrations()
  const errors = createMemo(() => [
    agents.error() && `Fleet: ${agents.error()}`, registry.error() && `Registrations: ${registry.error()}`,
    steps.error() && `Steps: ${steps.error()}`,
  ].filter(Boolean).join(" "))
  function refresh() {
    for (const poll of [agents, registry, steps]) {
      poll.cancel()
      void poll.refresh()
    }
  }
  return {
    groups, work, errors, refresh, current, locked: () => registry.stale() || !registrations(),
    group: (name: string) => groups().get(name) || empty,
    demand: (name: string) => work()?.groups.get(name),
    partial: () => (work()?.sampled ?? 0) < (work()?.total ?? 0),
  }
}

type Inventory = ReturnType<typeof createInventory>
type View = { admin: Management; live: Inventory }

function WaitingNote(p: { live: Inventory }) {
  return <p class="hint mg-wait">
    Waiting counts include assignments pending start and ready steps requiring a specific pool.
    <Show when={p.live.partial()}> Sampled {p.live.work()?.sampled} of {p.live.work()?.total} ready steps. Counts may be higher.</Show>
    {" "}<a class="link" href={queueHref()}>All queues</a>
  </p>
}

function PoolStatus(p: { archived?: boolean }) {
  return <Badge tone={p.archived ? "neutral" : "green"}>{p.archived ? "Archived" : "Active"}</Badge>
}

type Filter = "archived" | "available" | "running" | "waiting"
function InventoryPage(p: View & { memory: Map<string, unknown> }) {
  const field = listSearch(p.memory, poolHref)
  const [filter, setFilter] = createSignal<Filter>()
  const names = createMemo(() => Object.keys(p.admin.state()?.config.pools ?? {}).sort())
  const stats = createMemo(() => {
    let archived = 0, available = 0, running = 0, waiting = 0, connected = 0
    for (const name of names()) {
      if (p.admin.policy(name)?.archived) archived++
      const group = p.live.group(name)
      connected += group.connected.length
      available += group.accepting
      running += p.live.demand(name)?.running ?? 0
      waiting += p.live.demand(name)?.waiting ?? 0
    }
    return { archived, available, running, waiting, connected }
  })
  const rows = createMemo(() => names().filter(name => {
    if (field.term() && !field.matches(`${name} ${p.admin.policy(name)?.description || ""} ${p.admin.owner(name) || ""}`)) return false
    const key = filter()
    if (key === "archived") return p.admin.policy(name)?.archived
    if (key === "available") return p.live.group(name).accepting
    return !key || p.live.demand(name)?.[key]
  }))
  const page = localPage(rows, field)
  function toggle(key?: Filter) {
    field.search("")
    setFilter(key === filter() ? undefined : key)
  }
  return <>
    <div class="catalog-title">
      <h1>Worker pools</h1>
      <div class="cluster-actions">
        <Reload admin={p.admin} refresh={p.live.refresh} />
        <a class="launch-link" href={agentsHref()}><Cpu />Agents</a>
        <ResourceActions admin={p.admin} />
      </div>
    </div>
    <div class="cx-metrics">
      <Metric icon={Boxes} label="Pools" value={names().length} note={`${names().length - stats().archived} active · ${stats().archived} archived`}
        active={filter() === "archived"} onClick={() => toggle(stats().archived ? "archived" : undefined)} />
      <Metric icon={Server} tone="green" label="Available agents" value={p.live.current() ? stats().available : "—"}
        note={p.live.current() ? `${stats().connected} connected` : "Checking fleet…"} active={filter() === "available"} onClick={() => toggle("available")} />
      <Metric icon={CirclePlay} tone="blue" label="Active steps" value={p.live.work() ? stats().running : "—"}
        note="Running or stopping" active={filter() === "running"} onClick={() => toggle("running")} />
      <Metric icon={ListOrdered} tone="amber" label="Waiting steps" value={p.live.work() ? `${stats().waiting}${p.live.partial() ? "+" : ""}` : "—"}
        note={p.live.partial() ? "Sampled · pool-specific" : "Pool-specific"} active={filter() === "waiting"} onClick={() => toggle("waiting")} />
    </div>
    <div class="q-paged">
      <div class="q-bar q-tools">
        <SearchBox field={field} placeholder="Search pools" first={page.items().length ? poolHref(page.items()[0]) : undefined} />
        <Show when={filter()}><button class="link" onClick={() => toggle()}>Show all pools</button></Show>
      </div>
      <section class="sheet cx-table mg-pools" aria-label="Worker pools">
        <div class="cx-head" aria-hidden="true">
          <span>Pool</span><span>Status</span><span>Agents / limit</span><span>Available</span><span>Active steps</span><span>Waiting</span>
        </div>
        <For each={page.items()} fallback={<div class="q-empty" role="status">
          {names().length ? "No matching pools." : "Create a pool to group agents."}
          <Show when={field.term() || filter()}><button class="link" onClick={() => toggle()}>Clear filters</button></Show>
        </div>}>{name => {
          const group = () => p.live.group(name)
          const demand = () => p.live.demand(name)
          return <a class="cx-row" href={poolHref(name)}>
            <div class="pipe-label"><span class="glyph"><Boxes /></span>
              <div><strong>{name}</strong><span class="mg-owner">{p.admin.owner(name) || "Manual"}</span></div>
            </div>
            <PoolStatus archived={p.admin.policy(name)?.archived} />
            <span data-label="Agents / limit">{p.live.current() ? group().members.length : "—"} / {p.admin.policy(name)?.maxAgents || "∞"}</span>
            <span data-label="Available">{p.live.current() ? group().accepting : "—"}</span>
            <span data-label="Active steps">{p.live.work() ? demand()?.running ?? 0 : "—"}</span>
            <span data-label="Waiting">{p.live.work() ? `${demand()?.waiting ?? 0}${p.live.partial() ? "+" : ""}` : "—"}</span>
            <ChevronRight />
          </a>
        }}</For>
        <Pager subject="pools" start={page.start()} total={rows().length} move={page.move} />
      </section>
      <WaitingNote live={p.live} />
    </div>
  </>
}

function Permissions(p: { admin: Management; name: string }) {
  const grants = createMemo(() => p.admin.state()?.config.grants?.filter(g => g.scope === `pool:${p.name}`) ?? [])
  const page = localPage(grants)
  const projects = createMemo(() => Object.entries(p.admin.state()?.config.projects ?? {})
    .filter(([, project]) => project.allowedPools?.includes(p.name)).map(([name]) => name))
  return <section class="sheet q-paged">
    <h2><ShieldCheck />Pool permissions</h2>
    <p class="hint">Direct grants on <code>pool:{p.name}</code>. Agent grants and execution boundaries also affect access.</p>
    <For each={page.items()} fallback={<p>No direct pool grants.</p>}>{grant =>
      <div class="mg-grant"><strong>{grant.subject}</strong><small>{grant.role}</small></div>
    }</For>
    <Pager subject="grants" start={page.start()} total={grants().length} move={page.move} />
    <Show when={projects().length}><p>Listed by project policies: {projects().join(", ")}</p></Show>
  </section>
}

function Capabilities(p: { agents: Worker[] }) {
  const capabilities = createMemo(() => [
    ["Platforms", unique(p.agents.map(platform))],
    ["Labels", unique(p.agents.flatMap(a => a.labels ?? []))],
    ["Handlers", unique(p.agents.flatMap(a => a.handlers ?? []))],
    ["Bindings", unique(p.agents.flatMap(a => a.bindings?.map(b => b.name) ?? []))],
  ] as const)
  return <section class="sheet">
    <h2>Capabilities</h2>
    <p class="hint">Across connected agents. Each step must fit on one agent.</p>
    <For each={capabilities()}>{([kind, values]) =>
      <p><strong>{kind}</strong> · {values.join(", ") || "—"}</p>
    }</For>
  </section>
}

function PoolPage(p: View & { name: string }) {
  const pool = () => p.admin.policy(p.name)
  const group = () => p.live.group(p.name)
  const work = () => p.live.demand(p.name)
  return <>
    <a class="link mg-back" href={poolHref()}><ArrowLeft />Worker pools</a>
    <Show when={pool()} fallback={<p class="missing">Pool unavailable. <button class="link" onClick={p.admin.reload}>Refresh configuration</button></p>}>
      <div class="catalog-title q-title">
        <div><span class="glyph"><Boxes /></span><h1>{p.name}</h1><PoolStatus archived={pool()?.archived} /></div>
        <div class="cluster-actions">
          <Reload admin={p.admin} refresh={p.live.refresh} />
          <ResourceActions admin={p.admin} name={p.name} />
        </div>
      </div>
      <ResourceInfo admin={p.admin} name={p.name} />
      <div class="mg-grid">
        <section class="sheet">
          <h2>Capacity <small>{p.live.current() ? group().members.length : "—"} / {pool()?.maxAgents || "∞"} agents</small></h2>
          <Show when={p.live.current()} fallback={<p>Checking fleet…</p>}>
            <p>{group().connected.length} connected · {group().accepting} available for new work</p>
            <Show when={group().connected.length}><Allocations agents={group().connected} /></Show>
            <Show when={pool()?.maxAgents}><p class="hint">Disabled and offline registrations count toward the agent limit.</p></Show>
          </Show>
        </section>
        <section class="sheet">
          <h2>Step activity</h2>
          <Show when={p.live.work()} fallback={<p>Checking assignments…</p>}>
            <p><strong>{work()?.running ?? 0}</strong> active · <strong>{work()?.waiting ?? 0}{p.live.partial() ? "+" : ""}</strong> waiting</p>
            <For each={work()?.examples} keyed={w => workHref(w)}>{w =>
              <a class="mg-step" href={workHref(w())}><span>{w().step} · {w().run} #{w().invocation}</span><small>{w().state}</small><ChevronRight /></a>
            }</For>
            <WaitingNote live={p.live} />
          </Show>
        </section>
        <PoolAgents admin={p.admin} name={p.name} members={group().members} refresh={p.live.refresh}
          locked={p.live.locked() || !!p.admin.error() || p.admin.loading()} />
        <Capabilities agents={group().connected} />
        <Permissions admin={p.admin} name={p.name} />
        <Related admin={p.admin} name={p.name} />
      </div>
    </Show>
  </>
}

export default function Pools() {
  const [name, select] = createSignal(selection)
  const memory = new Map<string, unknown>()
  const live = createInventory()
  const admin = createManagement("pools", () => true, name => { location.hash = poolHref(name) })
  let scroll!: HTMLDivElement
  onSettled(() => {
    const navigate = () => { select(selection()); scroll.scrollTop = 0 }
    window.addEventListener("hashchange", navigate)
    return () => window.removeEventListener("hashchange", navigate)
  })
  return <div class="cx-main">
    <div ref={scroll} class="catalog scroll"><div class="catalog-body cluster q-page mg-page">
      <ConfigWarning admin={admin} />
      <Show when={live.errors()}>{message => <div class="error" role="alert">
        Live data may be stale. {message()} <button class="link" onClick={live.refresh}>Retry</button>
      </div>}</Show>
      <Show when={admin.state()} fallback={<Show when={admin.loading()}><p role="status">Loading pools…</p></Show>}>
        <Show when={name()} keyed fallback={<InventoryPage live={live} admin={admin} memory={memory} />}>
          {pool => <PoolPage live={live} admin={admin} name={pool} />}
        </Show>
      </Show>
    </div></div>
  </div>
}
