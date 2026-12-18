import { createEffect, createMemo, createSignal, createStore, mapArray, onCleanup, onSettled, reconcile, Show, untrack } from "solid-js"
import {
  Boxes, CalendarDays, ChartNoAxesGantt, ChartSpline, ChevronLeft, ChevronRight, CornerLeftUp,
  GitFork, History, Link2, List, Network, SquareTerminal, Zap,
} from "@lucide/solid"
import { CopyButton, Detail, label, Log, recoveryCount, request, Run, runHref, runPhase, Status, Step, stepStatus, time } from "./model"
import { RunActivity, RunTiming } from "./RunPhase"
import type { Destination } from "./Navigation"
import { Graph } from "./Graph"
import { createLineage, Lineage } from "./Lineage"
import { analysisHref } from "./insightRoutes"
import { RunActions } from "./RunActions"
import { key, post, type Catalog } from "./catalog"
import type { Me } from "./session"
import { ownsKeyboard } from "./keyboard"
import { Tabs } from "./Tabs"
import { Inspector } from "./Inspector"
import { Logs } from "./Logs"
import { artifacts, Artifacts, RunArtifacts } from "./Artifacts"
import { Steps, Timeline } from "./Timeline"
import "./run.css"

type Props = {
  id: string; run: Run; invocation?: number; now: number; coordinator?: boolean; runner?: boolean
  catalog?: Catalog; me?: Me; pages: Destination[]
}
const limit = 200
const windowOf = (id?: number) => id ? Math.floor((id - 1) / limit) * limit : 0

// A policy refresh can replace the session without changing the user name,
// run version or log cursor. Dispose the old requests and protected views too.
export function RunView(p: Props) {
  return <Show keyed when={!p.coordinator || p.me}>{_ => <RunWorkspace {...p} />}</Show>
}

function RunWorkspace(p: Props) {
  const id = encodeURIComponent(p.id)
  const [detail, setDetail] = createStore<Detail>({ status: "", invocations: [] })
  // Keep the header, signals and graph on one snapshot while a newer
  // summary triggers a detail read. Use the summary during initial load.
  const state = () => detail.status ? detail : p.run
  // A fresh worker snapshot can be newer than the last browser clock tick.
  const now = () => Math.max(p.now, detail.timingAt ?? 0)
  const [logs, setLogs] = createSignal<Log[]>([])
  const [names, setNames] = createSignal<string[]>([])
  const [allArtifacts, setArtifacts] = createSignal<ReturnType<typeof artifacts>>([])
  const [error, setError] = createSignal("")
  const [retry, refresh] = createSignal(0)
  const [tab, setTab] = createSignal("Graph")
  const [search, setSearch] = createSignal("")
  const [selected, setSelected] = createSignal<number | undefined>(() => p.invocation)
  const [closedPage, setClosedPage] = createSignal<number>()
  const [focus, refocus] = createSignal(0)
  const [canceling, setCanceling] = createSignal(false)
  const [resuming, setResuming] = createSignal(false)
  const execution = () => tab() === "Graph" || tab() === "Timeline" || tab() === "Steps"
  const canReadLogs = () => !p.coordinator || !!detail.canReadLogs
  const canReadPreviews = () => !p.coordinator || !!detail.canReadPreviews
  const canReadArtifacts = () => !p.coordinator || !!detail.canReadArtifacts
  const pipe = createMemo(() => p.catalog?.pipelines.find(item => key(item) === key(p.run)))
  const permissions = () => p.catalog?.permissions?.[key(p.run)]

  // The URL pins explicit selections. Otherwise follow the run-wide issue,
  // even when a new failure belongs to a different invocation window.
  const count = () => detail.totals?.count ?? 0
  const paged = () => count() > limit
  const offset = createMemo(() => selected() ? windowOf(selected()) : closedPage() ?? windowOf(detail.totals?.issue))
  const ready = () => !!detail.status && (!detail.invocations?.length || detail.invocations[0].id === offset() + 1)
  const nodes = createMemo(() => ready() && detail.invocations || [])
  // The run header represents the root pipeline unless directly linked.
  const pinnedRoot = createMemo(() => {
    const node = nodes()[(selected() || 0) - offset() - 1]
    return node?.kind === "pipeline" && !node.parent ? node.id : undefined
  })
  const visible = createMemo(() => nodes().filter(n => n.kind !== "pipeline" || n.parent || n.id === pinnedRoot()))
  const timed = createMemo(() => visible().filter(n => n.kind !== "pipeline" && n.kind !== "join"))
  const failed = createMemo(() => timed().filter(n => n.status === "failed"))
  const issue = () => detail.totals?.issue || failed()[0]?.id
  const recovery = createMemo(() => timed().find(n => n.recoveries))
  const active = createMemo(() => {
    if (selected()) return selected()
    if (closedPage() !== undefined) return
    if (issue()) return issue()
    const list = timed()
    return (list.find(n => stepStatus(n, detail) === "unknown") ||
      list.find(n => n.status === "running") ||
      list.find(n => n.status === "waiting" && n.deadline === detail.wakeAt) ||
      list.find(n => n.status === "waiting" && (n.kind === "signal" || n.kind === "child")) ||
      recovery() || list.find(n => n.status === "dispatched" || n.status === "ready") ||
      list.reduce<Step | undefined>((a, n) => !a || (a.durationUs || 0) < (n.durationUs || 0) ? n : a, undefined) ||
      visible()[0])?.id
  })
  const current = createMemo(() => nodes()[(active() || 0) - offset() - 1])
  const items = createMemo(() => {
    if (!canReadArtifacts() || !canReadPreviews()) return []
    // Only standalone has a run-wide previews endpoint. For coordinator
    // downloads, match the export index against producers on this page.
    return paged() && !p.coordinator ? allArtifacts() : artifacts(nodes(), detail)
  })

  const query = createMemo(() => tab() === "Steps" ? search().trim().toLowerCase() : "")
  // Reuse each row's search text across keystrokes and live updates to other steps.
  const searchTerms = mapArray(visible, n => createMemo(() => [
    `#${n.id}`, n.name, n.handler, n.kind, label(stepStatus(n, detail)), n.agent, n.childId,
    n.recoveries && "recovery", n.cache?.status === "hit" && "cached",
  ].filter(Boolean).join(" ").toLowerCase()))
  const filtered = createMemo(() => {
    const q = query()
    if (!q) return visible()
    const terms = searchTerms()
    return visible().filter((_, i) => terms[i]().includes(q))
  })
  // The compact names index can find another matching window without loading
  // any other step payloads. Local search also covers state, agent and kind.
  const nextMatch = createMemo(() => {
    const q = query()
    if (!q || !paged()) return
    const index = names(), end = offset() + limit
    for (let i = end; i < index.length; i++) if (`#${i + 1} ${index[i]}`.toLowerCase().includes(q)) return i + 1
    for (let i = 0; i < Math.min(offset(), index.length); i++) if (`#${i + 1} ${index[i]}`.toLowerCase().includes(q)) return i + 1
  })

  function select(n: number, replace = false) {
    // Update synchronously so repeated J/K presses can precede hashchange.
    setSelected(n)
    setClosedPage(undefined)
    const href = runHref(p.id, n)
    if (location.hash === href) refocus(v => v + 1)
    else if (replace) location.replace(href)
    else location.hash = href
  }
  function inspect(n: number) {
    if (!execution()) setTab("Graph")
    if (query() && !filtered().some(node => node.id === n)) setSearch("")
    select(n)
  }
  function close() {
    setClosedPage(offset())
    setSelected(undefined)
    if (p.invocation) location.replace(runHref(p.id))
    document.querySelector<HTMLElement>(".run-toolbar [aria-selected=true]")?.focus({ preventScroll: true })
  }
  createEffect(() => p.invocation, n => {
    if (!n) return
    setClosedPage(undefined)
    if (!untrack(execution)) setTab("Graph")
  })
  function navigate(e: KeyboardEvent) {
    if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey || e.isComposing || !ready()) return
    const key = e.key.toLowerCase()
    if (key !== "j" && key !== "k") return
    if (ownsKeyboard(e)) return
    const list = filtered(), i = list.findIndex(node => node.id === active())
    const forward = key === "j"
    const target = list[i < 0 ? (forward ? 0 : list.length - 1) : i + (forward ? 1 : -1)]
    const across = forward ? offset() + limit + 1 : offset()
    const n = target?.id ?? (!query() && across > 0 && across <= count() ? across : undefined)
    if (!n) return
    e.preventDefault()
    if (!execution()) setTab("Graph")
    select(n, true)
  }
  onSettled(() => {
    window.addEventListener("keydown", navigate)
    return () => window.removeEventListener("keydown", navigate)
  })

  const lineage = createLineage(p.id)
  const showLineage = () => lineage.visible() || lineage.error() || tab() === "Lineage"
  const lineagePhase = createMemo(() => {
    if (!detail.status) return
    const registered = timed().some(n => n.kind === "child" && n.status !== "pending")
    return registered || paged() ? detail.status : "initial"
  })
  createEffect(() => [lineagePhase(), canReadArtifacts()] as const, ([phase, artifacts], previous) => {
    if (previous?.[1] && !artifacts) lineage.clear()
    if (phase) void lineage.refresh()
  })
  createEffect(() => (!canReadLogs() && tab() === "Logs") || (!canReadArtifacts() && tab() === "Artifacts"), hidden => {
    if (hidden) setTab("Graph")
  })
  // A new SSE revision can arrive before a slow read finishes. Complete one
  // request and coalesce updates into one follow-up; only a different window
  // or lost access makes the in-flight response unusable.
  function watch<T>(
    scope: () => boolean | number, revision: () => unknown,
    url: () => string | undefined, receive: (data: T) => void,
  ) {
    let pending: AbortController | undefined
    let dirty = false
    async function read() {
      if (pending) { dirty = true; return }
      const path = url()
      if (!path) return
      const controller = pending = new AbortController()
      try {
        const data = await request<T>(path, { signal: controller.signal })
        if (!controller.signal.aborted) receive(data)
      } catch (err) {
        if (controller.signal.aborted) return
        const message = (err as Error).message
        if (p.coordinator && /^HTTP 40[134]:/.test(message)) {
          dirty = false
          setDetail(reconcile({ status: "", invocations: [] }))
          lineage.clear()
          setNames([])
        }
        setError(message)
      } finally {
        if (pending === controller) {
          pending = undefined
          if (dirty) { dirty = false; void read() }
        }
      }
    }
    function reset() {
      pending?.abort()
      pending = undefined
      dirty = false
    }
    onCleanup(reset)
    createEffect(() => [scope(), revision(), retry()] as const, ([key], previous) => {
      if (key !== previous?.[0]) reset()
      if (key !== false) void read()
    })
  }
  watch<Detail>(offset, () => [p.run.version, p.run.heartbeat, p.run.status,
    p.run.phase, p.run.reason, p.run.executing, p.run.queued],
    () => `/api/run?id=${id}&limit=${limit}&offset=${offset()}`, data => {
      // Preserve row identities within a page; different pages are disjoint.
      setDetail(d => {
        if (d.invocations?.[0]?.id !== data.invocations?.[0]?.id) d.invocations = data.invocations
        reconcile(data)(d)
      })
      if (data.totals && (selected() || 0) > data.totals.count) {
        setSelected(undefined)
        location.replace(runHref(p.id))
      }
    })
  const needsNames = createMemo(() => paged() && names().length < count() &&
    (!!query() || (canReadLogs() && tab() === "Logs" && logs().length > 0)))
  watch<string[]>(needsNames, count, () => `/api/run?id=${id}&view=names`, setNames)
  watch<Detail>(() => !p.coordinator && tab() === "Artifacts" && paged(), () => p.run.version,
    () => `/api/run?id=${id}&view=artifacts&version=${p.run.version}`,
    data => setArtifacts(artifacts(data.invocations || [], data)))
  let cursor = 0
  createEffect(canReadLogs, allowed => {
    if (!allowed) { cursor = 0; setLogs([]) }
  })
  watch<{ cursor: number; logs: Log[] }>(canReadLogs, () => p.run.logCursor,
    () => p.run.logCursor > cursor ? `/api/logs?id=${id}&after=${cursor}` : undefined, data => {
      cursor = data.cursor
      setLogs(prev => prev.concat(data.logs))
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
      await post("/api/resume", { id: p.id, version: p.run.version })
    } catch (e) {
      setError((e as Error).message)
    } finally { setResuming(false) }
  }
  return <>
    <section class="summary">
      <div class="run-headline">
        <div class="title">
          <h1 title={p.id}>{p.run.name || p.id}<Show when={p.run.name && p.run.name !== p.id}><span> #{p.id}</span></Show></h1>
          <Status value={runPhase(state())} badge />
        </div>
        <Show when={p.coordinator && detail.canResume && p.run.status === "interrupted" && detail.status === "interrupted" && detail.totals?.canResume !== false}>
          <button class="run-resume" disabled={resuming()} onClick={resume}>{resuming() ? "Resuming…" : "Resume"}</button>
        </Show>
        <Show when={(!p.coordinator || detail.canCancel) && (p.run.status === "waiting" || (p.run.status === "running" && p.run.heartbeat))}>
          <button class="cancel" disabled={p.run.canceling || canceling()} onClick={cancel}>
            {p.run.canceling || canceling() ? "Canceling…" : "Cancel run"}
          </button>
        </Show>
        <Show when={p.coordinator && p.run.revision}>
          <RunActions run={p.run} admin={!p.runner} pipe={pipe()} />
        </Show>
      </div>
      <div class="metrics">
        <RunActivity run={state()} pages={p.pages} signals={detail.totals?.waiting} now={p.now} />
        <RunTiming detail={detail} now={now()} />
        <Show when={p.run.startedAt}>{at =>
          <span><CalendarDays />{new Date(at() / 1000).toLocaleDateString(undefined, { dateStyle: "medium" })}, {time(at())}</span>
        }</Show>
        <Show when={lineage.parent()}>{parent =>
          <a class="link parent-run" href={runHref(parent().id, parent().invocation)} title={parent().id}>
            <CornerLeftUp />Parent run <strong>{parent().name || parent().id}</strong>
          </a>
        }</Show>
        <Show when={detail.totals?.cached}>{n => <span><Zap />{n()} cached</span>}</Show>
        <Show when={detail.totals?.recoveries}>{n =>
          <Show when={recovery()} fallback={<span><History />{recoveryCount(n())} scheduled</span>}>{step =>
            <button class="link" onClick={() => inspect(step().id)}><History />{recoveryCount(n())} scheduled</button>
          }</Show>
        }</Show>
        <Show when={!p.runner}><a class="link" href={analysisHref(p.id)}><ChartSpline />Run analysis</a></Show>
        <Show when={p.coordinator && detail.status}>
          <Show when={detail.actor}><span>Actor <strong>{detail.actor}</strong></span></Show>
          <Show when={detail.origin}><span>Origin <strong>{detail.origin}</strong></span></Show>
          <Show when={detail.runAs}><span>Run as <strong>{detail.runAs}</strong></span></Show>
          <a class="link" href="#@access">Access: {["view", canReadLogs() && "logs", canReadPreviews() && "previews", canReadArtifacts() && "artifacts",
            detail.canCancel && "cancel", detail.canResume && "resume", permissions()?.includes("signal") && "signal"].filter(Boolean).join(", ")}</a>
        </Show>
      </div>
      <Show when={error() || detail.error || p.run.status === "interrupted"}>
        <div class="error" role="status">
          <Show when={error()} fallback={detail.error || <>
            No recent heartbeat.
            <Show when={detail.totals?.unknown}>{n => <>
              {" "}{n()} dispatched {n() === 1 ? "step has an unknown outcome" : "steps have unknown outcomes"}.
            </>}</Show>
          </>}>
            {error()} <button class="link" onClick={() => { setError(""); refresh(v => v + 1) }}>Refresh</button>
          </Show>
        </div>
      </Show>
    </section>
    <Tabs.Root class="workspace" value={tab()} onValueChange={e => { setTab(e.value); setSearch("") }}>
      <div class="run-toolbar">
        <Tabs.List aria-label="Run views">
          <div class="view-picker">
            <Tabs.Trigger value="Graph"><Network />Graph</Tabs.Trigger>
            <Tabs.Trigger value="Timeline"><ChartNoAxesGantt />Timeline</Tabs.Trigger>
            <Tabs.Trigger value="Steps"><List />Steps</Tabs.Trigger>
          </div>
          <Show when={showLineage()}>
            <Tabs.Trigger value="Lineage">
              <Show when={lineage.relatedOnly()} fallback={<><GitFork /><span>Lineage</span></>}><Link2 /><span>Related runs</span></Show>
              <Show when={lineage.total()}>{total =>
                <small title="Completed child runs" aria-label={`${lineage.page.completed ?? 0} of ${total()} child runs complete`}>
                  {lineage.page.completed ?? 0} / {total()}
                </small>
              }</Show>
            </Tabs.Trigger>
          </Show>
          <Show when={canReadLogs()}><Tabs.Trigger value="Logs"><SquareTerminal /><span>Logs</span></Tabs.Trigger></Show>
          <Show when={canReadArtifacts()}>
            <Tabs.Trigger value="Artifacts"><Boxes /><span>Artifacts</span><Show when={!p.coordinator && (!paged() || tab() === "Artifacts")}><small>{items().length}</small></Show></Tabs.Trigger>
          </Show>
        </Tabs.List>
        <div class="run-outcome">
          <Show when={detail.totals?.steps}>
            <span><Status value="passed" />{detail.totals?.passed} / {detail.totals?.steps} passed</span>
          </Show>
          <Show when={issue()}>{n =>
            <button title={detail.totals?.unknown ? `Inspect issue #${n()}` : `Jump to failed step #${n()}`} onClick={() => inspect(n())}>
              <Status value={detail.totals?.unknown ? "unknown" : "failed"} />
              {detail.totals?.unknown ? `${detail.totals.unknown} unknown` : paged() ? `Failure #${n()}` : `${failed().length} failed`}
            </button>
          }</Show>
          <Show when={!paged() && timed().filter(n => n.status === "blocked").length}>{n =>
            <span><Status value="blocked" />{n()} blocked</span>
          }</Show>
          <Show when={execution() && current()}>{step =>
            <CopyButton what="step link" value={new URL(runHref(p.id, step().id), location.href).href} />
          }</Show>
        </div>
      </div>
      <Show when={paged() && execution()}>
        <div class="history-pager">
          <button disabled={!offset()} onClick={() => inspect(offset())}><ChevronLeft />Previous</button>
          <label>{offset()+1}–{Math.min(count(), offset()+limit)} of {count()}{" "}
            <input type="number" aria-label="Go to invocation" placeholder="Go to #" min="1" max={count()}
              onChange={e => {
                const n = e.currentTarget.valueAsNumber
                if (Number.isInteger(n) && n > 0 && n <= count()) inspect(n)
                e.currentTarget.value = ""
              }} />
          </label>
          <button disabled={offset()+limit >= count()} onClick={() => inspect(offset()+limit+1)}>Next<ChevronRight /></button>
        </div>
      </Show>
      <Tabs.Content value="Graph">
        <Graph nodes={visible()} now={now()} run={detail} selected={active()} focus={focus()} select={select} loading={!ready() && !error()} />
      </Tabs.Content>
      <Tabs.Content value="Timeline" unmountOnExit>
        <Timeline nodes={visible()} now={now()} run={detail} selected={active()} select={select} focus={focus()} />
      </Tabs.Content>
      <Tabs.Content value="Steps" unmountOnExit>
        <Steps nodes={filtered()} now={now()} run={detail} selected={active()} select={select} focus={focus()}
          search={search()} setSearch={setSearch} next={nextMatch()} paged={paged()} />
      </Tabs.Content>
      <Show when={showLineage()}>
        <Tabs.Content value="Lineage"><Lineage data={lineage} inspect={inspect} /></Tabs.Content>
      </Show>
      <Show when={canReadLogs()}><Tabs.Content value="Logs"><Logs logs={logs()} nodes={nodes()} names={names()} inspect={inspect} /></Tabs.Content></Show>
      <Show when={canReadArtifacts()}>
        <Tabs.Content value="Artifacts">
          <Show when={p.coordinator} fallback={<Artifacts items={items()} inspect={inspect} />}>
            <Show when={tab() === "Artifacts"}><RunArtifacts id={p.id} previews={items()} inspect={inspect} /></Show>
          </Show>
        </Tabs.Content>
      </Show>
      <Show when={execution() && current()} keyed>{node =>
        <Inspector node={node} nodes={nodes()} values={canReadPreviews() ? detail.values?.[node.id] : undefined}
          logs={canReadLogs() ? logs() : undefined} canReadPreviews={canReadPreviews()} now={now()} run={detail}
          runID={p.id} canReadArtifacts={canReadArtifacts()}
          signalRun={p.coordinator && (!p.runner || permissions()?.includes("signal")) ? p.id : undefined}
          close={close} select={inspect} />
      }</Show>
    </Tabs.Root>
  </>
}
