import { createMemo, createSignal, For, Match, Show, Switch } from "solid-js"
import { Activity, ChevronDown, Network, RefreshCw } from "@lucide/solid"
import { createFleet, type Agent } from "../fleet"
import { Diagnostics, FleetPanel, Maintenance } from "../FleetPanel"
import { RolloutProgress } from "../FleetPlan"
import { label } from "../model"
import { HeaderActions } from "../PageHeader"
import { agentsHref, type View } from "./types"
import { Inspector } from "./Inspector"
import { AgentInfrastructure } from "./AgentInfrastructure"
import { AgentInspector } from "./AgentInspector"
import { AgentInventory, createInventory } from "./AgentInventory"
import { upgradeBatch } from "./agentState"
import "./agents.css"

const tools = ["diagnostics", "extensions", "resources"]
const pages = ["", "maintenance", ...tools]
type Props = View & { tab: string; selected: string; detail: string; close: () => void; memory: Map<string, unknown> }

export function Agents(p: Props) {
  const api = createFleet(() => p.stale || p.busy)
  const agents = createMemo<Agent[]>(() => {
    const fleet = api.view()
    return fleet ? fleet.agents || [] : p.data.agents
  })
  const local = createMemo(() => agents().length === 1 && agents()[0].id === "local")
  const selected = createMemo(() => p.selected ? agents().find(a => a.id === p.selected) : undefined)
  const upgrading = createMemo(() => upgradeBatch(api.view()?.rollout))
  const list = createInventory(p.memory, agents, () => !api.disabled())
  const [infra, toggle] = createSignal(!!p.memory.get("agents.infrastructure"))
  // Previewing removal must never change the inventory's actionable IDs.
  const [removal, preview] = createSignal(new Set<string>())
  const [module, reload] = createSignal<{ handler?: string }>({})
  const tab = () => pages.includes(p.tab) ? p.tab : ""
  const tool = () => tools.includes(tab()) ? tab() : ""
  const loading = () => !api.view() && !api.error()
  function refresh() {
    if (tab() === "extensions" || tab() === "resources") reload({})
    void api.refresh()
    p.refresh()
  }
  function Warnings() {
    return <>
      <Show when={api.error()}>{error => <div class="cx-error error" role="status">
        {api.view() ? "Fleet data may be stale." : "Fleet unavailable. Showing registered agents only."} {error()}
      </div>}</Show>
      <Show when={api.change.error()}><div class="cx-error error" role="alert">{api.change.error()}</div></Show>
    </>
  }
  return <>
    <div class="catalog scroll"><div class="catalog-body cluster">
      <div class="ag-page">
        <h1 class="sr-only">Agents</h1>
        <HeaderActions>
          <a class="icon ag-system" aria-label="System metrics" title="System metrics" href="#@insights/system"><Activity /></a>
          <button class="icon" aria-label="Refresh fleet" title="Refresh fleet" disabled={api.change.busy() || p.busy}
            onClick={refresh}><RefreshCw /></button>
        </HeaderActions>
        <nav class="subnav" aria-label="Agent tools">
          <For each={pages}>{item =>
            <a href={agentsHref(item)} aria-current={tab() === item ? "page" : undefined}
              onClick={() => { if (item === "extensions") reload({}) }}>{label(item || "inventory")}</a>
          }</For>
          <label class="ag-tool-picker" data-active={tool() || undefined}>
            {label(tool() || "more")} <ChevronDown />
            <select aria-label="More agent tools" value={tool()} onChange={e => {
              reload({})
              location.hash = agentsHref(e.currentTarget.value)
            }}>
              <option value="" disabled>More</option>
              <For each={tools}>{t => <option value={t}>{label(t)}</option>}</For>
            </select>
          </label>
          <div class="ag-toolbar">
            <Show when={local()}><span class="hint">Local executor</span></Show>
            <button aria-label="Infrastructure" title="Infrastructure" aria-expanded={infra() ? "true" : "false"} onClick={() => {
              p.memory.set("agents.infrastructure", !infra())
              toggle(!infra())
            }}><Network /><span>Infrastructure</span><ChevronDown /></button>
          </div>
        </nav>
        <Show when={infra()}><AgentInfrastructure data={p.data} /></Show>
        <Warnings />
        <Show when={api.view()?.rollout}>
          <div class="fleet"><RolloutProgress api={api} /></div>
        </Show>
        <Switch fallback={
          <Show when={!loading() || agents().length} fallback={<p role="status">Loading agents…</p>}>
            <AgentInventory {...p} api={api} local={local()} upgrading={upgrading()}
              agents={agents()} list={list} preview={() => preview(list.ids())} />
          </Show>
        }>
          <Match when={tab() === "maintenance"}>
            <Maintenance api={api} agents={agents()} local={local()} selected={list.ids()} clear={list.clear}
              removal={removal()} preview={preview} />
          </Match>
          <Match when={tab() === "diagnostics"}><Diagnostics api={api} agents={agents()} now={p.now} /></Match>
          <Match when={tab() === "extensions" || tab() === "resources"}>
            <FleetPanel api={api} agents={agents()} extensions={tab() === "extensions"} refresh={module()} />
          </Match>
        </Switch>
      </div>
    </div></div>
    <Inspector open={p.selected} title={p.selected} agent close={p.close}>
      <Warnings />
      <Show when={p.stale}><p class="cx-error error" role="status">Cluster data may be stale. Controls are disabled.</p></Show>
      <Show when={!loading()} fallback={<p role="status">Loading agent…</p>}>
        <Show when={selected()} fallback={<p role="status">This agent is unavailable in the current inventory.</p>}>{a =>
          <AgentInspector {...p} api={api} agent={a()} local={local()} upgrading={upgrading()}
            page={tab()} tab={p.detail} inspect={handler => reload({ handler })} />
        }</Show>
      </Show>
    </Inspector>
  </>
}
