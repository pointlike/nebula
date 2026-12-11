import { createEffect, createMemo, createResource, createSignal, ErrorBoundary, For, Match, onCleanup, onMount, Show, Suspense, Switch } from "solid-js"
import { render } from "solid-js/web"
import { createStore, reconcile } from "solid-js/store"
import { Tabs } from "@ark-ui/solid/tabs"
import {
  Boxes, CalendarDays, ChartNoAxesGantt, ChartSpline, CheckCheck, ChevronRight, Clock3, Database, ListFilter,
  History, Moon, Network, PanelLeft, Radio, Search, SquareTerminal, Sun, X, Zap,
} from "lucide-solid"
import { CopyButton, dateTime, Detail, elapsed, label, Log, recoveryCount, request, Run, Status, Step, stepStatus, time } from "./model"
import { Graph } from "./Graph"
import { Cluster } from "./Cluster"
import { Pipelines } from "./Pipelines"
import { analysisHref, Insights } from "./insightRoutes"
import { RunActions } from "./Launch"
import { post, type Catalog } from "./catalog"
import { artifacts, Artifacts, Inspector, Logs, Timeline } from "./Views"
import "./style.css"

const day = (run: Run) => {
  if (!run.startedAt) return "Earlier runs"
  const date = new Date(run.startedAt / 1000)
  const today = new Date()
  if (date.toDateString() === today.toDateString()) return "Today"
  today.setDate(today.getDate() - 1)
  if (date.toDateString() === today.toDateString()) return "Yesterday"
  return date.toLocaleDateString(undefined, { dateStyle: "medium" })
}

function Sidebar(p: { runs: Run[]; current?: string; db: string; now: number; close: () => void }) {
  const [query, setQuery] = createSignal("")
  const [status, setStatus] = createSignal("")
  const visible = createMemo(() => p.runs.filter(run =>
    (!status() || run.status === status()) && `${run.id} ${run.name} ${run.project || ""}/${run.pipeline || ""}`.toLowerCase().includes(query().trim().toLowerCase())))
  return <aside>
    <div class="brand"><img src="/nebula.svg" alt="" />Nebula
      <button class="icon" title="Hide run history" onClick={p.close}><PanelLeft /></button>
    </div>
    <div class="filters">
      <h2>Run history <small>{visible().length}</small></h2>
      <div>
        <label class="search"><Search /><input type="search" placeholder="Search runs…" aria-label="Search runs"
          value={query()} onInput={e => setQuery(e.currentTarget.value)} /></label>
        <label class="filter" classList={{ active: !!status() }} title="Filter by status"><ListFilter />
          <select aria-label="Filter by status" value={status()} onChange={e => setStatus(e.currentTarget.value)}>
            <option value="">All statuses</option>
            <For each={["passed", "failed", "running", "waiting", "canceled", "interrupted"]}>{s => <option value={s}>{label(s)}</option>}</For>
          </select>
        </label>
      </div>
      <Show when={status()}><button class="clear" onClick={() => setStatus("")}>{label(status())} <X /></button></Show>
    </div>
    <nav class="scroll">
      <For each={visible()} fallback={<p class="missing">{p.runs.length ? "No matching runs" : "No runs yet"}</p>}>
        {(run, i) => <>
          <Show when={!i() || day(visible()[i() - 1]) !== day(run)}><h3>{day(run)}</h3></Show>
          <a href={`#${encodeURIComponent(run.id)}`} aria-current={p.current === run.id ? "page" : undefined}
            onClick={() => { if (matchMedia("(max-width: 760px)").matches) p.close() }}>
            <Status value={run.status} />
            <div><strong>{run.name || run.id}</strong><span>{run.name ? run.id : label(run.status)}</span></div>
            <div><span>{elapsed(run, p.now)}</span><time>{run.startedAt ? time(run.startedAt) : ""}</time></div>
          </a>
        </>}
      </For>
    </nav>
    <footer><Database /><span title={p.db}>{p.db || "Local history"}</span></footer>
  </aside>
}

function RunView(p: { id: string; run: Run; now: number; coordinator?: boolean; runner?: boolean }) {
  const [detail, setDetail] = createStore<Detail>({ status: "", invocations: [] })
  const [logs, setLogs] = createSignal<Log[]>([])
  const [error, setError] = createSignal("")
  const [tab, setTab] = createSignal("Graph")
  const [selected, select] = createSignal<number>()
  const [canceling, setCanceling] = createSignal(false)
  const [resuming, setResuming] = createSignal(false)
  const id = encodeURIComponent(p.id)
  const nodes = () => detail.invocations || []
  const graphNodes = createMemo(() => nodes().filter(n => n.kind !== "pipeline" || n.parent))
  const timed = createMemo(() => nodes().filter(n => n.kind === "step" || n.kind === "timer" || n.kind === "signal"))
  const waitingSignals = createMemo(() => timed().filter(n => n.kind === "signal" && n.status === "waiting"))
  const steps = createMemo(() => nodes().filter(n => n.kind === "step"))
  const items = createMemo(() => artifacts(steps(), detail))
  const summary = createMemo(() => {
    let passed = 0, cached = 0, recoveries = 0, unknown = 0
    let firstUnknown: Step | undefined, firstRecovery: Step | undefined, blocker: Step | undefined
    for (const step of steps()) {
      if (step.status === "passed") passed++
      if (step.cache?.status === "hit") cached++
      if (step.recoveries) {
        recoveries += step.recoveries
        firstRecovery ??= step
      }
      if (stepStatus(step, detail) === "unknown") {
        unknown++
        firstUnknown ??= step
        if (step.recovery !== "repeat" || step.recoveries || (step.agent && step.agent !== "local")) blocker ??= step
      }
    }
    return { passed, cached, recoveries, unknown, firstUnknown: blocker ?? firstUnknown, firstRecovery, canResume: !blocker }
  })
  const active = createMemo(() => {
    if (selected() !== undefined) return selected()
    const list = timed()
    return (summary().firstUnknown || list.find(n => n.status === "failed") || list.find(n => n.status === "running") ||
      list.find(n => n.status === "waiting" && n.deadline === p.run.wakeAt) || waitingSignals()[0] ||
      summary().firstRecovery ||
      list.reduce<Step | undefined>((a, n) => !a || (a.durationUs || 0) < (n.durationUs || 0) ? n : a, undefined))?.id
  })
  let cursor = 0
  createEffect(() => {
    const { version, heartbeat, status } = p.run
    if (!version && !heartbeat && !status) return
    const controller = new AbortController()
    onCleanup(() => controller.abort())
    request<Detail>(`/api/run?id=${id}`, { signal: controller.signal }).then(data => {
      if (!controller.signal.aborted) {
        setDetail(reconcile(data))
        setError("")
      }
    }).catch(err => { if (!controller.signal.aborted) setError(err.message) })
  })
  createEffect(() => {
    if (p.run.logCursor <= cursor) return
    const controller = new AbortController()
    onCleanup(() => controller.abort())
    request<{ cursor: number; logs: Log[] }>(`/api/logs?id=${id}&after=${cursor}`, { signal: controller.signal })
      .then(data => {
        if (controller.signal.aborted) return
        cursor = data.cursor
        setLogs(prev => [...prev, ...data.logs])
      }).catch(err => { if (!controller.signal.aborted) setError(err.message) })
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
        <Show when={p.coordinator && !p.runner && p.run.status === "interrupted" && detail.status === "interrupted" && summary().canResume}>
          <button disabled={resuming()} onClick={resume}>Resume</button>
        </Show>
        <Show when={!p.runner && (p.run.status === "waiting" || (p.run.status === "running" && p.run.heartbeat))}>
          <button class="cancel" disabled={p.run.canceling || canceling()} onClick={cancel}>
            {p.run.canceling || canceling() ? "Canceling…" : "Cancel run"}
          </button>
        </Show>
      </div>
      <Show when={p.coordinator && p.run.revision}><RunActions run={p.run} admin={!p.runner} /></Show>
      <div class="metrics">
        <Show when={waitingSignals().length}>{count =>
          <span><Radio />{count() === 1 ? "Waiting for signal" : `Waiting for ${count()} signals`}</span>
        }</Show>
        <Show when={p.run.wakeAt}>{at =>
          <span><Clock3 />{at() <= p.now ? "Due since" : "Next deadline"} {dateTime(at())}</span>
        }</Show>
        <Show when={p.run.startedAt}>{at => <>
          <span><Clock3 />{elapsed(p.run, p.now)}</span>
          <span><CalendarDays />{new Date(at() / 1000).toLocaleDateString(undefined, { dateStyle: "medium" })}, {time(at())}</span>
        </>}</Show>
        <Show when={steps().length || !timed().some(n => n.kind === "signal")}>
          <span><CheckCheck />{summary().passed} / {steps().length} steps passed</span>
        </Show>
        <Show when={summary().cached}><span><Zap />{summary().cached} cached</span></Show>
        <Show when={summary().recoveries}><span><History />{recoveryCount(summary().recoveries)} scheduled</span></Show>
        <Show when={!p.runner}><a class="link" href={analysisHref(p.id)}><ChartSpline />Run analysis</a></Show>
      </div>
      <Show when={error() || detail.error || p.run.status === "interrupted"}>
        <div class="error" role="status">{error() || detail.error || <>
          No recent heartbeat.
          <Show when={summary().unknown}>{n => <>
            {" "}{n()} dispatched {n() === 1 ? "step has an unknown outcome" : "steps have unknown outcomes"}.
          </>}</Show>
        </>}</div>
      </Show>
    </section>
    <Tabs.Root class="workspace" value={tab()} onValueChange={e => setTab(e.value)} lazyMount>
      <Tabs.List>
        <Tabs.Trigger value="Graph"><Network />Graph</Tabs.Trigger>
        <Tabs.Trigger value="Timeline"><ChartNoAxesGantt />Timeline</Tabs.Trigger>
        <Tabs.Trigger value="Logs"><SquareTerminal />Logs</Tabs.Trigger>
        <Tabs.Trigger value="Artifacts"><Boxes />Artifacts<small>{items().length}</small></Tabs.Trigger>
      </Tabs.List>
      <Tabs.Content value="Graph">
        <Graph nodes={graphNodes()} now={p.now} run={detail} selected={active()} select={select} />
      </Tabs.Content>
      <Tabs.Content value="Timeline">
        <Timeline nodes={timed()} now={p.now} run={detail} selected={active()} select={select} />
      </Tabs.Content>
      <Tabs.Content value="Logs"><Logs logs={logs()} nodes={nodes()} /></Tabs.Content>
      <Tabs.Content value="Artifacts"><Artifacts items={items()} /></Tabs.Content>
      <Show when={["Graph", "Timeline"].includes(tab()) && nodes()[(active() || 0) - 1]} keyed>{node =>
        <Inspector node={node} nodes={nodes()} values={detail.values?.[node.id]} logs={logs()} now={p.now} run={detail}
          close={() => select(0)} select={select} />
      }</Show>
    </Tabs.Root>
  </>
}

function Empty(p: { db: string; coordinator?: boolean }) {
  const command = () => p.coordinator ? `nebula run --remote --server ${location.origin} examples/scheduling.ts`
    : `nebula run --db '${p.db.replaceAll("'", "'\\''")}' --id first --file README.md examples/manifest.ts`
  return <div class="blank welcome">
    <img src="/nebula.svg" alt="" />
    <h1>Watch your first run</h1>
    <p>Run a pipeline against this database in another terminal.<br />Its graph and logs will appear here automatically.</p>
    <div><code>{command()}</code><CopyButton what="command" value={command()} /></div>
  </div>
}

function App() {
  const [data, setData] = createStore<{ runs: Run[]; database: string; coordinator?: boolean; catalog?: number; runner?: boolean }>({ runs: [], database: "" })
  const [connected, setConnected] = createSignal(false)
  const [ready, setReady] = createSignal(false)
  const [open, setOpen] = createSignal(!matchMedia("(max-width: 760px)").matches)
  const [dark, setDark] = createSignal(localStorage.theme === "dark")
  const [hash, setHash] = createSignal(location.hash.slice(1))
  const [catalog, { refetch }] = createResource(() => data.catalog, () => request<Catalog>("/api/pipelines"))
  const admin = () => data.coordinator && !data.runner
  const cluster = () => admin() && hash() === "@cluster"
  const sources = () => admin() && (hash() === "@sources" || hash().startsWith("@sources?"))
  const triggers = () => sources() || admin() && (hash() === "@triggers" || hash().startsWith("@triggers?"))
  const pipelines = () => data.coordinator && (!hash() || hash() === "@pipelines" || hash().startsWith("@pipelines/"))
  const insights = () => /^@insights(?:[/?]|$)/.test(hash())
  const atRuns = () => !insights() && !cluster() && !pipelines() && !triggers()
  const [now, setNow] = createSignal(Date.now() * 1000)
  const current = createMemo(() => {
    if (!atRuns()) return
    return !hash() || hash() === "@runs" ? data.runs[0] : data.runs.find(r => encodeURIComponent(r.id) === hash())
  })
  createEffect(() => {
    document.documentElement.dataset.theme = localStorage.theme = dark() ? "dark" : "light"
    document.title = `${insights() ? "Insights" : pipelines() ? "Pipelines" : sources() ? "Sources" : triggers() ? "Triggers" : cluster() ? "Cluster" : current()?.id || "Runs"} · Nebula`
  })
  onMount(() => {
    const feed = new EventSource("/api/events")
    feed.onmessage = e => {
      setData(reconcile(JSON.parse(e.data)))
      setReady(true)
      setConnected(true)
    }
    feed.onerror = () => setConnected(false)
    const narrow = matchMedia("(max-width: 760px)")
    const resize = () => setOpen(!narrow.matches)
    narrow.addEventListener("change", resize)
    onCleanup(() => narrow.removeEventListener("change", resize))
    const navigate = () => setHash(location.hash.slice(1))
    window.addEventListener("hashchange", navigate)
    const clock = setInterval(() => { if (data.runs.some(run => run.status === "running" || run.status === "waiting")) setNow(Date.now() * 1000) }, 200)
    onCleanup(() => {
      feed.close()
      window.removeEventListener("hashchange", navigate)
      clearInterval(clock)
    })
  })
  return <>
    <Show when={open()}>
      <button class="scrim" aria-label="Dismiss run history" onClick={() => setOpen(false)} />
      <Sidebar runs={data.runs} current={current()?.id} now={now()} db={data.database} close={() => setOpen(false)} />
    </Show>
    <main>
      <header>
        <Show when={!open()}>
          <button class="icon" title="Show run history" onClick={() => setOpen(true)}><PanelLeft /></button>
        </Show>
        <div class="topnav">
          <Show when={data.coordinator}><a href="#@pipelines" aria-current={pipelines() ? "page" : undefined}>Pipelines</a></Show>
          <a href="#@runs" aria-current={atRuns() ? "page" : undefined}>Runs</a>
          <Show when={ready() && !data.runner}><a href="#@insights" aria-current={insights() ? "page" : undefined}>Insights</a></Show>
          <Show when={admin()}>
            <a href="#@triggers" aria-current={triggers() ? "page" : undefined}>Triggers</a>
            <a href="#@cluster" aria-current={cluster() ? "page" : undefined}>Cluster</a>
          </Show>
        </div>
        <Show when={current()}>{run => <>
          <ChevronRight /><code title={run().id}>{run().id}</code><CopyButton what="run ID" value={run().id} />
        </>}</Show>
        <span class="connection" classList={{ offline: !connected() }}>{connected() ? "Live" : "Connecting…"}</span>
        <button class="icon" title={dark() ? "Light theme" : "Dark theme"} onClick={() => setDark(!dark())}>
          <Show when={dark()} fallback={<Moon />}><Sun /></Show>
        </button>
      </header>
      <Switch fallback={<div class="blank">Waiting for run history… <a href="#@runs">View all runs</a></div>}>
        <Match when={!ready()}><div class="blank">Connecting to run history…</div></Match>
        <Match when={insights()}>
          <Show when={!data.runner} fallback={<div class="blank">Insights require administrator access. <a class="link" href="#@runs">View runs</a></div>}>
            <Suspense fallback={<div class="blank">Loading insights…</div>}>
              <Insights hash={hash()} runs={data.runs} coordinator={data.coordinator} />
            </Suspense>
          </Show>
        </Match>
        <Match when={pipelines() || triggers()}>
          <ErrorBoundary fallback={(err,reset) => <div class="error">{err.message} <button onClick={() => {void refetch();reset()}}>Retry</button></div>}>
            <Show when={catalog()} fallback={<div class="blank">Loading pipelines…</div>}>{result =>
              <Pipelines catalog={result()} runs={data.runs} now={now()} hash={hash()} admin={!data.runner} refresh={() => void refetch()} />
            }</Show>
          </ErrorBoundary>
        </Match>
        <Match when={cluster()}><Cluster /></Match>
        <Match when={current()?.id} keyed>{id =>
          <RunView id={id} run={current()!} now={now()} coordinator={data.coordinator} runner={data.runner} />
        }</Match>
        <Match when={!hash() || hash() === "@runs"}><Empty db={data.database} coordinator={data.coordinator} /></Match>
      </Switch>
    </main>
  </>
}

render(() => <App />, document.getElementById("app")!)
