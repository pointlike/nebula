import { createQuery } from "./query"
import { createEffect, createMemo, createSignal, Errored, For, lazy, Match, onSettled, Show, Loading, Switch } from "solid-js"
import { render } from "@solidjs/web"
import { ChevronRight, Database, ListFilter, Moon, PanelLeft, Search, Sun, X } from "@lucide/solid"
import { CopyButton, elapsed, label, request, Run, runHref, Status, time } from "./model"
import { RunView } from "./RunView"
import { createPager, Pager, watchRuns, type Cursor } from "./history"
import { Pipelines } from "./Pipelines"
import { Insights } from "./insightRoutes"
import { type Catalog } from "./catalog"
import { checkSession, createSession, type Me } from "./session"
import "./style.css"
import "./shell.css"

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
