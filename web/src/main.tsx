import { createEffect, createMemo, createSignal, Errored, lazy, Loading, Match, onSettled, Show, Switch } from "solid-js"
import { render } from "@solidjs/web"
import { createQuery } from "./query"
import { request, type Run } from "./model"
import { RunView } from "./RunView"
import { runRoute } from "./logOutput"
import { watchRuns } from "./history"
import { Insights } from "./insightRoutes"
import { type Catalog } from "./catalog"
import { currentDestination, workspaceRoute } from "./navRoutes"
import { checkSession, createSession, type Me } from "./session"
import { applyAppearance } from "./preferences"
import { destinations, Navigation } from "./Navigation"
import "./pipelines.css"
import "./style.css"
import "./shell.css"

const Appearance = lazy(() => import("./Appearance"))
const Overview = lazy(() => import("./Overview"))
const Runs = lazy(() => import("./Runs"))
const Pipelines = lazy(() => import("./Pipelines"))
const Cluster = lazy(() => import("./Cluster"))
const Pools = lazy(() => import("./Pools"))
const Resources = lazy(() => import("./Resources"))
const Simulations = lazy(() => import("./Simulations"))
const Storage = lazy(() => import("./Storage"))
const Access = lazy(() => import("./Access"))
const Login = lazy(() => import("./Login"))
const Setup = lazy(() => import("./Setup"))

function App(p: { me?: Me }) {
  const [hash, setHash] = createSignal(location.hash.slice(1))
  const watch = createMemo(() => {
    const route = hash()
    if (route && !route.startsWith("@")) return route.split("?", 1)[0]
  })
  const route = createMemo(() => runRoute(watch() ? hash() : ""))
  const data = watchRuns(() => new URLSearchParams(watch() ? `watch=${watch()}` : ""), () => { if (p.me) checkSession() })
  // Only scoped catalogs vary with the caller's grants. Admin sessions
  // reconnect too when another user's credentials or access change.
  const audience = createMemo(() => p.me?.admin || p.me)
  const catalog = createQuery(() => data.coordinator && [data.catalog, audience()], () => request<Catalog>("/api/pipelines"))
  const admin = () => data.coordinator && !data.runner && (p.me?.admin ?? true)
  const clusterMemory = createMemo(() => admin() ? new Map<string, unknown>() : undefined)
  const pages = createMemo(() => destinations(data, !!admin(), p.me))
  const workspace = createMemo(() => workspaceRoute(hash(), !!data.coordinator))
  const section = createMemo(() => workspace().section)
  const project = createMemo(() => workspace().project)
  const projects = createMemo(() => catalog.error || !catalog.data ? [] :
    [...new Set(catalog.data.pipelines.map(pipe => pipe.project))].sort())
  const page = createMemo(() => currentDestination(pages(), hash(), section()))
  const [now, setNow] = createSignal(Date.now() * 1000)
  const current = createMemo<Run | undefined>(() => {
    const id = watch()
    if (!id) return
    return data.runs.find(r => encodeURIComponent(r.id) === id) ||
      (data.selected && encodeURIComponent(data.selected.id) === id ? data.selected : undefined)
  })
  createEffect(() => [current()?.id || page()?.name || "Workspace", project(), "Nebula"].filter(Boolean).join(" · "),
    title => { document.title = title })
  // Filtered history can include active runs outside the live window.
  const active = (r: Run) => r.status === "running" || r.status === "waiting"
  createEffect(() => {
    if (data.next || data.runs.some(active) || data.selected && active(data.selected)) return 200
    // Revision ages also tick before a workspace's first launch.
    return data.runs.length || section() === "@pipelines" ? 1000 : 0
  }, interval => {
    if (!interval) return
    const tick = () => { if (!document.hidden) setNow(Date.now() * 1000) }
    tick()
    const clock = setInterval(tick, interval)
    return () => clearInterval(clock)
  })
  onSettled(() => {
    const navigate = () => setHash(location.hash.slice(1))
    window.addEventListener("hashchange", navigate)
    return () => window.removeEventListener("hashchange", navigate)
  })
  return <Navigation feed={data} pages={pages()} page={page()} hash={hash()} me={p.me} current={current()}
    catalog={catalog.error ? undefined : catalog.data} now={now()} admin={!!admin()} projects={projects()}
    project={project() || current()?.project}>
    <Switch fallback={<div class="blank">Waiting for run history… <a class="link" href="#@runs">View runs</a></div>}>
      <Match when={!data.ready}><div class="blank">Connecting to run history…</div></Match>
      <Match when={page()?.path === "@access/setup"}>
        <Loading fallback={<div class="blank">Loading setup…</div>}>
          <Setup local cancel={() => location.hash = "@access/settings"} />
        </Loading>
      </Match>
      <Match when={!page()}>
        <div class="blank">This page is unavailable in your workspace. <a class="link" href="#@runs">View runs</a></div>
      </Match>
      <Match when={section() === "@appearance"}>
        <Loading fallback={<div class="blank">Loading appearance…</div>}>
          <Appearance runs={data.runs} now={now()} />
        </Loading>
      </Match>
      <Match when={workspace().list}>
        <Loading fallback={<div class="blank">Loading runs…</div>}>
          <Runs feed={data} admin={!!admin()} project={project()} phase={workspace().phase} now={now()} hash={hash()}
            projects={projects()} pipelines={catalog.error ? [] : catalog.data?.pipelines ?? []} />
        </Loading>
      </Match>
      <Match when={section() === "@access" && p.me}>{me =>
        <Loading fallback={<div class="blank">Loading account…</div>}>
          <Access me={me()} hash={hash()} catalog={catalog.error ? undefined : catalog.data} />
        </Loading>
      }</Match>
      <Match when={section() === "@resources" && admin()}>
        <Loading fallback={<div class="blank">Loading resources…</div>}>
          <Resources hash={hash()} managed={p.me?.managed} />
        </Loading>
      </Match>
      <Match when={section() === "@insights"}>
        <Loading fallback={<div class="blank">Loading insights…</div>}>
          <Insights hash={hash()} runs={data.runs} coordinator={!!data.coordinator}
            pipelines={catalog.error ? undefined : catalog.data?.pipelines} />
        </Loading>
      </Match>
      <Match when={section() === "@simulations"}>
        <Loading fallback={<div class="blank">Loading simulations…</div>}>
          <Simulations hash={hash()} runs={data.runs} user={p.me?.name} pipelines={catalog.error ? undefined : catalog.data?.pipelines} />
        </Loading>
      </Match>
      <Match when={section() === "@storage"}>
        <Loading fallback={<div class="blank">Loading storage…</div>}><Storage hash={hash()} coordinator={!!data.coordinator} /></Loading>
      </Match>
      <Match when={["@overview", "@pipelines", "@triggers", "@sources"].includes(section())}>
        <Errored fallback={(err, reset) => <div class="error" role="alert">{String(err())} <button onClick={() => { void catalog.refetch(); reset() }}>Retry</button></div>}>
          <Show when={catalog.data} fallback={<div class="blank">Loading pipelines…</div>}>{result =>
            <Loading fallback={<div class="blank">Loading {page()?.name}…</div>}>
              <Show when={section() === "@overview" && (audience() ?? true)} keyed fallback={
                <Pipelines catalog={result()} projects={projects()} runs={data.runs} hasMore={!!data.next} now={now()} hash={hash()} admin={!!admin()}
                  managed={p.me?.managed} refresh={() => void catalog.refetch()} />
              }>{_audience =>
                <Overview catalog={result()} projects={projects()} project={project() || ""} runs={data.runs} now={now()}
                  admin={!!admin()} local={p.me?.managed === false} />
              }</Show>
            </Loading>
          }</Show>
        </Errored>
      </Match>
      <Match when={section() === "@pools" && admin()}>
        <Loading fallback={<div class="blank">Loading worker pools…</div>}><Pools /></Loading>
      </Match>
      <Match when={section() === "@cluster" && clusterMemory()}>{memory =>
        <Loading fallback={<div class="blank">Loading cluster…</div>}>
          <Cluster hash={hash()} now={now()} memory={memory()} />
        </Loading>
      }</Match>
      <Match when={current()?.id} keyed>{id =>
        <RunView id={id} run={current()!} route={route()} now={now()} coordinator={data.coordinator} runner={data.runner} me={p.me}
          pages={pages()} catalog={catalog.error ? undefined : catalog.data} />
      }</Match>
      <Match when={data.connected}><div class="blank">No history available for this run. <a class="link" href="#@runs">View runs</a></div></Match>
    </Switch>
  </Navigation>
}

function Dashboard() {
  const session = createSession()
  applyAppearance()
  return <Switch fallback={<main class="blank">Connecting to Nebula…</main>}>
    <Match when={session.error}>{error =>
      <main class="blank"><p role="alert">Could not check your session. {error().message}</p><button class="link" onClick={checkSession}>Retry</button></main>
    }</Match>
    <Match when={session.data?.oidc !== undefined}>
      <Loading><Login oidc={!!session.data?.oidc} setup={!!session.data?.setup} /></Loading>
    </Match>
    <Match when={session.data && (session.data?.me?.name || "standalone")} keyed>{_name => <App me={session.data?.me} />}</Match>
  </Switch>
}

render(() => <Dashboard />, document.getElementById("app")!)
