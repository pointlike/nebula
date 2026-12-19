import { createMemo, For, Match, Show, Switch } from "solid-js"
import { ArrowUpRight, ChevronRight, CircleCheck, CircleDot, Info, Timer, TriangleAlert } from "@lucide/solid"
import { dateTime, duration, label, runHref, RunStart, size } from "../model"
import { agentHref, agentsHref, bindingNames, executing, poolHref, workHref, type Snapshot, type Worker } from "./types"
import { AgentStatus, Allocations, createPage, HoldButton, Pager, type AgentView } from "./AgentControls"
import { accepting, holds, platform, safeToStop } from "./agentState"
import { estimate } from "./capacity"

type Detail = AgentView & { agent: Worker; page: string; data: Snapshot }
const timestamp = (at?: number) => at ? dateTime(at) : "—"

function SlotRelease(p: Detail) {
  const next = () => {
    const slots = p.data.capacity?.nextSlotUs
    if (slots && Object.hasOwn(slots, p.agent.id)) return estimate(slots[p.agent.id])
  }
  return <Show when={p.agent.running && accepting(p.agent) && !p.api.disabled()}>
    <div class="ag-release">
      <Timer aria-hidden="true" />
      <div>Estimated slot release <strong>{next() ? `in ${next()}` : "unknown"}</strong>
        <Show when={next()}><p>Based on current assignments. Queued work may take the slot.</p></Show>
      </div>
    </div>
  </Show>
}

function Overview(p: Detail) {
  const a = () => p.agent
  const safe = () => safeToStop(a(), !p.api.disabled())
  const online = () => accepting(a()) && !p.api.disabled()
  return <>
    <div class="ag-safety" role="status" data-level={safe() ? "clear" : online() ? "info" : "warning"}>
      <Switch fallback={<TriangleAlert />}>
        <Match when={safe()}><CircleCheck /></Match>
        <Match when={online()}><Info /></Match>
      </Switch>
      <div>
        <strong>{safe() ? "Safe to stop" : "Not safe to stop"}</strong>
        <Show when={holds(a())}><p>Holds: {holds(a())}</p></Show>
        <Show when={a().problem}><p>{a().problem}</p></Show>
        <Show when={a().blockers?.length}><p>Blockers: {a().blockers?.join(" · ")}</p></Show>
        <p><Switch fallback="Enter maintenance and wait for clearance before stopping this agent.">
          <Match when={p.api.disabled()}>Wait for live fleet and cluster data before stopping this agent.</Match>
          <Match when={!a().connected}>Reconnect to verify outstanding work. Commands may still be running.</Match>
          <Match when={a().pins && (a().quarantined || a().manualDrain)}>A hard hold can prevent pinned workspaces from finishing.</Match>
          <Match when={a().maintenance && a().quarantined}>Resolve the issue and release quarantine before continuing maintenance.</Match>
          <Match when={safe()}>Reconnect and verify health before exiting maintenance.</Match>
          <Match when={a().maintenance}>Wait for all blockers to clear and the state to change to Maintenance.</Match>
        </Switch></p>
        <Show when={p.upgrading.has(a().id)}><p>Advance or abort the active upgrade before exiting maintenance.</p></Show>
      </div>
    </div>
    <Show when={p.api.view()}>
      <div class="ag-actions" role="group" aria-label="Placement controls">
        <HoldButton view={p} agents={[a()]} action={a().maintenance ? "exit" : "enter"} />
        <Show when={!p.local || a().manualDrain}>
          <HoldButton view={p} agents={[a()]} action={a().manualDrain ? "undrain" : "drain"} />
        </Show>
        <Show when={!p.local || a().quarantined}>
          <HoldButton view={p} agents={[a()]} action={a().quarantined ? "release" : "quarantine"} />
        </Show>
      </div>
    </Show>
    <h3>{a().connected === false ? "Last known capacity" : "Allocation"}
      <a class="link" href={agentHref(a().id, "work", p.page)}>{a().connected === false ? "Work" : `${a().running} running`} <ChevronRight /></a>
    </h3>
    <Allocations agents={[a()]} />
    <SlotRelease {...p} />
    <h3>Connection</h3>
    <dl class="ag-facts">
      <div><dt>Health</dt><dd>{a().connected === false ? "Disconnected" : a().healthy == null ? "Unknown" : a().healthy ? "Healthy" : "Unhealthy"}</dd></div>
      <div><dt>Last seen</dt><dd><RunStart at={a().lastSeen} now={p.now} /></dd></div>
      <div><dt>Version</dt><dd>{a().version || "Unknown"}</dd></div>
      <div><dt>Protocol</dt><dd>{a().protocol || "—"}</dd></div>
    </dl>
  </>
}

function AgentWork(p: Detail) {
  const assigned = createMemo(() => p.data.active.filter(w => w.agent === p.agent.id))
  const { items, start, move } = createPage(assigned)
  return <>
    <h3>{assigned().every(executing) ? "Running" : "Assigned"} attempts <small>{assigned().length}</small></h3>
    <SlotRelease {...p} />
    <Pager count={assigned().length} start={start()} move={move} subject="attempt" />
    <For each={items()} keyed={w => w.id} fallback={<p>No active attempts reported.</p>}>{w =>
      <div class="ag-attempt">
        <a href={runHref(w().run, w().invocation)}><strong>{w().pipeline || w().run} / {w().step}</strong><ArrowUpRight /></a>
        <p><a class="link" href={workHref(w())}>{w().queue}</a> · Attempt {w().attempt} · {label(w().state)} · {duration(p.now - w().since, true)}</p>
        <p>{(w().options.resources.cpuMillis || 1000) / 1000} CPU · {size(w().options.resources.memory)} memory · {label(w().priority)} priority</p>
      </div>
    }</For>
    <h3>Outstanding work</h3>
    <dl class="ag-facts">
      <div><dt>Pinned workspaces</dt><dd>{p.agent.pins || 0}</dd></div>
      <div><dt>Pending assignments</dt><dd>{p.agent.pending ?? "—"}</dd></div>
      <div><dt>Unacknowledged receipts</dt><dd>{p.agent.receipts ?? "—"}</dd></div>
    </dl>
  </>
}

function Capabilities(p: { agent: Worker; inspect: (name: string) => void }) {
  const a = () => p.agent
  return <>
    <h3>Labels</h3>
    <div class="ag-chips"><For each={a().labels} fallback="None">{name => <small>{name}</small>}</For></div>
    <h3>Execution</h3>
    <dl class="ag-facts">
      <div><dt>Environment</dt><dd>{a().containerOnly ? "Containers only" : a().container ? "Host and containers" : "Host"}</dd></div>
      <div><dt>Bridge network</dt><dd>{a().network ? "Enabled" : "Disabled"}</dd></div>
      <div><dt>Handlers</dt><dd>{a().handlers?.join(", ") || "None"}</dd></div>
      <Show when={bindingNames(a().bindings)}>{names => <div><dt>Bindings</dt><dd>{names()}</dd></div>}</Show>
      <div><dt>Fingerprint</dt><dd><code>{a().fingerprint || "—"}</code></dd></div>
    </dl>
    <h3>Installed extensions</h3>
    <For each={a().extensions} keyed={bundle => bundle.digest}
      fallback={<p>{a().connected == null ? "Extension data unavailable." : "No extensions installed."}</p>}>{bundle =>
      <div class="ag-attempt"><strong>{bundle().name} · {bundle().version}</strong>
        <div class="ag-chips"><For each={bundle().handlers}>{name =>
          <a class="link" aria-label={`Inspect handler ${name}`} href={agentsHref("extensions")} onClick={() => p.inspect(name)}>{name}</a>
        }</For></div>
        <code>{bundle().digest}</code>
      </div>
    }</For>
  </>
}

function Activity(p: Detail) {
  const events = createMemo(() => [...(p.agent.events || [])].reverse())
  return <>
    <dl class="ag-facts">
      <div><dt>{p.agent.connected ? "Connected since" : "Last connected"}</dt><dd>{timestamp(p.agent.since)}</dd></div>
      <div><dt>Last seen</dt><dd>{timestamp(p.agent.lastSeen)}</dd></div>
      <Show when={p.agent.certExpires}><div><dt>Certificate expires</dt><dd>{timestamp(p.agent.certExpires)}</dd></div></Show>
    </dl>
    <h3>Recent events</h3>
    <For each={events()} keyed={event => event.at} fallback={<p>No recent events.</p>}>{event =>
      <div class="ag-event">
        <CircleDot /><div><strong>{label(event().kind)}</strong><p>{event().reason}</p></div>
        <RunStart at={event().at} now={p.now} />
      </div>
    }</For>
  </>
}

export function AgentInspector(p: Detail & { tab: string; inspect: (name: string) => void }) {
  return <div class="ag-inspector">
    <div class="ag-context"><AgentStatus agent={p.agent} />
      <Show when={p.agent.pool} fallback="No pool">{name => <a class="link" href={poolHref(name())}>{name()}</a>}</Show> · {platform(p.agent)}
    </div>
    <nav class="subnav" aria-label="Agent details">
      <For each={["", "work", "capabilities", "activity"]}>{tab =>
        <a href={agentHref(p.agent.id, tab, p.page)} aria-current={p.tab === tab ? "page" : undefined}>{label(tab || "overview")}</a>
      }</For>
    </nav>
    <Switch fallback={<Overview {...p} />}>
      <Match when={p.tab === "work"}><AgentWork {...p} /></Match>
      <Match when={p.tab === "capabilities"}><Capabilities agent={p.agent} inspect={p.inspect} /></Match>
      <Match when={p.tab === "activity"}><Activity {...p} /></Match>
    </Switch>
  </div>
}
