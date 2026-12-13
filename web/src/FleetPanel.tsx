import { createEffect, createMemo, createSignal, For, lazy, onCleanup, onSettled, Show, Loading } from "solid-js"
import { Tabs } from "./Tabs"
import { ChevronRight, Cpu, RefreshCw, Stethoscope } from "@lucide/solid"
import { createAction, dateTime, request, size } from "./model"
import { actions, type Action, type Agent, type AgentState, createFleet, type Diagnostics, type FleetAPI, labels } from "./fleet"
import { Planner, RolloutProgress } from "./FleetPlan"
import { FleetPager, pageSize } from "./FleetPager"
import "./fleet.css"

const Extensions = lazy(() => import("./Extensions"))
const Resources = lazy(() => import("./Resources"))
const at = (us?: number) => us ? dateTime(us) : "—"
const cores = (n: number) => (n || 0) / 1000
const capacity = (n: number) => n ? size(n) : "∞"
const health = (a: Agent) => a.connected === false ? "Disconnected" : a.healthy == null ? "Registered" : a.healthy ? "Healthy" : "Unhealthy"
const needsClearance = (action: Action) => action === "release" || action === "exit"

function Details(p: { agent: Agent; api: FleetAPI; inspect: (handler: string) => void }) {
  const a = () => p.agent
  const holds = () => [a().manualDrain && "Manual drain", a().quarantined && "Quarantine", a().maintenance && "Maintenance"].filter(Boolean)
  const controls = (): Action[] => [
    a().manualDrain ? "undrain" : "drain", a().quarantined ? "release" : "quarantine", a().maintenance ? "exit" : "enter",
  ]
  return <div class="fleet-detail" role="group" aria-label={`Details for ${a().id}`}>
    <Show when={a().problem}><strong class="fleet-issue">{a().problem}</strong></Show>
    <Show when={a().connected != null}>
      <strong>Holds: {holds().join(", ") || "None"}</strong>
      <p role="status" class={!!a().blockers?.length ? "fleet-issue" : ""}>
        {a().blockers?.length ? `Maintenance blockers: ${a().blockers!.join(" · ")}` : "No maintenance blockers reported."}
      </p>
      <p>Holds stop new placements. Wait for the maintenance state before stopping an agent.</p>
      <div class="fleet-bar">
        <For each={controls()}>{action =>
          <button class={action === "quarantine" ? "cluster-danger" : ""}
            disabled={p.api.disabled() || needsClearance(action) && !!a().blockers?.length}
            onClick={() => p.api.update(action, [a().id])}>{actions[action]}</button>
        }</For>
      </div>
    </Show>
    <dl>
      <div><dt>Platform</dt><dd>{[a().os, a().arch].join(" · ")}</dd>
        <Show when={a().container || a().containerOnly}>
          <dd>{a().containerOnly ? "Container only" : "Container"} · {a().network ? "Bridge network" : "No bridge"}</dd>
        </Show>
      </div>
      <div><dt>Labels</dt><dd>{a().labels?.join(", ") || "None"}</dd></div>
      <div><dt>Handlers</dt><dd>{a().handlers?.join(", ") || "None"}</dd></div>
      <div><dt>Tasks</dt><dd>{a().running} running · {a().maxConcurrent || "∞"} slots · {a().pins || 0} pins</dd></div>
      <div><dt>CPU cores</dt><dd>{cores(a().used.cpuMillis)} / {cores(a().capacity.cpuMillis)} · {cores(a().reserved.cpuMillis)} reserved</dd></div>
      <div><dt>Memory</dt><dd>{size(a().used.memory)} / {capacity(a().capacity.memory)} · {size(a().reserved.memory)} reserved</dd></div>
      <div><dt>Disk</dt><dd>{size(a().used.disk)} / {capacity(a().capacity.disk)} · {size(a().reserved.disk)} reserved</dd></div>
      <Show when={a().connected != null}>
        <div><dt>Version · protocol</dt><dd>{a().version || "Unknown"} · {a().protocol || "—"}</dd></div>
        <div><dt>{a().connected ? "Connected since" : "Last connected"}</dt><dd>{at(a().since)}</dd></div>
        <div><dt>Last seen</dt><dd>{at(a().lastSeen)}</dd></div>
        <div><dt>Fingerprint</dt><dd><code>{a().fingerprint || "—"}</code></dd></div>
        <div><dt>Certificate expires</dt><dd>{at(a().certExpires)}</dd></div>
        <div><dt>Outstanding work</dt><dd>{a().pending} pending · {a().receipts} receipts</dd></div>
      </Show>
      <Show when={a().extensions?.length}>
        <div class="fleet-target">
          <dt>Installed extensions</dt>
          <For keyed={false} each={a().extensions}>{bundle => <dd class="fleet-installed">
            <strong>{bundle().name} · {bundle().version}</strong>
            <code>{bundle().digest}</code>
            <For each={bundle().handlers}>{name =>
              <button aria-label={`Inspect handler ${name}`} onClick={() => p.inspect(name)}>{name}</button>
            }</For>
          </dd>}</For>
        </div>
      </Show>
    </dl>
    <Show when={a().connected != null}>
      <h3>Connection and health history</h3>
      <For keyed={false} each={a().events} fallback={<p>No events recorded.</p>}>{event =>
        <p><time>{at(event().at)}</time> · {event().kind}{event().reason && ` · ${event().reason}`}</p>
      }</For>
    </Show>
  </div>
}

function Inventory(p: {
  api: FleetAPI; agents: Agent[]; pools: string[]; selected: Set<string>
  select: (ids: Set<string>) => void; plan: () => void; inspect: (handler: string) => void
}) {
  const [query, setQuery] = createSignal("")
  const [pool, setPool] = createSignal("")
  const [tags, setTags] = createSignal("")
  const [unhealthy, setUnhealthy] = createSignal(false)
  const [offset, setOffset] = createSignal(0)
  const [expanded, expand] = createSignal("")
  const [action, setAction] = createSignal<Action>("drain")
  const matching = createMemo(() => {
    const id = query().trim().toLowerCase(), required = labels(tags())
    return p.agents.filter(a => (!pool() || a.pool === pool()) && (!unhealthy() || a.healthy === false)
      && (!id || a.id.toLowerCase().includes(id)) && required.every(tag => a.labels?.includes(tag)))
  })
  const start = () => offset() < matching().length ? offset() : 0
  const rows = createMemo(() => matching().slice(start(), start() + pageSize))
  // Bulk shortcuts never select the coordinator's embedded executor.
  const remote = createMemo(() => matching().filter(a => a.id !== "local"))
  const page = createMemo(() => rows().filter(a => a.id !== "local"))
  const checked = createMemo(() => page().filter(a => p.selected.has(a.id)).length)
  const blocked = createMemo(() => p.selected.size ? p.agents.filter(a => p.selected.has(a.id) && a.blockers?.length) : [])
  function PageCheckbox() {
    let box!: HTMLInputElement
    createEffect(() => checked() > 0 && checked() < page().length, partial => { box.indeterminate = partial })
    return <input ref={box} type="checkbox" aria-label="Select remote agents on this page"
      disabled={p.api.disabled() || !page().length} checked={!!page().length && checked() === page().length}
      onChange={e => toggle(page(), e.currentTarget.checked)} />
  }
  function reset() {
    setOffset(0)
    expand("")
    p.select(new Set())
  }
  function toggle(agents: Agent[], on: boolean) {
    const next = new Set(p.selected)
    for (const a of agents) on ? next.add(a.id) : next.delete(a.id)
    p.select(next)
  }
  return <>
    <div class="fleet-bar fleet-filters" onInput={reset}>
      <input type="search" aria-label="Agent ID" placeholder="Find agent" onInput={e => setQuery(e.currentTarget.value)} />
      <select aria-label="Pool" value={pool()} onChange={e => setPool(e.currentTarget.value)}>
        <option value="">All pools</option>
        <For each={p.pools}>{name => <option>{name}</option>}</For>
      </select>
      <input type="search" aria-label="Labels, comma-separated" placeholder="Labels, comma-separated" onInput={e => setTags(e.currentTarget.value)} />
      <label><input type="checkbox" checked={unhealthy()} onChange={e => setUnhealthy(e.currentTarget.checked)} /> Unhealthy only</label>
      <FleetPager count={matching().length} start={start()} move={setOffset} />
    </div>
    <Show when={p.selected.size}>
      <div class="fleet-bar fleet-bulk">
        <details>
          <summary>{p.selected.size} selected</summary>
          <p>{[...p.selected].join(", ")}</p>
        </details>
        <Show when={remote().some(a => !p.selected.has(a.id))}>
          <button onClick={() => toggle(remote(), true)}>Select all {remote().length} remote</button>
        </Show>
        <button onClick={() => p.select(new Set())}>Clear</button>
        <select aria-label="Bulk action" onChange={e => setAction(e.currentTarget.value as Action)}>
          <For each={Object.entries(actions)}>{([value, text]) => <option value={value} selected={action() === value}>{text}</option>}</For>
        </select>
        <button class={action() === "quarantine" ? "cluster-danger" : ""}
          disabled={p.api.disabled() || needsClearance(action()) && !!blocked().length}
          onClick={() => p.api.update(action(), [...p.selected])}>Apply</button>
        <button onClick={p.plan}>Plan selected</button>
        <Show when={blocked().length}>
          <details class="fleet-blocked">
            <summary>Maintenance and quarantine release blockers ({blocked().length})</summary>
            <p>{blocked().map(a => `${a.id}: ${a.blockers!.join(", ")}`).join("\n")}</p>
          </details>
        </Show>
      </div>
    </Show>
    <Show when={rows().length} fallback={<p class="fleet-pad" role="status">{p.agents.length
      ? "No matching agents. Try another ID, pool or label, or clear the health filter."
      : p.api.error() ? "No registered agents to show." : "No agents recorded."}</p>}>
      <table class="fleet-table" aria-label="Agent inventory">
        <thead><tr>
          <th><PageCheckbox /></th>
          <th>Agent / pool</th><th>Health / state</th>
          <th class="fleet-resource">CPU cores</th><th class="fleet-resource">Memory</th><th class="fleet-resource">Disk</th>
          <th class="fleet-tasks">Tasks</th>
        </tr></thead>
        <tbody>
          <For keyed={false} each={rows()}>{a => {
            const open = () => expanded() === a().id
            return <>
              <tr class={open() ? "fleet-open" : ""} data-checked={p.selected.has(a().id) ? "" : undefined}>
                <td><input type="checkbox" aria-label={`Select ${a().id}`} disabled={p.api.disabled()}
                  checked={p.selected.has(a().id)} onChange={e => toggle([a()], e.currentTarget.checked)} /></td>
                <td>
                  <button class="fleet-id" title="Agent details and controls" aria-expanded={open() ? "true" : "false"} onClick={() => expand(open() ? "" : a().id)}>
                    <ChevronRight aria-hidden="true" />{a().id}
                  </button>
                  <p>{[a().pool, a().version].filter(Boolean).join(" · ")}</p>
                </td>
                <td>
                  <small class={a().healthy ? "fleet-good" : a().healthy === false ? "fleet-bad" : ""}>{health(a())}</small>
                  <p class="fleet-state">{a().state || (a().draining ? "draining" : "accepting")}
                    <Show when={a().maintenance && a().blockers?.length}>{n => ` · ${n()} ${n() === 1 ? "blocker" : "blockers"}`}</Show>
                  </p>
                </td>
                <td class="fleet-resource">{cores(a().used.cpuMillis)} / {cores(a().capacity.cpuMillis)}
                  <progress value={a().used.cpuMillis} max={a().capacity.cpuMillis || 1} aria-label={`${a().id} CPU`} />
                </td>
                <td class="fleet-resource">{size(a().used.memory)} / {capacity(a().capacity.memory)}</td>
                <td class="fleet-resource">{size(a().used.disk)} / {capacity(a().capacity.disk)}</td>
                <td class="fleet-tasks">{a().running}</td>
              </tr>
              <Show when={open()}><tr><td class="fleet-expanded" colspan={7}>
                <Details api={p.api} agent={a()} inspect={p.inspect} />
              </td></tr></Show>
            </>
          }}</For>
        </tbody>
      </table>
    </Show>
  </>
}

function Doctor() {
  const [data, setData] = createSignal<Diagnostics>()
  const issues = createMemo(() => data()?.findings?.filter(f => f.level !== "ok").length ?? 0)
  const check = createAction()
  const controller = new AbortController()
  const run = () => check.run(async () => {
    setData(undefined)
    setData(await request<Diagnostics>("/api/doctor", { signal: controller.signal }))
  })
  onSettled(() => { void run() })
  onCleanup(() => controller.abort())
  return <div class="fleet-pad">
    <div class="fleet-bar fleet-checks">
      <strong>Operational checks</strong>
      <Show when={data()?.findings?.length}>
        <small role="status" class={issues() ? "fleet-warning" : "fleet-good"}>
          {issues() ? `${issues()} ${issues() === 1 ? "issue" : "issues"}` : "All passed"}
        </small>
      </Show>
      <button onClick={run} disabled={check.busy()}>{check.busy() ? "Checking…" : "Run again"}</button>
    </div>
    <Show when={check.error()}><div role="alert" class="error">{check.error()}</div></Show>
    <Show when={data()}>{result =>
      <For each={result().findings} fallback={<p>No findings.</p>}>{f => <div class="fleet-finding">
        <small class={f.level === "ok" ? "fleet-good" : f.level === "error" ? "fleet-bad" : "fleet-warning"}>{f.level}</small>
        <div><strong>{f.check}</strong> · {f.detail}
          <Show when={f.remedy}><p><strong>Next step:</strong> {f.remedy}</p></Show>
        </div>
      </div>}</For>
    }</Show>
  </div>
}

export default function FleetPanel(p: { registered: AgentState[] }) {
  const [tab, setTab] = createSignal<{ value: string; handler?: string }>({ value: "inventory" })
  const [selected, select] = createSignal(new Set<string>())
  const api = createFleet(() => tab().value === "inventory")
  const agents = createMemo<Agent[]>(() => api.view() ? api.view()!.agents || [] : p.registered)
  const pools = createMemo(() => [...new Set(agents().map(a => a.pool).filter(Boolean))].sort())
  const unhealthy = createMemo(() => agents().filter(a => a.healthy === false).length)
  let extensionsTab!: HTMLButtonElement, planTab!: HTMLButtonElement
  function inspect(handler: string) {
    setTab({ value: "extensions", handler })
    extensionsTab.focus()
  }
  function refresh() {
    const { value } = tab()
    if (value === "extensions" || value === "resources") setTab({ value })
    void api.refresh()
  }
  return <section class="fleet" aria-labelledby="agents-title">
    <h2 id="agents-title" tabindex="-1">
      <Cpu aria-hidden="true" /> Agents
      <Show when={api.view() && agents().length}>
        <small class={unhealthy() ? "" : "fleet-good"}>{agents().length - unhealthy()} of {agents().length} healthy</small>
      </Show>
      <Show when={unhealthy()}><small class="fleet-bad">{unhealthy()} unhealthy</small></Show>
      <button class="fleet-refresh" aria-label="Refresh fleet" title="Refresh fleet" disabled={api.change.busy()}
        onClick={refresh}><RefreshCw aria-hidden="true" /></button>
    </h2>
    <Show when={api.error()}>{error => <div class="error" role="status">
      {api.view() ? "Fleet data may be stale." : "Fleet unavailable. Showing registered agents only."} {error()}
    </div>}</Show>
    <Show when={api.change.error()}><div class="error" role="alert">{api.change.error()}</div></Show>
    <RolloutProgress api={api} />
    <Tabs.Root class="sheet fleet-panel" value={tab().value} onValueChange={e => { setTab({ value: e.value }); api.poll() }}>
      <Tabs.List aria-label="Fleet tools">
        <Tabs.Trigger value="inventory">Inventory</Tabs.Trigger>
        <Tabs.Trigger value="plan" ref={el => { planTab = el }}>Planner</Tabs.Trigger>
        <Tabs.Trigger value="doctor"><Stethoscope aria-hidden="true" />Doctor</Tabs.Trigger>
        <Tabs.Trigger value="extensions" ref={el => { extensionsTab = el }}>Extensions</Tabs.Trigger>
        <Tabs.Trigger value="resources">Resources</Tabs.Trigger>
      </Tabs.List>
      <Tabs.Content value="inventory">
        <Show when={api.view() || api.error() || agents().length} fallback={<p role="status" class="fleet-pad">Loading agents…</p>}>
          <Inventory agents={agents()} api={api} pools={pools()} selected={selected()} select={select}
            plan={() => { setTab({ value: "plan" }); planTab.focus() }} inspect={inspect} />
        </Show>
      </Tabs.Content>
      <Tabs.Content value="plan">
        <Planner api={api} pools={pools()} selected={selected()} clear={() => select(new Set())} />
      </Tabs.Content>
      <Tabs.Content value="doctor"><Doctor /></Tabs.Content>
      <Tabs.Content value="extensions">
        <Show when={tab().value === "extensions" && tab()} keyed>{snapshot =>
          <Loading fallback={<p role="status" class="fleet-pad">Loading extensions…</p>}>
            <Extensions handler={snapshot.handler} />
          </Loading>
        }</Show>
      </Tabs.Content>
      <Tabs.Content value="resources">
        <Show when={tab().value === "resources" && tab()} keyed>{_ =>
          <Loading fallback={<p role="status" class="fleet-pad">Loading resources…</p>}>
            <Resources />
          </Loading>
        }</Show>
      </Tabs.Content>
    </Tabs.Root>
  </section>
}
