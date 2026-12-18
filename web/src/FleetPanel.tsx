import { createMemo, createSignal, For, lazy, Loading, onCleanup, onSettled, Show } from "solid-js"
import { ChevronRight, CircleCheck, TriangleAlert, Wrench } from "@lucide/solid"
import { createAction, request, RunStart } from "./model"
import { type Agent, type Diagnostics as DoctorResult, type FleetAPI } from "./fleet"
import { Planner } from "./FleetPlan"
import { agentHref } from "./cluster/types"
import { Badge } from "./cluster/ui"
import { AgentStatus, Allocations, createPage, Pager } from "./cluster/AgentControls"
import { accepting, coverage, holds, safeToStop, unique } from "./cluster/agentState"
import "./fleet.css"

const Extensions = lazy(() => import("./Extensions"))
const Resources = lazy(() => import("./Resources"))

type Props = { agents: Agent[]; api: FleetAPI }

function Removal(p: Props & { ids: Set<string>; select: (ids: Set<string>) => void }) {
  const { start, items, move } = createPage(() => p.agents)
  const impact = createMemo(() => coverage(p.agents, p.ids))
  function toggle(id: string) {
    const next = new Set(p.ids)
    if (next.has(id)) next.delete(id)
    else next.add(id)
    p.select(next)
  }
  return <section class="sheet ag-panel" aria-label="Removal impact">
    <h2>Removal impact <small>Read only</small></h2>
    <p>Choose agents to see which pools, labels, handlers and bindings would lose their last available provider.</p>
    <div class="ag-chips">
      <For each={items()} keyed={a => a.id}>{a =>
        <label><input type="checkbox" checked={p.ids.has(a().id)} onChange={() => toggle(a().id)} />{a().id}</label>
      }</For>
      <Show when={p.ids.size}><button class="link" onClick={() => p.select(new Set())}>Clear ({p.ids.size})</button></Show>
      <Pager count={p.agents.length} start={start()} move={move} subject="removal" />
    </div>
    <Show when={p.ids.size && !p.api.disabled()}>
      <div class="ag-impact" role="status">
        <strong>{impact().count} accepting work after removal</strong>
        <Show when={impact().warnings.length} fallback={<p>All currently available pools, labels, handlers and bindings retain coverage.</p>}>
          <For each={impact().warnings}>{([name, lost]) =>
            <p><TriangleAlert />{name} without a provider: {lost.join(", ")}</p>
          }</For>
        </Show>
      </div>
    </Show>
  </section>
}

export function Maintenance(p: Props & {
  selected: Set<string>; clear: () => void; local: boolean; removal: Set<string>; preview: (ids: Set<string>) => void
}) {
  const held = createMemo(() => p.agents.filter(holds))
  const { start, items, move } = createPage(held)
  return <>
    <h2><Wrench />Active holds <small>{held().length}</small>
      <Pager count={held().length} start={start()} move={move} subject="hold" />
    </h2>
    <div class="cx-table">
      <For each={items()} keyed={a => a.id} fallback={<p class="ag-empty">{p.api.disabled()
        ? "Live hold information unavailable." : "No active holds. Open an agent to enter maintenance."}</p>}>{a =>
        <a class="cx-row ag-check" href={agentHref(a().id, "", "maintenance")}>
          <div><strong>{a().id}</strong><p>{holds(a())}</p></div>
          <AgentStatus agent={a()} />
          <p>{safeToStop(a(), !p.api.disabled()) ? "Safe to stop" : `Not safe to stop${a().blockers?.length ? ` · ${a().blockers?.join(", ")}` : ""}`}</p>
          <ChevronRight />
        </a>
      }</For>
    </div>
    <Show when={!p.local && p.api.view()}>
      <Removal api={p.api} agents={p.agents} ids={p.removal} select={p.preview} />
      <h2>Maintenance and upgrade planner</h2>
      <div class="sheet fleet">
        <Planner api={p.api} pools={unique(p.agents.map(a => a.pool))} selected={p.selected} clear={p.clear} />
      </div>
    </Show>
  </>
}

function Doctor() {
  const [data, setData] = createSignal<DoctorResult>()
  const issues = createMemo(() => data()?.findings?.filter(f => f.level !== "ok").length ?? 0)
  const check = createAction()
  const controller = new AbortController()
  const run = () => check.run(async () => {
    setData(undefined)
    setData(await request<DoctorResult>("/api/doctor", { signal: controller.signal }))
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

// Each tab groups the current snapshot in one pass, including offline
// providers. Only connected agents contribute to pool capacity.
function groups(agents: Agent[], keys: (a: Agent) => string[]) {
  const result = new Map<string, Agent[]>()
  for (const agent of agents) {
    for (const name of keys(agent)) {
      if (!result.has(name)) result.set(name, [])
      result.get(name)!.push(agent)
    }
  }
  return [...result].sort(([a], [b]) => a.localeCompare(b))
}

function Providers(p: { agents: Agent[]; handlers?: boolean }) {
  const rows = createMemo(() => groups(p.agents, a => p.handlers ? a.handlers || [] : [a.version || "Unknown"]))
  const { start, items, move } = createPage(rows)
  return <Show when={rows().length}>
    <h2>{p.handlers ? "Handler providers" : "Agent versions"}
      <Pager count={rows().length} start={start()} move={move} subject={p.handlers ? "handler group" : "version"} />
    </h2>
    <div class="cx-table">
      <For each={items()} keyed={group => group[0]}>{group => {
        const ready = createMemo(() => group()[1].filter(accepting).length)
        const providers = createPage(() => group()[1])
        return <div class="cx-row ag-providers">
          <strong>{group()[0]}</strong>
          <Show when={p.handlers}><Badge tone={ready() ? "green" : "amber"}>{ready()} available</Badge></Show>
          <div class="ag-chips">
            <For each={providers.items()} keyed={a => a.id}>{a =>
              <a class="link" href={agentHref(a().id, "capabilities", p.handlers ? "extensions" : "diagnostics")}>{a().id}</a>
            }</For>
            <Pager count={group()[1].length} start={providers.start()} move={providers.move} subject={`${group()[0]} provider`} />
          </div>
        </div>
      }}</For>
    </div>
  </Show>
}

export function Diagnostics(p: Props & { now: number }) {
  const problems = createMemo(() => p.agents.filter(a => !a.connected || !a.healthy || a.problem || a.pending || a.receipts))
  const { start, items, move } = createPage(problems)
  return <>
    <Show when={p.api.view()}>
      <h2>Connection and health <small>{problems().length} {problems().length === 1 ? "needs" : "need"} attention</small>
        <Pager count={problems().length} start={start()} move={move} subject="health" />
      </h2>
      <div class="cx-table">
        <For each={items()} keyed={a => a.id} fallback={
          <p class="ag-empty"><Show when={p.agents.length && !p.api.disabled()} fallback="No current findings.">
            <CircleCheck />All agents connected and healthy.
          </Show></p>
        }>{a =>
          <a class="cx-row ag-check" href={agentHref(a().id, "activity", "diagnostics")}>
            <div><strong>{a().id}</strong><p>Seen <RunStart now={p.now} at={a().lastSeen} /></p></div>
            <AgentStatus agent={a()} />
            <p>{a().problem || a().blockers?.join(" · ") || "Check the connection and agent logs."}</p>
            <ChevronRight />
          </a>
        }</For>
      </div>
    </Show>
    <h2>Doctor</h2>
    <div class="sheet fleet"><Doctor /></div>
    <Show when={p.api.view()}><Providers agents={p.agents} /></Show>
  </>
}

function Reservations(p: { agents: Agent[] }) {
  const pools = createMemo(() => groups(p.agents, a => [a.pool || "No pool"]))
  const { start, items, move } = createPage(pools)
  return <>
    <h2>Scheduler reservations <Pager count={pools().length} start={start()} move={move} subject="pool" /></h2>
    <p>Allocated and reserved capacity on connected agents. An unlimited resource has no bar.</p>
    <div class="ag-pools">
      <For each={items()} keyed={group => group[0]}>{group => {
        const agents = createMemo(() => group()[1].filter(a => a.connected))
        return <section class="sheet ag-panel">
          <h2>{group()[0]} <small>{agents().length} connected</small></h2>
          <Show when={agents().length} fallback={<p>No connected agents.</p>}><Allocations agents={agents()} /></Show>
        </section>
      }}</For>
    </div>
  </>
}

export function FleetPanel(p: Props & { extensions: boolean; refresh: { handler?: string } }) {
  return <>
    <div class="sheet fleet">
      <Show when={p.refresh} keyed>{snapshot =>
        <Loading fallback={<p role="status" class="fleet-pad">Loading {p.extensions ? "extensions" : "resources"}…</p>}>
          <Show when={p.extensions} fallback={<Resources />}><Extensions handler={snapshot.handler} /></Show>
        </Loading>
      }</Show>
    </div>
    <Show when={p.api.view()}>
      <Show when={p.extensions} fallback={<Reservations agents={p.agents} />}><Providers agents={p.agents} handlers /></Show>
    </Show>
  </>
}
