import { createEffect, createMemo, createSignal, createStore, Show, reconcile } from "solid-js"
import { Tabs } from "./Tabs"
import {
  Boxes, CalendarDays, ChartNoAxesGantt, ChartSpline, CheckCheck, Clock3, CornerLeftUp, GitFork,
  History, Link2, Network, Radio, SquareTerminal, Zap,
} from "@lucide/solid"
import { dateTime, deadline, Detail, elapsed, Log, recoveryCount, request, Run, runHref, Status, Step, stepStatus, time } from "./model"
import { Graph } from "./Graph"
import { createLineage, Lineage } from "./Lineage"
import { analysisHref } from "./insightRoutes"
import { RunActions } from "./Launch"
import { key, post, type Catalog } from "./catalog"
import type { Me } from "./session"
import { artifacts, Artifacts, Inspector, Logs, RunArtifacts } from "./Views"
import { Timeline } from "./Timeline"
import "./run.css"

export function RunView(p: { id: string; run: Run; invocation?: number; now: number; coordinator?: boolean; runner?: boolean; catalog?: Catalog; me?: Me }) {
  const [detail, setDetail] = createStore<Detail>({ status: "", invocations: [] })
  const limit = 200
  const [offset, setOffset] = createSignal(0)
  const [logs, setLogs] = createSignal<Log[]>([])
  const [error, setError] = createSignal("")
  const [tab, setTab] = createSignal("Graph")
  const [selected, setSelected] = createSignal<number>()
  const [canceling, setCanceling] = createSignal(false)
  const [resuming, setResuming] = createSignal(false)
  const id = encodeURIComponent(p.id)
  const nodes = () => detail.invocations || []
  const graphNodes = createMemo(() => nodes().filter(n => n.kind !== "pipeline" || n.parent))
  const timed = createMemo(() => nodes().filter(n => n.kind === "step" || n.kind === "timer" || n.kind === "signal" || n.kind === "child"))
  const count = () => detail.totals?.count ?? 0
  const paged = () => count() > limit
  const lineage = createLineage(p.id)
  // Discover parent and causal links once. Recheck on child waits and run
  // transitions, including children outside the current invocation window.
  const lineagePhase = createMemo(() => {
    if (!detail.status) return
    const registered = timed().some(n => n.kind === "child" && n.status !== "pending")
    return registered || paged() ? detail.status : "initial"
  })
  createEffect(() => [lineagePhase(), !p.coordinator || p.me] as const, ([phase, authorized]) => {
    if (phase && authorized) void lineage.refresh()
  })
  const showLineage = () => lineage.visible() || tab() === "Lineage"
  const canReadLogs = () => !p.coordinator || !!detail.canReadLogs
  const canReadPreviews = () => !p.coordinator || !!detail.canReadPreviews
  const canReadArtifacts = () => !p.coordinator || !!detail.canReadArtifacts
  const pipe = createMemo(() => p.catalog?.pipelines.find(item => key(item) === key(p.run)))
  const permissions = () => p.catalog?.permissions?.[key(p.run)]
  const [allArtifacts, setArtifacts] = createSignal<ReturnType<typeof artifacts>>([])
  const [names, setNames] = createSignal<string[]>([])
  const items = createMemo(() => !canReadArtifacts() || !canReadPreviews() ? [] : paged() ? allArtifacts() : artifacts(nodes(), detail))
  const page = (offset: number) => { setSelected(undefined); setOffset(offset) }
  function select(id: number) {
    if (id) setOffset(Math.floor((id - 1) / limit) * limit)
    setSelected(id)
  }
  function inspect(id: number) { setTab("Graph"); select(id) }
  createEffect(() => p.invocation, invocation => {
    if (invocation) inspect(invocation)
    else page(0)
  })
  const active = createMemo(() => {
    if (selected() !== undefined) return selected()
    const list = timed()
    const unknown = list.filter(n => stepStatus(n, detail) === "unknown")
    return (unknown.find(n => n.recovery !== "repeat" || n.recoveries || (n.agent && n.agent !== "local")) || unknown[0] ||
      list.find(n => n.status === "failed") || list.find(n => n.status === "running") ||
      list.find(n => n.status === "waiting" && n.deadline === p.run.wakeAt) ||
      list.find(n => n.status === "waiting" && (n.kind === "signal" || n.kind === "child")) ||
      list.find(n => n.recoveries) ||
      list.reduce<Step | undefined>((a, n) => !a || (a.durationUs || 0) < (n.durationUs || 0) ? n : a, undefined))?.id
  })
  let cursor = 0
  createEffect(() => (!canReadLogs() && tab() === "Logs") || (!canReadArtifacts() && tab() === "Artifacts"), hidden => {
    if (hidden) setTab("Graph")
  })
  createEffect(() => canReadLogs() && tab() === "Logs" && paged() && logs().length && names().length < count() && count(), needed => {
    if (!needed) return
    const controller = new AbortController()
    request<string[]>(`/api/run?id=${id}&view=names`, { signal: controller.signal })
      .then(data => { if (!controller.signal.aborted) setNames(data) })
      .catch(err => { if (!controller.signal.aborted) setError(err.message) })
    return () => controller.abort()
  })
  createEffect(() => {
    const { version, heartbeat, status } = p.run
    if (p.coordinator && !p.me) return
    if (version || heartbeat || status) return { offset: offset(), version, heartbeat, status }
  }, change => {
    if (!change) return
    const url = `/api/run?id=${id}&limit=${limit}&offset=${change.offset}`
    const controller = new AbortController()
    request<Detail>(url, { signal: controller.signal }).then(data => {
      if (!controller.signal.aborted) {
        setDetail(reconcile(data))
        if (data.totals && (selected() ?? 0) > data.totals.count) page(0)
        setError("")
      }
    }).catch(err => { if (!controller.signal.aborted) setError(err.message) })
    return () => controller.abort()
  })
  createEffect(() => !p.coordinator && tab() === "Artifacts" && paged() && p.run.version, version => {
    if (!version) return
    const controller = new AbortController()
    request<Detail>(`/api/run?id=${id}&view=artifacts&version=${version}`, { signal: controller.signal })
      .then(data => { if (!controller.signal.aborted) setArtifacts(artifacts(data.invocations || [], data)) })
      .catch(err => { if (!controller.signal.aborted) setError(err.message) })
    return () => controller.abort()
  })
  createEffect(() => canReadLogs() && p.run.logCursor, next => {
    if (next === false) { cursor = 0; setLogs([]); setNames([]); return }
    if (next <= cursor) return
    const controller = new AbortController()
    request<{ cursor: number; logs: Log[] }>(`/api/logs?id=${id}&after=${cursor}`, { signal: controller.signal })
      .then(data => {
        if (controller.signal.aborted) return
        cursor = data.cursor
        setLogs(prev => [...prev, ...data.logs])
      }).catch(err => { if (!controller.signal.aborted) setError(err.message) })
    return () => controller.abort()
  })
  async function cancel() {
    if (!confirm(`Cancel ${p.run.id}? This run cannot be resumed.`)) return
    setCanceling(true)
    try {
      await request(`/api/cancel?id=${id}`, { method: "POST", headers: { "X-Nebula-Action": "cancel" } })
    } catch (e) {
      setError((e as Error).message)
      setCanceling(false)
    }
  }
  async function resume() {
    setResuming(true)
    try {
      await post("/api/resume", {id: p.id, version: p.run.version})
    } catch (e) {
      setError((e as Error).message)
    } finally { setResuming(false) }
  }
  return <>
    <section class="summary">
      <div class="title">
        <h1>{p.run.name || p.run.id}</h1><Status value={p.run.status} badge />
        <Show when={p.coordinator && detail.canResume && p.run.status === "interrupted" && detail.status === "interrupted" && detail.totals?.canResume !== false}>
          <button disabled={resuming()} onClick={resume}>Resume</button>
        </Show>
        <Show when={(!p.coordinator || detail.canCancel) && (p.run.status === "waiting" || (p.run.status === "running" && p.run.heartbeat))}>
          <button class="cancel" disabled={p.run.canceling || canceling()} onClick={cancel}>
            {p.run.canceling || canceling() ? "Canceling…" : "Cancel run"}
          </button>
        </Show>
      </div>
      <Show when={p.coordinator && p.run.revision}>
        <RunActions run={p.run} admin={!p.runner} pipe={pipe()} />
      </Show>
      <Show when={p.coordinator && detail.status}>
        <div class="metrics run-access">
          <Show when={detail.actor}><span>Actor <strong>{detail.actor}</strong></span></Show>
          <Show when={detail.origin}><span>Origin <strong>{detail.origin}</strong></span></Show>
          <Show when={detail.runAs}><span>Run as <strong>{detail.runAs}</strong></span></Show>
          <a href="#@access">Access: {["view", canReadLogs() && "logs", canReadPreviews() && "previews", canReadArtifacts() && "artifacts",
            detail.canCancel && "cancel", detail.canResume && "resume", permissions()?.includes("signal") && "signal"].filter(Boolean).join(", ")}</a>
        </div>
      </Show>
      <div class="metrics">
        <Show when={lineage.parent()}>{parent =>
          <a class="link parent-run" href={runHref(parent().id, parent().invocation)} title={parent().id}>
            <CornerLeftUp />Parent run <strong>{parent().name || parent().id}</strong>
          </a>
        }</Show>
        <Show when={detail.totals?.waiting}>{count =>
          <span><Radio />{count() === 1 ? "Waiting for signal" : `Waiting for ${count()} signals`}</span>
        }</Show>
        <Show when={deadline(p.run.wakeAt)}>{at =>
          <span><Clock3 />{at() <= p.now ? "Due since" : "Next deadline"} {dateTime(at())}</span>
        }</Show>
        <Show when={p.run.startedAt}>{at => <>
          <span><Clock3 />{elapsed(p.run, p.now)}</span>
          <span><CalendarDays />{new Date(at() / 1000).toLocaleDateString(undefined, { dateStyle: "medium" })}, {time(at())}</span>
        </>}</Show>
        <Show when={detail.totals?.steps}>
          <span><CheckCheck />{detail.totals?.passed} / {detail.totals?.steps} steps passed</span>
        </Show>
        <Show when={detail.totals?.cached}>{n => <span><Zap />{n()} cached</span>}</Show>
        <Show when={detail.totals?.recoveries}>{n => <span><History />{recoveryCount(n())} scheduled</span>}</Show>
        <Show when={paged() && detail.totals?.issue}>{issue =>
          <button class="link" onClick={() => inspect(issue())}>Inspect issue #{issue()}</button>
        }</Show>
        <Show when={!p.runner}><a class="link" href={analysisHref(p.id)}><ChartSpline />Run analysis</a></Show>
      </div>
      <Show when={error() || detail.error || p.run.status === "interrupted"}>
        <div class="error" role="status">{error() || detail.error || <>
          No recent heartbeat.
          <Show when={detail.totals?.unknown}>{n => <>
            {" "}{n()} dispatched {n() === 1 ? "step has an unknown outcome" : "steps have unknown outcomes"}.
          </>}</Show>
        </>}</div>
      </Show>
    </section>
    <Tabs.Root class="workspace" value={tab()} onValueChange={e => setTab(e.value)}>
      <Tabs.List>
        <Tabs.Trigger value="Graph"><Network />Graph</Tabs.Trigger>
        <Show when={showLineage()}>
          <Tabs.Trigger value="Lineage">
            <Show when={lineage.relatedOnly()} fallback={<><GitFork />Lineage</>}><Link2 />Related runs</Show>
            <Show when={lineage.total()}>{total =>
              <small title="Completed child runs" aria-label={`${lineage.page.completed ?? 0} of ${total()} child runs complete`}>
                {lineage.page.completed ?? 0} / {total()}
              </small>
            }</Show>
          </Tabs.Trigger>
        </Show>
        <Tabs.Trigger value="Timeline"><ChartNoAxesGantt />Timeline</Tabs.Trigger>
        <Show when={canReadLogs()}><Tabs.Trigger value="Logs"><SquareTerminal />Logs</Tabs.Trigger></Show>
        <Show when={canReadArtifacts()}>
          <Tabs.Trigger value="Artifacts"><Boxes />Artifacts<Show when={!p.coordinator && (!paged() || tab() === "Artifacts")}><small>{items().length}</small></Show></Tabs.Trigger>
        </Show>
      </Tabs.List>
      <Show when={paged() && (tab() === "Graph" || tab() === "Timeline")}>
        <div class="history-pager">
          <button disabled={!offset()} onClick={() => page(offset() - limit)}>Previous</button>
          <label>{offset()+1}–{Math.min(count(), offset()+limit)} of {count()}{" "}
            <input type="number" aria-label="Go to invocation" placeholder="Go to #" min="1" max={count()}
              onChange={e => {
                const n = e.currentTarget.valueAsNumber
                if (Number.isInteger(n) && n > 0 && n <= count()) select(n)
                e.currentTarget.value = ""
              }} />
          </label>
          <button disabled={offset()+limit >= count()} onClick={() => page(offset() + limit)}>Next</button>
        </div>
      </Show>
      <Tabs.Content value="Graph">
        <Graph nodes={graphNodes()} now={p.now} run={detail} selected={active()} focus={selected()} select={select} />
      </Tabs.Content>
      <Show when={showLineage()}>
        <Tabs.Content value="Lineage"><Lineage data={lineage} inspect={inspect} /></Tabs.Content>
      </Show>
      <Tabs.Content value="Timeline">
        <Timeline nodes={timed()} now={p.now} run={detail} selected={active()} select={select} />
      </Tabs.Content>
      <Show when={canReadLogs()}><Tabs.Content value="Logs"><Logs logs={logs()} nodes={nodes()} names={names()} /></Tabs.Content></Show>
      <Show when={canReadArtifacts()}>
        <Tabs.Content value="Artifacts">
          <Show when={p.coordinator} fallback={<Artifacts items={items()} />}>
            <Show when={tab() === "Artifacts"}><RunArtifacts id={p.id} previews={items()} /></Show>
          </Show>
        </Tabs.Content>
      </Show>
      <Show when={["Graph", "Timeline"].includes(tab()) && nodes().find(n => n.id === active())} keyed>{node =>
        <Inspector node={node} nodes={nodes()} values={canReadPreviews() ? detail.values?.[node.id] : undefined}
          logs={canReadLogs() ? logs() : undefined} canReadPreviews={canReadPreviews()} now={p.now} run={detail}
          signalRun={p.coordinator && (!p.runner || permissions()?.includes("signal")) ? p.id : undefined}
          close={() => select(0)} select={select} />
      }</Show>
    </Tabs.Root>
  </>
}
