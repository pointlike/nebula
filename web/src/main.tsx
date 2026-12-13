import { createQuery } from "./query"
import { createEffect, createMemo, createSignal, createStore, Errored, For, lazy, Match, onSettled, Show, Loading, reconcile, Switch } from "solid-js"
import { render } from "@solidjs/web"
import { Tabs } from "./Tabs"
import {
  Boxes, CalendarDays, ChartNoAxesGantt, ChartSpline, CheckCheck, ChevronRight, Clock3, CornerLeftUp, Database, GitFork,
  History, Link2, ListFilter, Moon, Network, PanelLeft, Radio, Search, SquareTerminal, Sun, X, Zap,
} from "@lucide/solid"
import { CopyButton, dateTime, deadline, Detail, elapsed, label, Log, recoveryCount, request, Run, runHref, Status, Step, stepStatus, time } from "./model"
import { Graph } from "./Graph"
import { createLineage, Lineage } from "./Lineage"
import { createPager, Pager, watchRuns, type Cursor } from "./history"
import { Pipelines } from "./Pipelines"
import { analysisHref, Insights } from "./insightRoutes"
import { RunActions } from "./Launch"
import { key, post, type Catalog } from "./catalog"
import { checkSession, createSession, type Me } from "./session"
import { artifacts, Artifacts, Inspector, Logs, RunArtifacts, Timeline } from "./Views"
import "./style.css"

const Cluster = lazy(() => import("./Cluster"))
const Simulations = lazy(() => import("./Simulations"))
const Storage = lazy(() => import("./Storage"))
const Access = lazy(() => import("./Access"))
const Login = lazy(() => import("./Login"))

const day = (run: Run) => {
  if (!run.startedAt) return "Earlier runs"
  const date = new Date(run.startedAt / 1000)
  const today = new Date()
  if (date.toDateString() === today.toDateString()) return "Today"
  today.setDate(today.getDate() - 1)
  if (date.toDateString() === today.toDateString()) return "Yesterday"
  return date.toLocaleDateString(undefined, { dateStyle: "medium" })
}

function Sidebar(p: { runs: Run[]; next?: Cursor; current?: string; db: string; now: number; close: () => void }) {
  const [query, setQuery] = createSignal("")
  const [status, setStatus] = createSignal("")
  const [search, setSearch] = createSignal("")
  const pager = createPager()
  let list!: HTMLElement
  createEffect(() => [query().trim(), search()] as const, ([value, previous]) => {
    if (value === previous) return
    const timer = setTimeout(() => { pager.reset(); setSearch(value) }, 200)
    return () => clearTimeout(timer)
  })
  const filtered = () => !!(search() || status() || !pager.atStart())
  const page = watchRuns(() => {
    if (!filtered()) return
    const q = pager.params()
    if (search()) q.set("q", search())
    if (status()) q.set("status", status())
    return q
  })
  createEffect(() => [search(), status(), pager.params()], () => { list.scrollTop = 0 })
  const visible = () => filtered() ? page.runs : p.runs
  const filter = (value: string) => { pager.reset(); setStatus(value) }
  return <aside>
    <div class="brand"><img src="/nebula.svg" alt="" />Nebula
      <button class="icon" title="Hide run history" onClick={p.close}><PanelLeft /></button>
    </div>
    <div class="filters">
      <h2>Run history <small>{visible().length}{(filtered() ? page.next : p.next) && "+"}</small></h2>
      <div>
        <label class="search"><Search /><input type="search" placeholder="Search runs…" aria-label="Search runs"
          value={query()} onInput={e => setQuery(e.currentTarget.value)} /></label>
        <label class={status() ? "filter active" : "filter"} title="Filter by status"><ListFilter />
          <select aria-label="Filter by status" value={status()} onChange={e => filter(e.currentTarget.value)}>
            <option value="">All statuses</option>
            <For each={["passed", "failed", "running", "waiting", "canceled", "interrupted"]}>{s => <option value={s}>{label(s)}</option>}</For>
          </select>
        </label>
      </div>
      <Show when={status()}><button class="clear" onClick={() => filter("")}>{label(status())} <X /></button></Show>
    </div>
    <nav class="scroll" ref={list}>
      <For each={visible()} fallback={<p class="missing">{filtered() && !page.connected ? "Loading runs…" : p.runs.length ? "No matching runs" : "No runs yet"}</p>}>
        {(run, i) => <>
          <Show when={!i() || day(visible()[i() - 1]) !== day(run)}><h3>{day(run)}</h3></Show>
          <a href={runHref(run.id)} aria-current={p.current === run.id ? "page" : undefined}
            onClick={() => { if (matchMedia("(max-width: 760px)").matches) p.close() }}>
            <Status value={run.status} />
            <div><strong>{run.name || run.id}</strong><span>{run.name ? run.id : label(run.status)}</span></div>
            <div><span>{elapsed(run, p.now)}</span><time>{run.startedAt ? time(run.startedAt) : ""}</time></div>
          </a>
        </>}
      </For>
    </nav>
    <Pager pager={pager} next={filtered() ? page.next : p.next} />
    <footer><Database /><span title={p.db}>{p.db || "Local history"}</span></footer>
  </aside>
}

function RunView(p: { id: string; run: Run; invocation?: number; now: number; coordinator?: boolean; runner?: boolean; catalog?: Catalog; me?: Me }) {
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

function App(p: { me?: Me }) {
  const [open, setOpen] = createSignal(!matchMedia("(max-width: 760px)").matches)
  const [dark, setDark] = createSignal(localStorage.theme === "dark")
  const [hash, setHash] = createSignal(location.hash.slice(1))
  const watch = createMemo(() => {
    const route = hash()
    if (route && !route.startsWith("@")) return route.split("?", 1)[0]
  })
  const invocation = createMemo(() => {
    if (!watch() || !hash().includes("?")) return
    const n = Number(new URLSearchParams(hash().split("?")[1]).get("invocation"))
    if (Number.isSafeInteger(n) && n > 0) return n
  })
  const data = watchRuns(() => new URLSearchParams(watch() ? `watch=${watch()}` : ""), () => { if (p.me) checkSession() })
  const catalog = createQuery(() => data.coordinator && [data.catalog, p.me], () => request<Catalog>("/api/pipelines"))
  const admin = () => data.coordinator && !data.runner && (p.me?.admin ?? true)
  const access = () => p.me && /^@access(?:[/?]|$)/.test(hash())
  const cluster = () => admin() && hash() === "@cluster"
  const sources = () => admin() && (hash() === "@sources" || hash().startsWith("@sources?"))
  const triggers = () => sources() || admin() && (hash() === "@triggers" || hash().startsWith("@triggers?"))
  const pipelines = () => data.coordinator && (!hash() || hash() === "@pipelines" || hash().startsWith("@pipelines/"))
  const insights = () => /^@insights(?:[/?]|$)/.test(hash())
  const simulations = () => /^@simulations(?:\?|$)/.test(hash())
  const canSimulate = () => !data.runner && (!data.coordinator || admin())
  const storage = () => hash() === "@storage"
  const atRuns = () => !access() && !insights() && !simulations() && !storage() && !cluster() && !pipelines() && !triggers()
  const [now, setNow] = createSignal(Date.now() * 1000)
  const current = createMemo(() => {
    if (!atRuns()) return
    if (!hash() || hash() === "@runs") return data.runs[0]
    return data.runs.find(r => encodeURIComponent(r.id) === watch()) ||
      (data.selected && encodeURIComponent(data.selected.id) === watch() ? data.selected : undefined)
  })
  createEffect(dark, enabled => {
    document.documentElement.dataset.theme = localStorage.theme = enabled ? "dark" : "light"
  })
  createEffect(() => `${access() ? "Access" : insights() ? "Insights" : simulations() ? "Simulations" : storage() ? "Storage" : pipelines() ? "Pipelines" : sources() ? "Sources" : triggers() ? "Triggers" : cluster() ? "Cluster" : current()?.id || "Runs"} · Nebula`,
    title => { document.title = title })
  onSettled(() => {
    const narrow = matchMedia("(max-width: 760px)")
    const resize = () => setOpen(!narrow.matches)
    narrow.addEventListener("change", resize)
    const navigate = () => setHash(location.hash.slice(1))
    window.addEventListener("hashchange", navigate)
    const active = (r: Run) => r.status === "running" || r.status === "waiting"
    const clock = setInterval(() => {
      if (data.next || data.runs.some(active) || (data.selected && active(data.selected))) setNow(Date.now() * 1000)
    }, 200)
    return () => {
      narrow.removeEventListener("change", resize)
      window.removeEventListener("hashchange", navigate)
      clearInterval(clock)
    }
  })
  return <>
    <Show when={open()}>
      <button class="scrim" aria-label="Dismiss run history" onClick={() => setOpen(false)} />
      <Sidebar runs={data.runs} next={data.next} current={current()?.id} now={now()} db={data.database} close={() => setOpen(false)} />
    </Show>
    <main>
      <header>
        <Show when={!open()}>
          <button class="icon" title="Show run history" onClick={() => setOpen(true)}><PanelLeft /></button>
        </Show>
        <div class="topnav">
          <Show when={data.coordinator}><a href="#@pipelines" aria-current={pipelines() ? "page" : undefined}>Pipelines</a></Show>
          <a href="#@runs" aria-current={atRuns() ? "page" : undefined}>Runs</a>
          <Show when={data.ready && !data.runner}>
            <a href="#@insights" aria-current={insights() ? "page" : undefined}>Insights</a>
            <Show when={canSimulate()}><a href="#@simulations" aria-current={simulations() ? "page" : undefined}>Simulations</a></Show>
            <Show when={admin()}>
              <a href="#@triggers" aria-current={triggers() ? "page" : undefined}>Triggers</a>
              <a href="#@cluster" aria-current={cluster() ? "page" : undefined}>Cluster</a>
            </Show>
            <a href="#@storage" aria-current={storage() ? "page" : undefined}>Storage</a>
          </Show>
          <Show when={p.me}><a href="#@access" title={p.me?.name} aria-current={access() ? "page" : undefined}>Access</a></Show>
        </div>
        <Show when={current()}>{run => <>
          <ChevronRight /><code title={run().id}>{run().id}</code><CopyButton what="run ID" value={run().id} />
        </>}</Show>
        <span class={data.connected ? "connection" : "connection offline"}>{data.connected ? "Live" : "Connecting…"}</span>
        <button class="icon" title={dark() ? "Light theme" : "Dark theme"} onClick={() => setDark(!dark())}>
          <Show when={dark()} fallback={<Moon />}><Sun /></Show>
        </button>
      </header>
      <Switch fallback={<div class="blank">Waiting for run history… <a href="#@runs">View all runs</a></div>}>
        <Match when={access() && p.me}>{me =>
          <Loading fallback={<div class="blank">Loading access…</div>}>
            <Access me={me()} hash={hash()} catalog={catalog.error ? undefined : catalog.data} />
          </Loading>
        }</Match>
        <Match when={!data.ready}><div class="blank">Connecting to run history…</div></Match>
        <Match when={insights()}>
          <Show when={!data.runner} fallback={<div class="blank">Insights require administrator access. <a class="link" href="#@runs">View runs</a></div>}>
            <Loading fallback={<div class="blank">Loading insights…</div>}>
              <Insights hash={hash()} runs={data.runs} coordinator={data.coordinator} />
            </Loading>
          </Show>
        </Match>
        <Match when={simulations()}>
          <Show when={canSimulate()} fallback={<div class="blank">Simulations require administrator access. <a class="link" href="#@runs">View runs</a></div>}>
            <Loading fallback={<div class="blank">Loading simulations…</div>}>
              <Simulations hash={hash()} runs={data.runs} user={p.me?.name} />
            </Loading>
          </Show>
        </Match>
        <Match when={storage()}>
          <Show when={!data.runner} fallback={<div class="blank">Storage requires administrator access. <a class="link" href="#@runs">View runs</a></div>}>
            <Loading fallback={<div class="blank">Loading storage…</div>}><Storage /></Loading>
          </Show>
        </Match>
        <Match when={pipelines() || triggers()}>
          <Errored fallback={(err,reset) => <div class="error">{String(err())} <button onClick={() => {void catalog.refetch();reset()}}>Retry</button></div>}>
            <Show when={catalog.data} fallback={<div class="blank">Loading pipelines…</div>}>{result =>
              <Pipelines catalog={result()} runs={data.runs} hasMore={!!data.next} now={now()} hash={hash()} admin={!!admin()}
                managed={p.me?.managed} refresh={() => void catalog.refetch()} />
            }</Show>
          </Errored>
        </Match>
        <Match when={cluster()}>
          <Loading fallback={<div class="blank">Loading cluster…</div>}><Cluster /></Loading>
        </Match>
        <Match when={current()?.id} keyed>{id =>
          <RunView id={id} run={current()!} invocation={invocation()} now={now()} coordinator={data.coordinator} runner={data.runner} me={p.me}
            catalog={catalog.error ? undefined : catalog.data} />
        }</Match>
        <Match when={!hash() || hash() === "@runs"}><Empty db={data.database} coordinator={data.coordinator} /></Match>
        <Match when={watch() && data.connected}><div class="blank">No history available for this run. <a class="link" href="#@runs">View all runs</a></div></Match>
      </Switch>
    </main>
  </>
}

function Dashboard() {
  const session = createSession()
  document.documentElement.dataset.theme = localStorage.theme === "dark" ? "dark" : "light"
  return <Switch fallback={<main class="blank">Connecting to Nebula…</main>}>
    <Match when={session.error}>{error =>
      <main class="blank"><p role="alert">Could not check your session. {error().message}</p><button class="link" onClick={checkSession}>Retry</button></main>
    }</Match>
    <Match when={session.data?.oidc !== undefined}>
      <Loading><Login oidc={!!session.data?.oidc} /></Loading>
    </Match>
    <Match when={session.data && (session.data?.me?.name || "standalone")} keyed>{_name => <App me={session.data?.me} />}</Match>
  </Switch>
}

render(() => <Dashboard />, document.getElementById("app")!)
