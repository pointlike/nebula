import { createEffect, createMemo, createSignal, For, Show } from "solid-js"
import { Activity, ChevronDown, ChevronRight, Cpu, Layers3, LayoutGrid, ListFilter, MemoryStick, Monitor, Search, Server, X } from "@lucide/solid"
import { actions, type Action } from "../fleet"
import { pageSize } from "../FleetPager"
import { label, RunStart, size } from "../model"
import { agentHref, agentsHref, cores, type Worker } from "./types"
import { Metric } from "./ui"
import { AgentStatus, Allocation, createPage, HoldButton, Pager, type AgentView } from "./AgentControls"
import { accepting, allocation, blocker, canApply, initial, matching, metrics, platform, unique, type Filters, type MetricKey } from "./agentState"

type Settings = { filters: Filters; ids: Set<string>; offset: number; expanded: boolean }

// Only UI choices survive navigation. Always load a fresh fleet before
// pruning targets or enabling the controls for a restored selection.
export function createInventory(memory: Map<string, unknown>, agents: () => Worker[], live: () => boolean) {
  const saved = memory.get("agents.inventory") as Settings | undefined
  const [filters, setFilters] = createSignal(saved?.filters || initial)
  const [ids, select] = createSignal(saved?.ids || new Set<string>())
  const [expanded, expand] = createSignal(saved?.expanded || false)
  const [offset, move] = createSignal(saved?.offset || 0)
  const rows = createMemo(() => matching(agents(), filters()))
  const chosen = createMemo(() => ids().size ? rows().filter(a => ids().has(a.id)) : [])
  const start = () => offset() < rows().length ? offset() : 0
  const clear = () => select(new Set<string>())
  function filter(value: Partial<Filters>) {
    setFilters(f => ({ ...f, ...value }))
    move(0)
    clear()
  }
  createEffect(() => ({ filters: filters(), ids: ids(), expanded: expanded(), offset: offset() }), state => {
    memory.set("agents.inventory", state)
  })
  createEffect(() => live() && ids().size !== chosen().length && chosen(), kept => {
    if (kept) select(new Set(kept.map(a => a.id)))
  })
  return { filters, filter, expanded, expand, rows, chosen, ids, select, clear, start, move }
}

type Inventory = ReturnType<typeof createInventory>
type Props = AgentView & { agents: Worker[]; list: Inventory }
const percent = (v: { used: number; total: number }) => `${Math.round(v.used * 100 / v.total)}%`

function Summary(p: Props) {
  const fleet = () => !!p.api.view()
  const online = createMemo(() => fleet() ? p.agents.filter(a => a.connected) : p.agents)
  const slots = createMemo(() => allocation(online(), "slots"))
  const cpu = createMemo(() => allocation(online(), "cpuMillis"))
  const memory = createMemo(() => allocation(online(), "memory"))
  const active = (key: MetricKey) => p.local ? undefined : p.list.filters().metric === key
  function choose(key: MetricKey) {
    if (p.local) location.hash = agentHref("local", key === "slots" ? "work" : "")
    else if (!fleet() && key === "connected") p.list.filter(initial)
    else p.list.filter({ metric: active(key) ? "" : key })
  }
  return <div class="cx-metrics">
    <Metric icon={Server} tone="green" label={fleet() ? "Online agents" : "Registered agents"} active={active("connected")} onClick={() => choose("connected")}
      value={fleet() ? `${online().length} / ${p.agents.length}` : p.agents.length}
      note={fleet() ? `${online().filter(accepting).length} accepting work` : "Connection unknown"} />
    <Metric icon={LayoutGrid} tone="amber" label="Execution slots" active={active("slots")} onClick={() => choose("slots")}
      value={online().length ? `${slots().used} / ${slots().total || "∞"}` : "—"}
      note={slots().total ? `${percent(slots())} occupied` : online().length ? "Unmetered" : "No capacity"} />
    <Metric icon={Cpu} label="CPU allocated" active={active("cpuMillis")} onClick={() => choose("cpuMillis")}
      value={cpu().total ? percent(cpu()) : "—"} note={online().length ? `${cpu().used / 1000} of ${cores(cpu().total)}` : "No capacity"} />
    <Metric icon={MemoryStick} tone="blue" label="Memory allocated" active={active("memory")} onClick={() => choose("memory")}
      value={memory().total ? percent(memory()) : "—"}
      note={memory().total ? `${size(memory().used)} of ${size(memory().total)}` : online().length ? `${size(memory().used)} · Unmetered` : "No capacity"} />
  </div>
}

function Labels(p: Props) {
  const [query, search] = createSignal("")
  const selected = createMemo(() => p.list.filters().labels)
  const labels = createMemo(() => unique([...selected(), ...p.agents.flatMap(a => a.labels || [])]))
  const visible = createMemo(() => {
    const q = query().trim().toLowerCase()
    return q ? labels().filter(name => name.toLowerCase().includes(q)) : labels()
  })
  const { start, items, move } = createPage(visible)
  return <div>Labels · Match all
    <Show when={labels().length > pageSize || query()}>
      <div class="ag-chips">
        <div class="search"><Search />
          <input type="search" aria-label="Find label" placeholder="Find label…" value={query()}
            onInput={e => { search(e.currentTarget.value); move(0) }} />
        </div>
        <Pager count={visible().length} start={start()} move={move} subject="label" />
      </div>
    </Show>
    <div class="ag-chips">
      <For each={items()} fallback={query() ? "No matching labels." : "No labels reported."}>{tag =>
        <label><input type="checkbox" checked={selected().includes(tag)} onChange={e =>
          p.list.filter({ labels: e.currentTarget.checked ? [...selected(), tag] : selected().filter(t => t !== tag) })} />{tag}</label>
      }</For>
    </div>
  </div>
}

function FilterBar(p: Props) {
  const { filters, filter, expanded, expand, rows } = p.list
  let input!: HTMLInputElement
  const extra = createMemo(() => [filters().platform, filters().health, ...filters().labels].filter(Boolean))
  const filtered = () => filters().metric || filters().query || filters().pool || filters().state || extra().length
  function reset() {
    filter(initial)
    input.focus()
  }
  return <>
    <div class="ag-tools">
      <div class="search"><Search />
        <input ref={input} type="search" aria-label="Search agents" placeholder="Search agents, pools or labels…"
          value={filters().query} onInput={e => filter({ query: e.currentTarget.value })}
          onKeyDown={e => {
            if (e.isComposing) return
            if (e.key === "Escape" && filters().query) {
              e.preventDefault()
              filter({ query: "" })
            }
            if (e.key === "Enter" && rows().length) location.hash = agentHref(rows()[p.list.start()].id)
          }} />
      </div>
      <label><Layers3 />
        <select aria-label="Pool" value={filters().pool} onChange={e => filter({ pool: e.currentTarget.value })}>
          <option value="">All pools</option>
          <For each={unique([filters().pool, ...p.agents.map(a => a.pool)])}>{pool => <option>{pool}</option>}</For>
        </select><ChevronDown />
      </label>
      <label><Activity />
        <select aria-label="Agent state" value={filters().state} disabled={!p.api.view()} onChange={e => filter({ state: e.currentTarget.value })}>
          <option value="">All states</option>
          <For each={["available", "draining", "verifying", "maintenance", "quarantined", "unhealthy", "offline"]}>{state =>
            <option value={state}>{label(state)}</option>
          }</For>
        </select><ChevronDown />
      </label>
      <button class="launch-link" aria-expanded={expanded() ? "true" : "false"} onClick={() => expand(!expanded())}>
        <ListFilter />Filters{extra().length ? ` (${extra().length})` : ""}
      </button>
    </div>
    <Show when={expanded()}>
      <div class="sheet ag-more">
        <label>Platform
          <select aria-label="Platform" value={filters().platform} onChange={e => filter({ platform: e.currentTarget.value })}>
            <option value="">All platforms</option>
            <For each={unique([filters().platform, ...p.agents.map(platform)])}>{name => <option>{name}</option>}</For>
          </select>
        </label>
        <label>Health
          <select aria-label="Health" value={filters().health} disabled={!p.api.view()} onChange={e => filter({ health: e.currentTarget.value })}>
            <option value="">Any health</option><option>Healthy</option><option>Unhealthy</option>
          </select>
        </label>
        <Labels {...p} />
      </div>
    </Show>
    <Show when={filtered()}>
      <div class="ag-result">
        <span role="status">{rows().length} of {p.agents.length} agents</span>
        <Show when={!expanded() && extra().length}><span>{extra().join(" · ")}</span></Show>
        <Show when={filters().metric || undefined}>{key => <button class="ag-sort" onClick={() => filter({ metric: "" })}>{metrics[key()]} <X /></button>}</Show>
        <button class="link" onClick={reset}>Clear filters</button>
      </div>
    </Show>
  </>
}

function Bulk(p: { view: AgentView; list: Inventory; preview: () => void }) {
  const [action, choose] = createSignal<Action>("enter")
  const { chosen, clear } = p.list
  const targets = createMemo(() => chosen().filter(a => canApply(a, action())))
  const blockers = createMemo(() => targets().flatMap(a => {
    const reason = blocker(a, action(), p.view.upgrading)
    return reason ? [`${a.id} (${reason})`] : []
  }))
  return <div class="ag-bulk">
    <details><summary>{chosen().length} selected</summary><p>{chosen().map(a => a.id).join(", ")}</p></details>
    <button class="link" onClick={clear}>Clear</button>
    <a class="link" href={agentsHref("maintenance")} onClick={p.preview}>Preview removal</a>
    <a class="link" href={agentsHref("maintenance")}>Plan selected</a>
    <select aria-label="Bulk action" value={action()} onChange={e => choose(e.currentTarget.value as Action)}>
      <For each={Object.keys(actions) as Action[]}>{key => <option value={key}>{actions[key]}</option>}</For>
    </select>
    <HoldButton view={p.view} action={action()} agents={targets()} applied={clear} />
    <Show when={blockers().length} fallback={
      <Show when={targets().length !== chosen().length}><p>Affects {targets().length} of {chosen().length} selected agents.</p></Show>
    }><p>Release blocked: {blockers().join(" · ")}</p></Show>
  </div>
}

export function AgentInventory(p: Props & { selected: string; preview: () => void }) {
  const { ids, select, rows, chosen, start, move } = p.list
  const page = createMemo(() => p.local ? p.agents : rows().slice(start(), start() + pageSize))
  const remote = createMemo(() => rows().filter(a => a.id !== "local"))
  const onPage = createMemo(() => page().filter(a => a.id !== "local"))
  function toggle(agents: Worker[], checked: boolean) {
    const next = new Set(ids())
    for (const a of agents) checked ? next.add(a.id) : next.delete(a.id)
    select(next)
  }
  function SelectPage() {
    let box!: HTMLInputElement
    const count = createMemo(() => onPage().filter(a => ids().has(a.id)).length)
    createEffect(() => count() > 0 && count() < onPage().length, partial => { box.indeterminate = partial })
    return <input ref={box} type="checkbox" aria-label={rows().length > pageSize ? "Select remote agents on this page" : "Select all matching remote agents"}
      disabled={p.api.disabled() || !onPage().length} checked={!!onPage().length && count() === onPage().length}
      onChange={e => toggle(onPage(), e.currentTarget.checked)} />
  }
  return <>
    <Summary {...p} />
    <Show when={!p.local}>
      <FilterBar {...p} />
      <Show when={p.api.view() && chosen().length}><Bulk view={p} list={p.list} preview={p.preview} /></Show>
      <Show when={rows().length > pageSize}>
        <div class="ag-result">
          <button class="link" disabled={p.api.disabled() || remote().every(a => ids().has(a.id))}
            onClick={() => toggle(remote(), true)}>Select all {remote().length} remote</button>
          <Pager count={rows().length} start={start()} move={move} subject="agent" />
        </div>
      </Show>
    </Show>
    <section class="cx-table ag-inventory" aria-label="Agent inventory" data-local={p.local ? "" : undefined}>
      <div class="cx-head">
        <Show when={!p.local}><SelectPage /></Show>
        <div class="ag-line"><span>Agent / pool</span><span>Status</span><span>Slots</span><span>CPU</span><span>Memory</span><span>Last seen</span></div>
      </div>
      <For each={page()} keyed={a => a.id} fallback={<p role="status" class="ag-empty">{p.agents.length
        ? "No matching agents. Try another search or clear the filters."
        : p.api.error() ? "No registered agents to show." : "No agents recorded."}</p>}>{a =>
        <div class="cx-row" data-selected={p.selected === a().id || ids().has(a().id) ? "" : undefined}>
          <Show when={!p.local}>
            <input type="checkbox" aria-label={`Select ${a().id}`} disabled={p.api.disabled()}
              checked={ids().has(a().id)} onChange={e => toggle([a()], e.currentTarget.checked)} />
          </Show>
          <a class="ag-line" href={agentHref(a().id)} aria-current={p.selected === a().id ? "true" : undefined}>
            <div class="ag-name">
              <span class="glyph" aria-hidden="true"><Show when={a().id === "local"} fallback={<Server />}><Monitor /></Show></span>
              <div><strong>{a().id}</strong><p>{a().pool || "No pool"}</p></div>
            </div>
            <AgentStatus agent={a()} />
            <Allocation dimension="slots" agents={[a()]} />
            <Allocation dimension="cpuMillis" agents={[a()]} />
            <Allocation dimension="memory" agents={[a()]} />
            <RunStart at={a().lastSeen} now={p.now} /><ChevronRight />
          </a>
        </div>
      }</For>
    </section>
  </>
}
