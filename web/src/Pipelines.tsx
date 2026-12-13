import { createQuery } from "./query"
import { createMemo, createSignal, For, lazy, onCleanup, Show, Switch, Match } from "solid-js"
import { ArrowRight, ChevronRight, CircleCheck, Folder, GitCommitHorizontal, Play, Search, Workflow } from "@lucide/solid"
import { api, boundaryHref, canRun, href, key, post, short, title, type Catalog, type Pipeline, type Revision } from "./catalog"
import { CopyButton, dateTime, duration, elapsed, label, request, Status, type Run } from "./model"
import { ExecutionDefaults, LaunchForm } from "./Launch"
import { createPager, Pager, watchRuns } from "./history"
import { Insights } from "./insightRoutes"
import "./pipelines.css"

const Triggers = lazy(() => import("./Triggers"))
const Sources = lazy(() => import("./Sources"))

type Props = {
  catalog: Catalog; runs: Run[]; hasMore: boolean; admin: boolean; managed?: boolean; hash: string; now: number; refresh: () => void
}
type Selected = Props & { pipe: Pipeline }
type Stats = { total: number; passed: number; decided: number; pending: number; medianUs?: number }
const allowed = (p: Selected, action: string) => p.admin || p.catalog.permissions?.[key(p.pipe)]?.includes(action)
const canReadSources = (p: Selected) => allowed(p, "publish") || allowed(p, "sources")
const runURL = (r: Run) => `#${encodeURIComponent(r.id)}`
const pending = (r: Run) => ["running", "waiting", "interrupted"].includes(r.status)

// Off-page completions don't change the visible SSE window.
function refreshWhile(needed: () => boolean, refresh: () => void) {
  const timer = setInterval(() => { if (!document.hidden && needed()) refresh() }, 15000)
  onCleanup(() => clearInterval(timer))
}

function Start(p: { pipe: Pipeline; admin: boolean; compact?: boolean }) {
  return <Show when={canRun(p.pipe, p.admin)} fallback={
    <small>{p.pipe.state === "active" ? "Unavailable" : label(p.pipe.state)}</small>
  }>
    <a class={p.compact ? "launch-link" : "primary"} href={href(p.pipe) + "/run"}>
      <Play /> {p.compact ? "Run" : "Run pipeline"}
    </a>
  </Show>
}

function PipelineIndex(p: Props) {
  const [query, search] = createSignal("")
  const [filter, setFilter] = createSignal("all")
  const projectName = () => p.hash.split("/")[1]
  const groups = createMemo(() => {
    const groups = new Map<string, Pipeline[]>()
    const q = query().toLowerCase().trim()
    for (const pipe of p.catalog.pipelines) {
      if (projectName() && projectName() !== pipe.project) continue
      if (filter() === "all" ? pipe.state === "archived" : pipe.state !== filter()) continue
      if (q && !`${key(pipe)} ${title(pipe)} ${pipe.metadata.description || ""}`.toLowerCase().includes(q)) continue
      if (!groups.has(pipe.project)) groups.set(pipe.project, [])
      groups.get(pipe.project)!.push(pipe)
    }
    return [...groups]
  })
  const latest = createMemo(() => {
    const byPipeline = new Map<string,Run>()
    for (const run of p.runs) if (run.project && !byPipeline.has(key(run))) byPipeline.set(key(run), run)
    return byPipeline
  })
  // Skip pipelines already covered by the feed. A burst can replace the
  // entire window between snapshots, so also check for a displaced head.
  let head: string | undefined
  const older = createQuery(() => {
    if (!p.hasMore || p.catalog.pipelines.every(pipe => latest().has(key(pipe)))) return false
    const q = new URLSearchParams()
    for (const k of [...latest().keys()].sort()) q.append("skip", k)
    return `/api/pipelines/latest?${q}`
  }, url => {
    head = p.runs[0]?.id
    return request<Record<string,Run>>(url)
  })
  refreshWhile(() => p.hasMore && !older.loading &&
    (!p.runs.some(r => r.id === head) || Object.values(older.data || {}).some(pending)), older.refetch)
  const command = `nebula publish --server ${location.origin}`
  return <>
    <Show when={projectName()}><div class="eyebrow"><a href="#@pipelines">All projects</a></div></Show>
    <div class="catalog-title">
      <h1>{projectName() || "Pipelines"}</h1>
      <Show when={p.admin || Object.values(p.catalog.permissions || {}).some(actions => actions.includes("publish"))}>
        <details class="howto" open={!p.catalog.pipelines.length}>
          <summary>Publish a project</summary>
          <div class="sheet">
            <strong>From your project directory</strong>
            <p>Publish entries from nebula.json to this coordinator.</p>
            <div class="command"><code>{command}</code><CopyButton value={command} what="command" /></div>
            <p>Or start a local coordinator with <code>nebula serve --project .</code> to follow edits.</p>
          </div>
        </details>
      </Show>
    </div>
    <div class="catalog-tools">
      <label class="search"><Search /><input type="search" aria-label="Search pipelines" placeholder="Search projects and pipelines…" value={query()} onInput={e => search(e.currentTarget.value)} /></label>
      <select aria-label="Filter pipelines" onChange={e => setFilter(e.currentTarget.value)}>
        <option value="all">All non-archived</option><option value="active">Active</option>
        <option value="disabled">Disabled</option><option value="archived">Archived</option>
      </select>
    </div>
    <For each={groups()} fallback={<p class="missing">{p.catalog.pipelines.length ? "No matching pipelines." : "No pipelines published yet."}</p>}>
      {([project, pipes]) => <section>
        <h2><Folder /> <Show when={!projectName()} fallback="Pipelines"><a href={"#@pipelines/"+project}>{project}</a></Show> <small>{pipes.length}</small>
          <Show when={p.admin && p.managed}><a href={boundaryHref(project)}>Project boundary</a></Show>
        </h2>
        <div class="sheet rows">
          <For each={pipes}>{pipe => <div class="pipeline-row">
            <a class="pipe-label" href={href(pipe)}>
              <span class="glyph"><Workflow /></span>
              <div><strong>{title(pipe)}</strong><p>{pipe.metadata.description || pipe.entry}</p></div>
            </a>
            <a class="hash" href={href(pipe) + "/revisions"}><GitCommitHorizontal /> {short(pipe.current)}</a>
            <Show when={latest().get(key(pipe)) || p.hasMore && older.data?.[key(pipe)]}
              fallback={<p>{older.loading ? "Loading…" : "No runs yet"}</p>}>{run =>
              <a class="last-run" href={runURL(run())}><Status value={run().status} badge />
                <time>{run().startedAt && dateTime(run().startedAt!)}</time>
              </a>
            }</Show>
            <Start pipe={pipe} admin={p.admin} compact />
          </div>}</For>
        </div>
      </section>}
    </For>
  </>
}

function History(p: Selected & { overview: boolean }) {
  const pager = createPager()
  const data = watchRuns(() => {
    const q = pager.params()
    q.set("project", p.pipe.project)
    q.set("pipeline", p.pipe.pipeline)
    if (p.overview) q.set("limit", "8")
    return q
  })
  const stats = createQuery(
    () => p.overview && data.connected && { url: api(p.pipe)+"/stats", runs: data.runs.map(r => [r.id, r.status]) },
    ({ url }) => request<Stats>(url))
  refreshWhile(() => p.overview && !!data.next && !stats.loading &&
    (stats.data?.pending || 0) > data.runs.filter(pending).length, stats.refetch)
  return <>
    <Show when={p.overview && stats.data}>{s =>
      <div class="sheet stats">
        <div><p>Total runs</p><strong>{s().total}</strong></div>
        <div><p>Success rate</p><strong>{s().decided ? Math.round(100 * s().passed / s().decided) + "%" : "—"}</strong></div>
        <div><p>Median duration</p><strong>{duration(s().medianUs)}</strong></div>
        <div><p>Current revision</p><a class="hash" href={href(p.pipe)+"/revisions"}>{short(p.pipe.current)}</a></div>
      </div>
    }</Show>
    <h2>{p.overview ? "Recent runs" : "Run history"}
      <Show when={p.overview && data.next}><a href={href(p.pipe)+"/runs"}>View all <ArrowRight /></a></Show>
    </h2>
    <Show when={!data.connected}><p role="status">{data.ready ? "Reconnecting…" : "Loading runs…"}</p></Show>
    <div class="sheet rows">
      <For each={data.runs} fallback={data.ready && <p class="missing">This pipeline has no runs yet.</p>}>
        {r => <a class="run-row" href={runURL(r)}>
          <Status value={r.status} badge /><code>{r.id}</code>
          <span class="hash">{short(r.revision!)}</span><time>{r.startedAt && dateTime(r.startedAt)}</time>
          <span>{elapsed(r,p.now)}</span><ChevronRight />
        </a>}
      </For>
    </div>
    <Show when={!p.overview}><Pager pager={pager} next={data.next} /></Show>
  </>
}

function Settings(p: Selected) {
  // Save the version the user actually edited, even if a publication
  // arrives through SSE while the form is open.
  const original = p.pipe
  const [message,setMessage] = createSignal("")
  const [busy,setBusy] = createSignal(false)
  async function save(e: SubmitEvent & {currentTarget: HTMLFormElement}) {
    e.preventDefault()
    const form = new FormData(e.currentTarget)
    setBusy(true)
    try {
      await post(api(p.pipe)+"/settings", {
        version: original.version, current: original.current, state: form.get("state"),
        queue: form.get("queue"), priority: form.get("priority"), allowRun: p.admin ? form.has("allowRun") : undefined,
      })
      p.refresh()
      location.hash = href(p.pipe)
    } catch (e) { setMessage((e as Error).message); setBusy(false) }
  }
  return <form class="sheet form-shell" onSubmit={save}>
    <h3>Execution defaults</h3>
    <ExecutionDefaults entry={original} queues={p.catalog.queues} priority={original.priority} queue={original.queue} />
    <label>Pipeline state
      <select name="state" value={original.state}>
        <option value="active">Active</option><option value="disabled">Disabled</option><option value="archived">Archived</option>
      </select>
    </label>
    <p>Disabling stops new launches. Archiving also hides this pipeline from the default list. Existing runs continue.</p>
    <Show when={p.admin}>
      <label class="inline"><input type="checkbox" name="allowRun" checked={original.allowRun} /> Allow runner credentials to launch the current revision</label>
    </Show>
    <Show when={message()}><div role="alert" class="error">{message()}</div></Show>
    <div class="form-end"><a href={href(p.pipe)}>Cancel</a><button type="submit" class="primary" disabled={busy()}>Save settings</button></div>
  </form>
}

type Files = Record<string,string>
function Compare(p: { pipe:Pipeline; digest:string }) {
  const files = createQuery(() => [p.digest,p.pipe.current], ids =>
    Promise.all(ids.map(id => request<Files>(api(p.pipe)+"/sources?revision="+id))))
  const changes = createMemo(() => {
    const [a,b] = files.data || [{},{}] as Files[]
    return [...new Set([...Object.keys(a), ...Object.keys(b)])].filter(k => a[k] !== b[k]).sort()
  })
  return <div class="sheet compare">
    <strong>{short(p.digest)} → {short(p.pipe.current)}</strong>
    <Show when={!files.loading} fallback={<p>Loading sources…</p>}>
      <For each={changes()} fallback={<p>Source files match. Entry point or runtime metadata differs.</p>}>{path =>
        <details><summary>{path}</summary><div class="form-pair">
          <For each={files.data}>{f => <pre>{Object.hasOwn(f,path) ? f[path] : "File absent"}</pre>}</For>
        </div></details>
      }</For>
    </Show>
  </div>
}

function Revisions(p: Selected & { entries: Revision[] }) {
  const [compare,setCompare] = createSignal("")
  const [error,fail] = createSignal("")
  async function promote(current:string) {
    const { version,queue,priority,state,allowRun } = p.pipe
    try {
      await post(api(p.pipe)+"/settings", {version,queue,priority,state,allowRun,current})
      setCompare("")
      p.refresh()
    } catch(e) {fail((e as Error).message)}
  }
  return <>
    <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
    <div class="sheet rows">
      <For each={p.entries}>{r => <div class="revision-row">
        <span class="hash"><GitCommitHorizontal /> {short(r.digest)} <CopyButton what="digest" value={r.digest} /></span>
        <div><strong>{r.entry}</strong><p>{label(r.source)} · {dateTime(r.created)}</p></div>
        <Show when={r.digest === p.pipe.current} fallback={<>
          <Show when={canReadSources(p)}>
            <button onClick={() => setCompare(compare() === r.digest ? "" : r.digest)}>Compare</button>
          </Show>
          <Show when={p.admin}><button onClick={() => promote(r.digest)}>Make current</button></Show>
        </>}>
          <span class="current"><CircleCheck /> Current</span>
        </Show>
        <Show when={canRun(p.pipe,p.admin) && (p.admin || r.digest === p.pipe.current)}>
          <a class="launch-link" href={`${href(p.pipe)}/run?revision=${r.digest}`}><Play /> Run</a>
        </Show>
      </div>}</For>
    </div>
    <Show when={canReadSources(p) && compare()}>{id => <Compare pipe={p.pipe} digest={id()} />}</Show>
  </>
}

function Details(p: Selected) {
  const page = () => p.hash.split("?")[0].split("/")[3] || "overview"
  const tabs = () => ["overview", "runs", ...(p.admin ? ["insights"] : []), "revisions",
    ...(p.admin ? ["triggers"] : []), ...(allowed(p, "maintain") ? ["settings"] : [])]
  // Pin the open launch form to its initial revision across catalog updates.
  const source = createMemo(() => {
    const route = page() === "run" ? canRun(p.pipe, p.admin) && p.hash
      : page() === "revisions" && `${key(p.pipe)}:${p.pipe.version}`
    if (route) return { route, url: api(p.pipe), current: p.pipe.current }
  }, { equals: (a, b) => a?.route === b?.route })
  const entries = createQuery(source, async ({ url, route, current }) =>
    ({ route, current, list: await request<Revision[]>(url) }))
  return <Show when={page() !== "run"} fallback={
    <Show when={canRun(p.pipe,p.admin)} fallback={<p>Launching is unavailable for this pipeline.</p>}>
      <Show when={!entries.loading && entries.data?.route === p.hash && entries.data} keyed>{entry =>
        <LaunchForm pipe={p.pipe} admin={p.admin} catalog={p.catalog} revisions={entry.list}
          current={entry.current} query={new URLSearchParams(entry.route.split("?")[1])} />
      }</Show>
    </Show>
  }>
    <div class="eyebrow"><a href={"#@pipelines/"+p.pipe.project}>{p.pipe.project}</a> / {p.pipe.pipeline}</div>
    <div class="catalog-title"><h1>{title(p.pipe)}</h1><Start pipe={p.pipe} admin={p.admin} /></div>
    <p>{p.pipe.metadata.description || p.pipe.entry}</p>
    <Show when={p.catalog.permissions?.[key(p.pipe)]}>{actions =>
      <p class="pipeline-access">Your access: {actions().join(", ")}{" "}
        <Show when={p.admin && p.managed}><a class="link" href={boundaryHref(key(p.pipe))}>Execution boundary</a></Show>
      </p>
    }</Show>
    <div class="subnav">
      <For each={tabs()}>{tab =>
        <a href={`${href(p.pipe)}/${tab}`} aria-current={page()===tab ? "page" : undefined}>{label(tab)}</a>
      }</For>
    </div>
    <Switch fallback={<History {...p} overview />}>
      <Match when={page()==="runs"}><History {...p} overview={false} /></Match>
      <Match when={page()==="insights"}>
        <Show when={p.admin} fallback={<p>Insights require administrator access.</p>}>
          <Insights hash={p.hash} runs={p.runs} pipe={p.pipe} coordinator />
        </Show>
      </Match>
      <Match when={page()==="triggers" && p.admin}><Triggers catalog={p.catalog} hash={p.hash} pipe={p.pipe} /></Match>
      <Match when={page()==="settings" && allowed(p, "maintain")}><Settings {...p} /></Match>
      <Match when={page()==="revisions"}><Show when={entries.data}>{list => <Revisions {...p} entries={list().list} />}</Show></Match>
    </Switch>
  </Show>
}

export function Pipelines(p: Props) {
  const selection = createMemo(() => {
    const [,project,pipe] = p.hash.split("/")
    return pipe ? `${project}/${pipe}` : ""
  })
  const pipe = createMemo(() => p.catalog.pipelines.find(item => key(item)===selection()))
  return <div class="catalog scroll"><div class="catalog-body">
    <For each={p.catalog.diagnostics}>{message => <div class="error">{message}</div>}</For>
    <Switch fallback={<PipelineIndex {...p} />}>
      <Match when={p.admin && p.hash.split("?")[0] === "@triggers"}><Triggers catalog={p.catalog} hash={p.hash} /></Match>
      <Match when={p.admin && p.hash.split("?")[0] === "@sources"}><Sources hash={p.hash} /></Match>
      <Match when={selection()}>
        <Show when={pipe() && selection()} keyed fallback={<p>Pipeline not found. <a href="#@pipelines">Browse pipelines</a></p>}>{_id =>
          <Details {...p} pipe={pipe()!} />
        }</Show>
      </Match>
    </Switch>
  </div></div>
}
