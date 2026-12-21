import { createEffect, createMemo, createSignal, createStore, mapArray, onCleanup, onSettled, reconcile, Show, untrack } from "solid-js"
import {
  Boxes, ChartGantt, ChevronLeft, ChevronRight, ChevronUp, CodeXml, GitFork, Layers, Link2, List, Network, PanelRight, SquareTerminal,
} from "@lucide/solid"
import { Detail, elapsed, label, request, Run, runHref, runPhase, Status, Step, stepStatus } from "./model"
import type { Destination } from "./Navigation"
import { Graph } from "./Graph"
import { createLineage, Lineage } from "./Lineage"
import { RunHeader } from "./RunHeader"
import { RerunPanel } from "./RerunPanel"
import { canRerun, selectableStep, type RerunDraft } from "./rerun"
import { liveRun } from "./runForecast"
import { canRun, key, post, type Catalog } from "./catalog"
import type { Me } from "./session"
import { ownsKeyboard } from "./keyboard"
import { Tabs } from "./Tabs"
import { DeveloperHeader, Inspector, stepName } from "./Inspector"
import { createInspectorLayout, StepSheet } from "./InspectorLayout"
import { createLogBook, LogViewer } from "../logs/LogViewer"
import type { LogLine } from "../logs/window"
import { logBuffer, logHref, type runRoute } from "./logOutput"
import { developerLogs, excerpt, rememberExcerpt, type Excerpts, type LogResponse, type LogScope } from "./runOutput"
import { artifacts, Artifacts, RunArtifacts } from "./Artifacts"
import { Steps, Timeline } from "./Timeline"
import "./run.css"
import "./developer.css"

type Props = {
  id: string; run: Run; route: ReturnType<typeof runRoute>; now: number; coordinator?: boolean; runner?: boolean
  catalog?: Catalog; me?: Me; pages: Destination[]
}
const limit = 200
const windowOf = (id?: number) => id ? Math.floor((id - 1) / limit) * limit : 0
const executionView = (tab: string) => tab === "Developer" || tab === "Graph" || tab === "Timeline" || tab === "Steps"

// A policy refresh can replace the session without changing the user name,
// run version or log cursor. Dispose the old requests and protected views too.
export function RunView(p: Props) {
  return <Show keyed when={!p.coordinator || p.me}>{_ => <RunWorkspace {...p} />}</Show>
}

function RunWorkspace(p: Props) {
  const id = encodeURIComponent(p.id)
  const [detail, setDetail] = createStore<Detail>({ status: "", invocations: [] })
  // A fresh worker snapshot can be newer than the last browser clock tick.
  const now = createMemo(() => Math.max(p.now, detail.timingAt ?? 0, detail.forecast?.at ?? 0))
  const live = createMemo(() => liveRun(p.run, detail))
  const [output, setOutput] = createSignal<LogLine[]>()
  const [names, setNames] = createSignal<string[]>([])
  const [allArtifacts, setArtifacts] = createSignal<ReturnType<typeof artifacts>>([])
  const [error, setError] = createSignal("")
  const [retry, refresh] = createSignal(0)
  const [canceling, setCanceling] = createSignal(false)
  const [resuming, setResuming] = createSignal(false)
  const layout = createInspectorLayout()
  const [baseTab, setTab] = createSignal("Developer")
  const [panel, setPanel] = createSignal("Overview")
  const [opened, open] = createSignal<boolean>()
  const showing = () => opened() ?? !layout.compact()
  const [details, showDetails] = createSignal<boolean | undefined>(() => { layout.compact(); return undefined })
  const expanded = () => details() ?? layout.space() >= 1040
  const [search, setSearch] = createSignal("")
  const [selected, setSelected] = createSignal<number | undefined>(() => p.route.invocation)
  const [focus, refocus] = createSignal(0)
  const tab = () => p.route.view === "logs" && canReadLogs() ? "Logs" : baseTab()
  const developer = () => tab() === "Developer"
  const execution = () => executionView(tab())
  const canReadLogs = () => !p.coordinator || !!detail.canReadLogs
  const canReadPreviews = () => !p.coordinator || !!detail.canReadPreviews
  const canReadArtifacts = () => !p.coordinator || !!detail.canReadArtifacts
  const pipe = createMemo(() => p.catalog?.pipelines.find(item => key(item) === key(p.run)))
  const permissions = () => p.catalog?.permissions?.[key(p.run)]
  const admin = () => !!p.coordinator && !p.runner && !!p.me?.admin
  const launchable = createMemo(() => {
    const target = pipe()
    if (p.coordinator && p.run.revision && detail.status && !detail.rerun?.only &&
        target && canRun(target, admin()) && permissions()?.includes("run")) return target
  })
  const rerunnable = createMemo(() => canRerun(p.run, detail, admin(), !!launchable()))
  const [draft, setDraft] = createSignal<RerunDraft>()
  createEffect(rerunnable, allowed => { if (!allowed) setDraft() })
  function closeDraft() {
    setDraft()
    onSettled(() => document.querySelector<HTMLElement>(".rerun-toggle")?.focus({ preventScroll: true }))
  }

  // The URL pins explicit selections. Otherwise follow work and failures
  // across invocation windows, including a wait after a handled failure.
  const count = () => detail.totals?.count ?? 0
  const paged = () => count() > limit
  const focusID = createMemo(() => selected() ?? detail.totals?.active ?? detail.totals?.issue)
  const offset = createMemo(() => windowOf(focusID()))
  const ready = () => !!detail.status && (!detail.invocations?.length || detail.invocations[0].id === offset() + 1)
  const nodes = createMemo(() => ready() && detail.invocations || [])
  const step = (id: number) => nodes()[id - offset() - 1]
  // The run header represents the root pipeline unless directly linked.
  const pinnedRoot = createMemo(() => {
    const node = step(selected() ?? 0)
    return node?.kind === "pipeline" && !node.parent ? node.id : undefined
  })
  const visible = createMemo(() => nodes().filter(n => n.kind !== "pipeline" || n.parent || n.id === pinnedRoot()))
  const timed = createMemo(() => visible().filter(n => n.kind !== "pipeline" && n.kind !== "join"))
  const issue = createMemo(() => detail.totals?.issue ?? timed().find(n => n.status === "failed")?.id)
  const recovery = createMemo(() => timed().find(n => n.recoveries))
  const active = createMemo(() => {
    if (focusID()) return focusID()
    if (issue()) return issue()
    const list = timed()
    return (recovery() ||
      list.reduce<Step | undefined>((a, n) => !a || (a.durationUs || 0) < (n.durationUs || 0) ? n : a, undefined) ||
      visible()[0])?.id
  })
  const current = createMemo(() => step(active() ?? 0))
  const items = createMemo(() => {
    if (!canReadArtifacts() || !canReadPreviews()) return []
    // Only standalone has a run-wide previews endpoint. For coordinator
    // downloads, match the export index against producers on this page.
    return paged() && !p.coordinator ? allArtifacts() : artifacts(nodes(), detail)
  })

  const query = createMemo(() => developer() || tab() === "Steps" ? search().trim().toLowerCase() : "")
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

  let scoped = false
  function select(n: number, replace = false) {
    // Update synchronously so repeated J/K presses can precede hashchange.
    setSelected(n)
    if (execution() && !developer()) open(true)
    const href = runHref(p.id, n)
    if (location.hash === href) refocus(v => v + 1)
    else if (replace) location.replace(href)
    else location.hash = href
  }
  function inspect(n: number) {
    if (!execution()) setTab("Developer")
    if (query() && !filtered().some(node => node.id === n)) setSearch("")
    select(n)
  }
  function close() {
    if (developer()) {
      showDetails(false)
      document.querySelector<HTMLElement>(".developer-toggle")?.focus({ preventScroll: true })
      return
    }
    open(false)
    if (p.route.view === "inspect") location.replace(runHref(p.id, selected()))
    document.querySelector<HTMLElement>(".run-toolbar [aria-selected=true]")?.focus({ preventScroll: true })
  }
  function changePanel(name: string) {
    if (!developer() && name !== "Logs" && p.route.view === "inspect") location.hash = runHref(p.id, selected())
    setPanel(name)
  }
  function switchTab(name: string) {
    if (name === "Logs") {
      if (tab() !== name) location.hash = logs.href(scoped ? selected() : undefined)
      return
    }
    const toExecution = executionView(name)
    if (p.route.view === "logs") {
      const { range, scope } = p.route
      location.hash = range && (name === "Developer" || scope && panel() === "Logs" && showing() && toExecution)
        ? logs.href(range.id, range, true) : runHref(p.id, selected())
    } else if (p.route.view === "inspect" && !toExecution) {
      location.hash = runHref(p.id, selected())
    } else if (p.route.view === "inspect" && name !== "Developer") {
      setPanel("Logs")
      open(!layout.compact())
    }
    setTab(name)
    setSearch("")
  }
  function inspectIssue(n: number, output: boolean) {
    setDraft()
    setSearch("")
    if (output && canReadLogs() && p.run.logCursor) {
      logs.reset(n)
      location.hash = logs.href(n, undefined, true)
      return
    }
    setPanel("Overview")
    if (developer() || !execution()) showDetails(true)
    inspect(n)
  }
  function toggleFollow() {
    if (!selected() && active()) return select(active()!)
    setSelected(undefined)
    location.hash = runHref(p.id)
  }
  createEffect(() => p.route, route => {
    if (route.view === "logs") {
      scoped = route.scope != null
      return
    }
    if (route.view === "inspect" && !developer()) {
      if (!execution()) setTab("Developer")
      else {
        setPanel("Logs")
        open(true)
      }
    }
  })
  const adjacent = (forward: boolean) => {
    const list = filtered(), i = list.findIndex(node => node.id === active())
    const target = list[i < 0 ? (forward ? 0 : list.length - 1) : i + (forward ? 1 : -1)]
    const across = forward ? offset() + limit + 1 : offset()
    return target?.id ?? (!query() && across > 0 && across <= count() ? across : undefined)
  }
  function navigate(e: KeyboardEvent) {
    if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey || e.isComposing || !ready()) return
    const key = e.key.toLowerCase()
    if (ownsKeyboard(e)) return
    if (key === "escape" && draft()) return closeDraft()
    if (key === "escape" && execution() && (developer() ? expanded() && consoleStep() : showing())) return close()
    if (key !== "j" && key !== "k") return
    const n = adjacent(key === "j")
    if (!n) return
    e.preventDefault()
    if (!execution()) setTab("Developer")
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
  createEffect(() => !canReadArtifacts() && tab() === "Artifacts", hidden => {
    if (hidden) setTab("Developer")
  })
  // A new SSE revision can arrive before a slow read finishes. Complete one
  // request and coalesce updates into one follow-up; only a different window
  // or lost access makes the in-flight response unusable.
  function watch<T, Revision = unknown, Key = boolean | number>(
    scope: () => Key, revision: () => Revision,
    url: (key: Key, at: Revision) => string | undefined, receive: (data: T, key: Key, at: Revision) => void,
  ) {
    let pending: AbortController | undefined
    let dirty: [Key, Revision] | undefined
    async function read(key: Key, at: Revision) {
      if (pending) { dirty = [key, at]; return }
      const path = untrack(() => url(key, at))
      if (!path) return
      const controller = pending = new AbortController()
      try {
        const data = await request<T>(path, { signal: controller.signal })
        if (!controller.signal.aborted) receive(data, key, at)
      } catch (err) {
        if (controller.signal.aborted) return
        const message = (err as Error).message
        if (p.coordinator && /^HTTP 40[134]:/.test(message)) {
          dirty = undefined
          setDetail(reconcile({ status: "", invocations: [] }))
          lineage.clear()
          setNames([])
        }
        setError(message)
      } finally {
        if (pending === controller) {
          pending = undefined
          if (dirty) {
            const next = dirty
            dirty = undefined
            void read(...next)
          }
        }
      }
    }
    function reset() {
      pending?.abort()
      pending = undefined
      dirty = undefined
    }
    onCleanup(reset)
    createEffect(() => [scope(), revision(), retry()] as const, ([key, at], previous) => {
      if (key !== previous?.[0]) reset()
      if (key !== false) void read(key, at)
    })
  }
  // A suspended parent has no heartbeat of its own to refresh a child estimate.
  const childTick = createMemo(() => p.run.status === "waiting" && p.run.reason === "child" && Math.floor(p.now / 10e6))
  watch<Detail>(offset, () => [p.run.version, p.run.heartbeat, p.run.status, p.run.canceling,
    p.run.phase, p.run.phaseSince, p.run.reason, p.run.executing, p.run.queued, p.run.wakeAt, childTick()],
    () => `/api/run?id=${id}&limit=${limit}&offset=${offset()}`, data => {
      // Reconcile the whole snapshot: omitted forecasts and progress clear,
      // while surviving invocation rows keep their identities within a page.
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
    (!!query() || (canReadLogs() && tab() === "Logs")))
  watch<string[]>(needsNames, count, () => `/api/run?id=${id}&view=names`, setNames)
  watch<Detail>(() => !p.coordinator && tab() === "Artifacts" && paged(), () => p.run.version,
    () => `/api/run?id=${id}&view=artifacts&version=${p.run.version}`,
    data => setArtifacts(artifacts(data.invocations || [], data)))

  // Use one reader across the console, inspector and full Logs view. Opening
  // a run only fetches the selected attempt's bounded tail. Explicit log
  // views/links switch to the journal and share its cursor from then on.
  const [recent, setRecent] = createSignal<Excerpts>(new Map())
  const consoleStep = createMemo(() => developerLogs(current(), {
    allowed: canReadLogs(), linked: p.route.view === "inspect", loaded: !!output(),
  }))
  const logScope = createMemo<LogScope>(() => {
    if (!canReadLogs()) return false
    if (tab() === "Logs") return "journal"
    if (!execution() || draft()) return false
    if (developer()) return consoleStep()
    const node = current()
    return showing() && panel() === "Logs" && node && !node.reusedFrom ? "journal" : false
  })
  const tail = createMemo(() => {
    const scope = logScope()
    return scope && scope !== "journal" ? recent().get(scope) : undefined
  })
  const partial = createMemo(() => {
    const snapshot = tail()
    return !!snapshot && (snapshot.truncated || (current()?.attempts ?? 0) > 1)
  })
  const logs = createLogBook({
    filename: p.id, lines: () => output() ?? tail()?.lines ?? [],
    steps: createMemo(() => names().length >= count() && names().length
      ? names().map((_, i) => i + 1) : nodes().map(n => n.id), { lazy: true }),
    name: id => names()[id - 1] ?? stepName(nodes(), id),
    attempts: id => step(id)?.attempts ?? 0,
    phase: (id, attempt) => {
      const node = id != null && step(id)
      if (!node) return runPhase(detail)
      return node.history?.find(a => a.number === attempt)?.status ?? stepStatus(node, detail)
    },
    stamp: at => new Date(Math.floor(at / 1000)).toISOString().slice(11, 19),
    range: () => p.route.range,
    href: (scope, range, inspector) => logHref(p.id, scope, range, inspector, selected()),
    loading: () => !error() && (!ready() || (p.run.logCursor > 0 && !output() && !tail())),
    modal: () => !!document.querySelector(developer() ? "dialog[open],:popover-open" : "dialog[open]:not(.step-sheet),:popover-open"),
  })
  // A coalesced read may start in the same microtask, before Solid publishes
  // the new lines. Advance the request cursor synchronously with the buffer.
  let cursor = 0, append = logBuffer()
  createEffect(canReadLogs, allowed => {
    if (!allowed) {
      append = logBuffer()
      cursor = 0
      setRecent(new Map())
      setOutput(undefined)
      logs.reset()
    }
  })
  watch<LogResponse, number, LogScope>(logScope, () => p.run.logCursor, (scope, at) => {
    if (!scope || !at) return
    if (scope === "journal") return at > cursor ? `/api/logs?id=${id}&after=${cursor}` : undefined
    if (recent().get(scope)?.cursor !== at) return `/api/logs?id=${id}&${scope}`
  }, (data, scope, at) => {
    if ("cursor" in data) {
      cursor = data.cursor
      setOutput(append(data.logs))
      if (recent().size) setRecent(new Map())
    } else if (scope && scope !== "journal") {
      const value = excerpt(data, at)
      setRecent(previous => rememberExcerpt(previous, scope, value))
    }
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
  const canSignal = () => p.coordinator && (!p.runner || permissions()?.includes("signal"))
  const stepList = (compact: boolean) => <Steps nodes={filtered()} now={now()} run={detail} live={live()} selected={active()}
    select={select} focus={focus()} search={search()} setSearch={setSearch} next={nextMatch()} paged={paged()}
    compact={compact && !draft() && !!current()} loading={!ready() && !error()} />
  const inspector = (inline = false) => <Show when={current()} keyed>{node =>
    <Inspector node={node} nodes={nodes()} values={canReadPreviews() ? detail.values?.[node.id] : undefined}
      inline={inline} logs={!developer() && canReadLogs() ? logs : undefined} canReadPreviews={canReadPreviews()} now={now()} run={detail} live={live()}
      runID={p.id} canReadArtifacts={canReadArtifacts()} tab={panel()} change={changePanel}
      rerun={rerunnable() && selectableStep(node) ? () => setDraft({ mode: "selected", step: node.id }) : undefined}
      signalRun={canSignal() ? p.id : undefined} previous={adjacent(false)} next={adjacent(true)}
      close={close} select={inspect} />
  }</Show>
  return <>
    <RunHeader run={p.run} detail={detail} now={now()} live={live()} pages={p.pages} coordinator={p.coordinator} admin={admin()}
      pipeline={pipe()} launchable={launchable()} parent={lineage.parent()} recovery={recovery()} issue={issue()} failed={step(issue() ?? 0)}
      rerun={rerunnable() ? setDraft : undefined} editing={!!draft()}
      activeStep={step(detail.totals?.active ?? 0)} canSignal={!!canSignal()} inspect={inspectIssue} logs={() => switchTab("Logs")}
      cancel={cancel} canceling={canceling()} resume={resume} resuming={resuming()} error={error()}
      refresh={() => { setError(""); refresh(v => v + 1) }} />
    <Tabs.Root class="workspace" value={tab()} onValueChange={e => switchTab(e.value)}>
      <div class="run-toolbar">
        <Tabs.List aria-label="Run views">
          <Tabs.Trigger value="Developer"><CodeXml />Developer</Tabs.Trigger>
          <Tabs.Trigger value="Graph"><GitFork />Graph</Tabs.Trigger>
          <Tabs.Trigger value="Timeline"><ChartGantt />Timeline</Tabs.Trigger>
          <Tabs.Trigger value="Steps"><List />Steps</Tabs.Trigger>
          <Show when={showLineage()}>
            <Tabs.Trigger value="Lineage">
              <Show when={lineage.relatedOnly()} fallback={<><Network /><span>Lineage</span></>}><Link2 /><span>Related runs</span></Show>
              <Show when={lineage.total()}>{total =>
                <small title="Completed child runs" aria-label={`${lineage.page.completed ?? 0} of ${total()} child runs complete`}>
                  {lineage.page.completed ?? 0} / {total()}
                </small>
              }</Show>
            </Tabs.Trigger>
          </Show>
          <Show when={canReadLogs()}><Tabs.Trigger value="Logs"><SquareTerminal /><span>Logs</span></Tabs.Trigger></Show>
          <Show when={canReadArtifacts()}>
            <Tabs.Trigger value="Artifacts"><Boxes /><span>Artifacts</span></Tabs.Trigger>
          </Show>
        </Tabs.List>
        <div class="run-outcome">
          <Show when={!developer() && detail.totals?.steps}>{n =>
            <span title={`${detail.totals?.passed} passed`}><Layers />{n()} {n() === 1 ? "step" : "steps"}</span>
          }</Show>
          <Show when={!draft() && execution() && !developer() && current() && !layout.compact()}>
            <button class="icon" aria-label="Step inspector" title={showing() ? "Hide inspector" : "Show inspector"} aria-pressed={showing() ? "true" : "false"}
              onClick={() => showing() ? close() : open(true)}><PanelRight /></button>
          </Show>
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
      <div class="run-body" ref={layout.ref} style={{ "--inspector": `${layout.width()}px` }}>
        <Tabs.Content value="Developer" class="developer" unmountOnExit>
          {stepList(true)}
          <Show when={!draft() && current()}>{node =>
            <section class="developer-step" aria-label="Selected step">
              <DeveloperHeader node={node()} run={detail} runID={p.id} now={now()} previous={adjacent(false)} next={adjacent(true)}
                select={inspect} details={!!consoleStep()} expanded={expanded()} toggle={() => showDetails(!expanded())}
                follow={!selected()} toggleFollow={live() ? toggleFollow : undefined} />
              <div class="developer-main">
                <Show when={consoleStep()} fallback={inspector(true)}>
                  <section class="developer-logs" aria-label="Step logs" data-partial={partial()}>
                    <Show when={partial()}>
                      <div class="developer-excerpt">
                        <span>{tail()?.truncated ? "Recent output only" : "Latest attempt only"}</span>
                        <a class="link" href={logs.href(node().id, undefined, true)}>Load full logs</a>
                      </div>
                    </Show>
                    <Show when={!tail()?.truncated || tail()?.lines.length} fallback={
                      <p class="missing">No output for this step in the latest log batches.</p>
                    }>
                      <LogViewer logs={logs} scope={node().id} inspector partial={partial()} />
                    </Show>
                  </section>
                  <Show when={expanded()}>
                    <Show when={layout.compact()} fallback={<>{layout.splitter}{inspector(true)}</>}>
                      <StepSheet close={close}>{inspector()}</StepSheet>
                    </Show>
                  </Show>
                </Show>
              </div>
            </section>
          }</Show>
        </Tabs.Content>
        <Tabs.Content value="Graph">
          <Graph nodes={visible()} now={now()} run={detail} selected={active()} focus={focus()} select={select} loading={!ready() && !error()}
            follow={!selected()} toggleFollow={toggleFollow} />
        </Tabs.Content>
        <Tabs.Content value="Timeline" unmountOnExit>
          <Timeline nodes={visible()} now={now()} run={detail} selected={active()} select={select} focus={focus()} />
        </Tabs.Content>
        <Tabs.Content value="Steps" unmountOnExit>
          {stepList(false)}
        </Tabs.Content>
        <Show when={showLineage()}>
          <Tabs.Content value="Lineage"><Lineage data={lineage} inspect={inspect} /></Tabs.Content>
        </Show>
        <Show when={canReadLogs()}>
          <Tabs.Content value="Logs" unmountOnExit><LogViewer logs={logs} scope={p.route.scope} /></Tabs.Content>
        </Show>
        <Show when={canReadArtifacts()}>
          <Tabs.Content value="Artifacts">
            <Show when={p.coordinator} fallback={<Artifacts items={items()} inspect={inspect} selected={active()} />}>
              <Show when={tab() === "Artifacts"}><RunArtifacts id={p.id} previews={items()} inspect={inspect} selected={active()} /></Show>
            </Show>
          </Tabs.Content>
        </Show>
        <Show when={rerunnable() && draft()} keyed>{target => <>
          <Show when={!layout.compact()}>{layout.splitter}</Show>
          <RerunPanel source={p.id} draft={target} compact={layout.compact()} close={closeDraft}
            run={detail} nodes={nodes()} count={count()} offset={offset()} limit={limit} page={inspect} />
        </>}</Show>
        <Show when={!draft() && execution() && !developer() && current()}>{node =>
          <Show when={layout.compact()} fallback={<Show when={showing()}>{layout.splitter}{inspector()}</Show>}>
            <button class="step-peek" aria-expanded={showing() ? "true" : "false"} onClick={() => open(true)}>
              <span>#{node().id}</span><strong>{node().name}</strong><Status value={stepStatus(node(), detail)} badge />
              <time>{elapsed(node(), node().endedAt || now())}</time><ChevronUp />
            </button>
            <Show when={showing()}><StepSheet close={close}>{inspector()}</StepSheet></Show>
          </Show>
        }</Show>
      </div>
    </Tabs.Root>
  </>
}
