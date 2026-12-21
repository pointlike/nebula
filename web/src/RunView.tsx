import { createEffect, createMemo, createSignal, createStore, mapArray, onCleanup, onSettled, reconcile, Show, untrack } from "solid-js"
import { ChevronLeft, ChevronRight, ChevronUp } from "@lucide/solid"
import { Detail, elapsed, label, request, Run, runHref, runPhase, Status, Step, stepStatus } from "./model"
import type { Destination } from "./Navigation"
import { Graph } from "./Graph"
import { createLineage, Lineage } from "./Lineage"
import { RunHeader } from "./RunHeader"
import { RunProperties, type RunPropertiesProps } from "./RunProperties"
import { PropertyPanel, type PropertyScope } from "./PropertyPanel"
import { RunPanel, type RunViewName } from "./RunViews"
import { RerunPanel } from "./RerunPanel"
import { canRerun, selectableStep, type RerunDraft } from "./rerun"
import { liveRun } from "./runForecast"
import { canRun, key, post, type Catalog } from "./catalog"
import type { Me } from "./session"
import { ownsKeyboard } from "./keyboard"
import { Inspector, StepDetails, stepName, type StepContext } from "./Inspector"
import { dependentsByStep } from "./stepInfo"
import { createConsoleTabs, StepConsole } from "./StepConsole"
import { createInspectorLayout, StepSheet } from "./InspectorLayout"
import { createLogBook, LogViewer } from "../logs/LogViewer"
import { logHref, type runRoute } from "./logOutput"
import {
  developerLogs, excerpt, journalBuffer, passedResult, rememberExcerpt,
  type Excerpts, type LogResponse, type LogScope, type StepPanel,
} from "./runOutput"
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
const inspectorView = (tab: RunViewName) => tab === "Graph" || tab === "Timeline" || tab === "Steps"
const executionView = (tab: RunViewName) => tab === "Developer" || inspectorView(tab)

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
  let append = journalBuffer()
  const [output, setOutput] = createSignal<ReturnType<typeof append>>()
  const [names, setNames] = createSignal<string[]>([])
  const [allArtifacts, setArtifacts] = createSignal<ReturnType<typeof artifacts>>([])
  const [error, setError] = createSignal("")
  const [retry, refresh] = createSignal(0)
  const [canceling, setCanceling] = createSignal(false)
  const [resuming, setResuming] = createSignal(false)
  const [baseTab, setTab] = createSignal<RunViewName>("Developer")
  const [panel, setPanel] = createSignal("Overview")
  const [search, setSearch] = createSignal("")
  const [selected, setSelected] = createSignal<number | undefined>(() => p.route.invocation)
  const [focus, refocus] = createSignal(0)
  const canReadLogs = () => !p.coordinator || !!detail.canReadLogs
  const canReadPreviews = () => !p.coordinator || !!detail.canReadPreviews
  const canReadArtifacts = () => !p.coordinator || !!detail.canReadArtifacts
  const tab = createMemo(() => p.route.view === "logs" && canReadLogs() ? "Logs" : baseTab())
  const developer = () => tab() === "Developer"
  const inspector = () => inspectorView(tab())
  const execution = () => executionView(tab())
  const pipe = createMemo(() => p.catalog?.pipelines.find(item => key(item) === key(p.run)))
  const permissions = () => p.catalog?.permissions?.[key(p.run)]
  const admin = () => !!p.coordinator && !p.runner && !!p.me?.admin
  const launchable = createMemo(() => {
    const target = pipe()
    if (p.coordinator && p.run.revision && detail.status && !detail.rerun?.only &&
        target && canRun(target, admin()) && permissions()?.includes("run")) return target
  })
  const rerunnable = createMemo(() => canRerun(p.run, detail, admin(), !!launchable()))
  // Properties and a rerun draft share one slot and one persisted width.
  const [sidebar, setSidebar] = createSignal<PropertyScope | RerunDraft>()
  const draft = createMemo(() => {
    const value = sidebar()
    return typeof value === "object" ? value : undefined
  })
  const layout = createInspectorLayout("nebula.inspectorWidth", 344)
  const mobile = createMemo(() => layout.space() <= 760)
  const [choosing, chooseStep] = createSignal(() => { mobile(); developer(); return false })
  createEffect(rerunnable, allowed => { if (!allowed && draft()) setSidebar() })
  function closeDraft() {
    setSidebar()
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
    if (detail.status === "passed") {
      const result = passedResult(list)
      if (result) return result.id
    }
    return (recovery() ||
      list.reduce<Step | undefined>((a, n) => !a || (a.durationUs || 0) < (n.durationUs || 0) ? n : a, undefined) ||
      visible()[0])?.id
  })
  const current = createMemo(() => step(active() ?? 0))
  // Keep the sheet and its focus target while another window loads. Never
  // show the previous window's step, or offer Step on a run without one.
  const propertyStep = createMemo(() => current()?.id ?? (!ready() && !error() ? focusID() : undefined))
  const properties = createMemo(() => {
    const value = sidebar()
    if (typeof value !== "string" || !layout.space()) return
    return value === "step" && !propertyStep() ? "run" : value
  })
  const [choice, choosePanel] = createSignal<StepPanel | undefined>(() => { active(); return undefined })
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
  let focusAfterPage: number | undefined
  // Loading another window unmounts both the focused row and, on mobile,
  // the dialog's return target. Restore focus only if nothing else took it.
  createEffect(() => current()?.id, id => {
    if (!id || focusAfterPage !== id) return
    focusAfterPage = undefined
    onSettled(() => {
      if (document.activeElement !== document.body) return
      document.querySelector<HTMLElement>(".developer-selected h2 button, .developer-list [aria-pressed=true]")?.focus({ preventScroll: true })
    })
  })
  let origin: HTMLElement | undefined
  function focusProperties() {
    document.querySelector<HTMLElement>(".property-scope [aria-selected=true]")?.focus({ preventScroll: true })
  }
  function changeProperties(next?: PropertyScope) {
    // An inspect URL belongs to the viewer displaying the linked lines.
    // In Developer that viewer stays mounted independently of Properties.
    if (inspector() && next !== "step" && p.route.view === "inspect") location.replace(runHref(p.id, selected()))
    setSidebar(next)
  }
  function show(next: PropertyScope, focus = false) {
    if (!properties() || focus) {
      const trigger = document.activeElement
      origin = trigger instanceof HTMLElement && trigger !== document.body ? trigger : undefined
    }
    changeProperties(next)
    if (focus) onSettled(focusProperties)
  }
  function close() {
    changeProperties()
    const trigger = origin
    origin = undefined
    onSettled(() => {
      // A sheet may already have restored focus, or the user may have moved
      // to another view since opening the panel.
      if (document.activeElement !== document.body) return
      const target = trigger?.isConnected && trigger.offsetWidth ? trigger : document.querySelector<HTMLElement>(".run-details")
      target?.focus({ preventScroll: true })
    })
  }
  function toggleProperties() {
    if (properties()) close()
    else show(propertyStep() ? "step" : "run", true)
  }
  function toggleRun() {
    if (properties() === "run") close()
    else show("run", true)
  }
  function select(n: number, replace = false, view = tab()) {
    const focused = document.activeElement
    if (windowOf(n) !== offset() && focused?.closest(".developer .step-list, .developer-selected h2")) {
      focusAfterPage = n
    }
    chooseStep(false)
    // Update synchronously so repeated J/K presses can precede hashchange.
    setSelected(n)
    if (!draft() && (properties() || inspectorView(view))) show("step")
    if (focused?.closest(".property-panel")) onSettled(() => {
      if (document.activeElement === document.body) focusProperties()
    })
    let href = runHref(p.id, n)
    if (view === "Logs") {
      href = logHref(p.id, scoped ? n : undefined, p.route.range?.id === n ? p.route.range : undefined, false, n)
    } else if (view === "Developer" && p.route.view === "inspect" && p.route.invocation === n) {
      href = location.hash
    }
    if (location.hash === href) refocus(v => v + 1)
    else if (replace) location.replace(href)
    else location.hash = href
  }
  function reveal(n: number) {
    if (query() && !filtered().some(node => node.id === n)) setSearch("")
  }
  function inspect(n: number, replace = false) {
    const view = execution() ? tab() : "Developer"
    if (view !== tab()) setTab(view)
    reveal(n)
    select(n, replace, view)
  }
  function inspectProperty(n: number, failed = false) {
    reveal(n)
    if (failed && canReadLogs() && p.route.range?.id !== n) logs.reset(n)
    if (properties() === "run" && inspector()) setPanel("Overview")
    select(n)
  }
  function changePanel(name: string) {
    if (!developer() && name !== "Logs" && p.route.view === "inspect") location.hash = runHref(p.id, selected())
    setPanel(name)
  }
  function changeConsole(name: StepPanel) {
    if (name !== "Logs" && p.route.view === "inspect") location.hash = runHref(p.id, selected())
    choosePanel(name)
  }
  function switchTab(name: RunViewName) {
    if (name === "Logs") {
      if (layout.compact() && properties()) close()
      if (tab() !== name) location.hash = logs.href(scoped ? selected() : undefined, p.route.range)
      return
    }
    if (p.route.view === "logs") {
      const { range } = p.route
      const stepLogs = inspectorView(name) && properties() === "step" && panel() === "Logs"
      location.hash = range && (name === "Developer" || stepLogs)
        ? logs.href(range.id, range, true) : runHref(p.id, selected())
    } else if (p.route.view === "inspect" && !executionView(name)) {
      location.hash = runHref(p.id, selected())
    } else if (p.route.view === "inspect" && inspectorView(name)) {
      setPanel("Logs")
      show("step")
    }
    setTab(name)
    setSearch("")
  }
  function inspectIssue(n: number, failed: boolean) {
    if (draft()) setSidebar()
    setSearch("")
    if (failed && canReadLogs()) logs.reset(n)
    choosePanel(undefined)
    setTab("Developer")
    select(n, false, "Developer")
    onSettled(() => document.getElementById("run-tab-Developer")?.focus({ preventScroll: true }))
  }
  function toggleFollow() {
    if (!selected() && active()) return select(active()!)
    setSelected(undefined)
    location.hash = runHref(p.id)
  }
  createEffect(() => p.route, (route, previous) => {
    if (route.view === "logs") {
      scoped = route.scope != null
      // Expanding the inspector's logs must uncover the full viewer.
      if (previous?.view !== "logs" && layout.compact() && properties()) close()
      return
    }
    if (route.view === "inspect") {
      choosePanel(undefined)
      const view = untrack(tab)
      if (!executionView(view)) setTab("Developer")
      if (inspectorView(view)) {
        setPanel("Logs")
        show("step")
      } else if (draft()) setSidebar()
    }
  })
  const activeIndex = createMemo(() => {
    const id = active()
    return filtered().findIndex(node => node.id === id)
  }, { lazy: true })
  const adjacent = (forward: boolean) => {
    const list = filtered(), i = activeIndex()
    const target = list[i < 0 ? (forward ? 0 : list.length - 1) : i + (forward ? 1 : -1)]
    const across = forward ? offset() + limit + 1 : offset()
    return target?.id ?? (!query() && across > 0 && across <= count() ? across : undefined)
  }
  function navigate(e: KeyboardEvent) {
    if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey || e.isComposing) return
    const key = e.key.toLowerCase()
    if (ownsKeyboard(e)) return
    if (key === "escape" && draft()) return closeDraft()
    if (key === "escape" && properties()) return close()
    if (!ready() || key !== "j" && key !== "k") return
    const n = adjacent(key === "j")
    if (!n) return
    e.preventDefault()
    inspect(n, true)
    if (e.target instanceof Element && e.target.closest(".developer-list")) {
      onSettled(() => document.querySelector<HTMLElement>(".developer-list [aria-pressed=true]")?.focus({ preventScroll: true }))
    }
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
          // A modal sheet would obscure both the access error and Refresh.
          if (sidebar()) {
            setSidebar()
            origin = undefined
            onSettled(() => document.querySelector<HTMLElement>(".summary .error button")?.focus({ preventScroll: true }))
          }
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
  const linked = () => p.route.view === "inspect" && p.route.invocation === active()
  const consoleStep = createMemo(() => developerLogs(current(), {
    allowed: canReadLogs(), linked: linked(), loaded: !!output(),
  }))
  const tail = createMemo(() => {
    const scope = developer() && consoleStep()
    return scope && scope !== "journal" ? recent().get(scope) : undefined
  })
  const logScope = createMemo<LogScope>(() => {
    if (!canReadLogs()) return false
    if (tab() === "Logs") return "journal"
    if (!execution() || draft()) return false
    if (developer()) {
      // Let the first bounded read finish if the user switches tabs while
      // it is in flight. Subsequent refreshes can wait for the Logs tab.
      if ((choice() === "Input" || choice() === "Output") && canReadPreviews() && !linked() && (tail() || output())) return false
      return consoleStep()
    }
    const node = current()
    return properties() === "step" && panel() === "Logs" && node && !node.reusedFrom ? "journal" : false
  })
  const partial = createMemo(() => {
    const snapshot = tail()
    return !!snapshot && (snapshot.truncated || (current()?.attempts ?? 0) > 1)
  })
  const logStep = createMemo(() => tab() === "Logs" ? p.route.scope : active())
  const logs = createLogBook({
    filename: p.id,
    lines: createMemo(() => {
      const journal = output()
      if (!journal) return tail()?.lines ?? []
      const scope = logStep()
      return scope == null ? journal.lines : journal.forStep(scope)
    }, { lazy: true }),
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
    modal: () => !!document.querySelector(inspector() && properties() === "step"
      ? "dialog[open]:not(.step-sheet),:popover-open" : "dialog[open],:popover-open"),
  })
  // A coalesced read may start in the same microtask, before Solid publishes
  // the new lines. Advance the request cursor synchronously with the buffer.
  let cursor = 0
  createEffect(canReadLogs, allowed => {
    if (!allowed) {
      append = journalBuffer()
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
  const stepList = (compact: boolean, close?: () => void) => <Steps nodes={filtered()} now={now()} run={detail} live={live()} selected={active()}
    select={select} focus={focus()} search={search()} setSearch={setSearch} next={nextMatch()} paged={paged()}
    compact={compact} close={close} loading={!ready() && !error()} />
  const dependents = createMemo(() => dependentsByStep(nodes()), { lazy: true })
  const context = (node: Step): StepContext => ({
    node, run: detail, runID: p.id, select: inspectProperty,
    get now() { return now() },
    get live() { return live() },
    get nodes() { return nodes() },
    get dependents() { return dependents().get(node.id) ?? [] },
    get values() { return canReadPreviews() ? detail.values?.[node.id] : undefined },
    get canReadPreviews() { return canReadPreviews() },
    get canReadArtifacts() { return canReadArtifacts() },
    get canReadOptions() { return !p.coordinator || admin() },
    get signalRun() { return canSignal() ? p.id : undefined },
    get previous() { return adjacent(false) },
    get next() { return adjacent(true) },
    get rerun() {
      if (rerunnable() && selectableStep(node)) return () => setSidebar({ mode: "selected", step: node.id })
    },
  })
  // Keep the console and property fields mounted while moving within a page.
  // When the page unloads, readers finishing that update must still have a
  // valid step until their branch is disposed.
  const loaded = createMemo(() => !!current())
  const stepContext = createMemo(() => {
    if (!loaded()) return
    return createMemo<StepContext>(previous => {
      const node = current()
      return node ? context(node) : previous!
    })
  })
  const consoleLogs = () => consoleStep() ? logs : undefined
  const consoleState = createMemo(() => {
    const step = developer() && !draft() && stepContext()
    if (!step) return
    const tabs = createConsoleTabs(step, {
      get logs() { return consoleLogs() },
      get linked() { return linked() },
      get partial() { return partial() },
      get choice() { return choice() },
    })
    return { step, ...tabs }
  })
  const runProps: RunPropertiesProps = {
    detail, inspect: inspectProperty, logs: () => switchTab("Logs"),
    get run() { return p.run },
    get now() { return now() },
    get live() { return live() },
    get pages() { return p.pages },
    get coordinator() { return p.coordinator },
    get admin() { return admin() },
    get pipeline() { return pipe() },
    get parent() { return lineage.parent() },
    get recovery() { return recovery() },
    get issue() { return issue() },
    get failed() { return step(issue() ?? 0) },
    get activeStep() { return step(detail.totals?.active ?? 0) },
    get canSignal() { return !!canSignal() },
  }
  return <>
    <RunHeader {...runProps} inspect={inspectIssue} properties={properties()} toggleProperties={toggleProperties} toggleRun={toggleRun}
      views={{
        value: tab(), change: switchTab, selected: current()?.id,
        lineage: showLineage() ? lineage.relatedOnly() ? "Related runs" : "Lineage" : undefined,
      }}
      launchable={launchable()} rerun={rerunnable() ? setSidebar : undefined} editing={!!draft()}
      cancel={cancel} canceling={canceling()} resume={resume} resuming={resuming()} error={error()}
      refresh={() => { setError(""); refresh(v => v + 1) }} />
    <div class="workspace">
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
        <RunPanel name="Developer" current={tab()} class="developer">
          <Show when={consoleState()} keyed fallback={stepList(false)}>{state => <>
            <Show when={!mobile()}>{stepList(true)}</Show>
            <StepConsole {...state.step()} logs={consoleLogs()} tabs={state.tabs()} panel={state.panel()}
              change={changeConsole} openArtifacts={() => switchTab("Artifacts")}
              partial={partial()} truncated={!!tail()?.truncated}
              chooseStep={mobile() ? () => chooseStep(true) : undefined} choosing={choosing()}
              follow={!selected()} toggleFollow={live() ? toggleFollow : undefined} />
            <Show when={choosing()}>
              <StepSheet label="Choose a step" close={() => chooseStep(false)} focus=".developer-list [aria-pressed=true]">
                {stepList(true, () => chooseStep(false))}
              </StepSheet>
            </Show>
          </>}</Show>
        </RunPanel>
        <RunPanel name="Graph" current={tab()} keep>
          <Graph nodes={visible()} now={now()} run={detail} selected={active()} focus={focus()} select={select} loading={!ready() && !error()}
            follow={!selected()} toggleFollow={toggleFollow} />
        </RunPanel>
        <RunPanel name="Timeline" current={tab()}>
          <Timeline nodes={visible()} now={now()} run={detail} selected={active()} select={select} focus={focus()} />
        </RunPanel>
        <RunPanel name="Steps" current={tab()}>
          {stepList(false)}
        </RunPanel>
        <Show when={showLineage()}>
          <RunPanel name="Lineage" current={tab()} keep><Lineage data={lineage} inspect={inspect} /></RunPanel>
        </Show>
        <Show when={canReadLogs()}>
          <RunPanel name="Logs" current={tab()}><LogViewer logs={logs} scope={p.route.scope} /></RunPanel>
        </Show>
        <Show when={canReadArtifacts()}>
          <RunPanel name="Artifacts" current={tab()} keep>
            <Show when={p.coordinator} fallback={<Artifacts items={items()} inspect={inspect} selected={active()} />}>
              <Show when={tab() === "Artifacts"}><RunArtifacts id={p.id} previews={items()} inspect={inspect} selected={active()} /></Show>
            </Show>
          </RunPanel>
        </Show>
        <Show when={!layout.compact() && (properties() || draft())}>{layout.splitter}</Show>
        <Show when={rerunnable() && draft()} keyed>{target =>
          <RerunPanel source={p.id} draft={target} compact={layout.compact()} close={closeDraft}
            run={detail} nodes={nodes()} count={count()} offset={offset()} limit={limit} page={inspect} />
        }</Show>
        <Show when={!draft() && inspector() && layout.compact() && current()}>{node =>
          <button class="step-peek" aria-haspopup="dialog" aria-expanded={properties() === "step" ? "true" : "false"}
            onClick={() => show("step")}>
            <span>#{node().id}</span><strong>{node().name}</strong><Status value={stepStatus(node(), detail)} badge />
            <time>{elapsed(node(), node().endedAt || now())}</time><ChevronUp />
          </button>
        }</Show>
        <Show when={properties()}>{scope =>
          <PropertyPanel scope={scope()} change={changeProperties} step={propertyStep()} close={close} compact={layout.compact()}>
            <Show when={scope() === "step"} fallback={<RunProperties {...runProps} />}>
              <Show when={stepContext()} keyed fallback={<p class="missing" role="status">Loading step #{propertyStep()}…</p>}>{step =>
                <Show when={inspector()} fallback={
                  <StepDetails {...step()} compact={layout.compact()} overview={consoleState()?.panel() === "Overview"} />
                }>
                  <Show when={step()} keyed>{info =>
                    <Inspector {...info} logs={canReadLogs() ? logs : undefined} tab={panel()} change={changePanel} />
                  }</Show>
                </Show>
              }</Show>
            </Show>
          </PropertyPanel>
        }</Show>
      </div>
    </div>
  </>
}
