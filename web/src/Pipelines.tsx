import { createMemo, createResource, createSignal, For, lazy, Show, Switch, Match } from "solid-js"
import { ArrowRight, ChevronRight, CircleCheck, Folder, GitCommitHorizontal, Play, Search, Workflow } from "lucide-solid"
import { api, href, key, post, short, title, type Catalog, type Pipeline, type Revision } from "./catalog"
import { CopyButton, dateTime, duration, elapsed, label, request, Status, type Run } from "./model"
import { ExecutionDefaults, LaunchForm } from "./Launch"
import { Insights } from "./insightRoutes"
import "./pipelines.css"

const Triggers = lazy(() => import("./Triggers"))
const Sources = lazy(() => import("./Sources"))

type Props = {
  catalog: Catalog; runs: Run[]; admin: boolean; hash: string; now: number; refresh: () => void
}
type Selected = Props & { pipe: Pipeline }
const canRun = (p: Pipeline, admin: boolean) => p.state === "active" && (admin || p.allowRun)
const runURL = (r: Run) => `#${encodeURIComponent(r.id)}`

function Start(p: { pipe: Pipeline; admin: boolean; compact?: boolean }) {
  return <Show when={canRun(p.pipe, p.admin)} fallback={
    <small>{p.pipe.state === "active" ? "View only" : label(p.pipe.state)}</small>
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
  const command = `nebula publish --server ${location.origin}`
  return <>
    <Show when={projectName()}><div class="eyebrow"><a href="#@pipelines">All projects</a></div></Show>
    <div class="catalog-title">
      <h1>{projectName() || "Pipelines"}</h1>
      <Show when={p.admin}><details class="howto" open={!p.catalog.pipelines.length}>
        <summary>Publish a project</summary>
        <div class="sheet">
          <strong>From your project directory</strong>
          <p>Publish entries from nebula.json to this coordinator.</p>
          <div class="command"><code>{command}</code><CopyButton value={command} what="command" /></div>
          <p>Or start a local coordinator with <code>nebula serve --project .</code> to follow edits.</p>
        </div>
      </details></Show>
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
        <h2><Folder /> <Show when={!projectName()} fallback="Pipelines"><a href={"#@pipelines/"+project}>{project}</a></Show> <small>{pipes.length}</small></h2>
        <div class="sheet rows">
          <For each={pipes}>{pipe => <div class="pipeline-row">
            <a class="pipe-label" href={href(pipe)}>
              <span class="glyph"><Workflow /></span>
              <div><strong>{title(pipe)}</strong><p>{pipe.metadata.description || pipe.entry}</p></div>
            </a>
            <a class="hash" href={href(pipe) + "/revisions"}><GitCommitHorizontal /> {short(pipe.current)}</a>
            <Show when={latest().get(key(pipe))} fallback={<p>No runs yet</p>}>{run =>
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
  const pipeline = key(p.pipe)
  const history = createMemo(() => p.runs.filter(r => r.project && key(r) === pipeline))
  const stats = createMemo(() => {
    const completed = history().filter(r => r.status === "passed" || r.status === "failed")
    const times = completed.map(r => (r.endedAt || 0) - (r.startedAt || 0)).filter(t => t >= 0).sort((a,b) => a-b)
    const middle = Math.floor(times.length / 2)
    return {
      rate: completed.length ? Math.round(completed.filter(r => r.status === "passed").length / completed.length * 100) + "%" : "—",
      median: times.length ? duration(Math.round((times[middle] + times[(times.length - 1) - middle]) / 2)) : "—",
    }
  })
  return <>
    <Show when={p.overview}>
      <div class="sheet stats">
        <div><p>Total runs</p><strong>{history().length}</strong></div>
        <div><p>Success rate</p><strong>{stats().rate}</strong></div>
        <div><p>Median duration</p><strong>{stats().median}</strong></div>
        <div><p>Current revision</p><a class="hash" href={href(p.pipe)+"/revisions"}>{short(p.pipe.current)}</a></div>
      </div>
    </Show>
    <h2>{p.overview ? "Recent runs" : "Run history"}
      <Show when={p.overview && history().length > 8}><a href={href(p.pipe)+"/runs"}>View all <ArrowRight /></a></Show>
    </h2>
    <div class="sheet rows">
      <For each={p.overview ? history().slice(0,8) : history()} fallback={<p class="missing">This pipeline has no runs yet.</p>}>
        {r => <a class="run-row" href={runURL(r)}>
          <Status value={r.status} badge /><code>{r.id}</code>
          <span class="hash">{short(r.revision!)}</span><time>{r.startedAt && dateTime(r.startedAt)}</time>
          <span>{elapsed(r,p.now)}</span><ChevronRight />
        </a>}
      </For>
    </div>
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
        queue: form.get("queue"), priority: form.get("priority"), allowRun: form.has("allowRun"),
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
    <label class="inline"><input type="checkbox" name="allowRun" checked={original.allowRun} /> Allow runner credentials to launch the current revision</label>
    <Show when={message()}><div role="alert" class="error">{message()}</div></Show>
    <div class="form-end"><a href={href(p.pipe)}>Cancel</a><button type="submit" class="primary" disabled={busy()}>Save settings</button></div>
  </form>
}

type Files = Record<string,string>
function Compare(p: { pipe:Pipeline; digest:string }) {
  const [files] = createResource(() => [p.digest,p.pipe.current], ids =>
    Promise.all(ids.map(id => request<Files>(api(p.pipe)+"/sources?revision="+id))))
  const changes = createMemo(() => {
    const [a,b] = files() || [{},{}] as Files[]
    return [...new Set([...Object.keys(a), ...Object.keys(b)])].filter(k => a[k] !== b[k]).sort()
  })
  return <div class="sheet compare">
    <strong>{short(p.digest)} → {short(p.pipe.current)}</strong>
    <Show when={!files.loading} fallback={<p>Loading sources…</p>}>
      <For each={changes()} fallback={<p>Source files match. Entry point or runtime metadata differs.</p>}>{path =>
        <details><summary>{path}</summary><div class="form-pair">
          <For each={files()}>{f => <pre>{Object.hasOwn(f,path) ? f[path] : "File absent"}</pre>}</For>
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
        <Show when={r.digest === p.pipe.current} fallback={<Show when={p.admin}>
          <button onClick={() => setCompare(compare() === r.digest ? "" : r.digest)}>Compare</button>
          <button onClick={() => promote(r.digest)}>Make current</button>
        </Show>}>
          <span class="current"><CircleCheck /> Current</span>
        </Show>
        <Show when={canRun(p.pipe,p.admin) && (p.admin || r.digest === p.pipe.current)}>
          <a class="launch-link" href={`${href(p.pipe)}/run?revision=${r.digest}`}><Play /> Run</a>
        </Show>
      </div>}</For>
    </div>
    <Show when={compare()}>{id => <Compare pipe={p.pipe} digest={id()} />}</Show>
  </>
}

function Details(p: Selected) {
  const page = () => p.hash.split("?")[0].split("/")[3] || "overview"
  const [entries] = createResource(() => page() === "run" ? p.hash : page() === "revisions" && `${key(p.pipe)}:${p.pipe.version}`,
    () => request<Revision[]>(api(p.pipe)))
  return <Show when={page() !== "run"} fallback={
    <Show when={canRun(p.pipe,p.admin)} fallback={<p>Launching is unavailable for this pipeline.</p>}>
      <Show when={!entries.loading && entries()} keyed>{list => <LaunchForm pipe={p.pipe} admin={p.admin} catalog={p.catalog}
        revisions={list} query={new URLSearchParams(p.hash.split("?")[1])} />}</Show>
    </Show>
  }>
    <div class="eyebrow"><a href={"#@pipelines/"+p.pipe.project}>{p.pipe.project}</a> / {p.pipe.pipeline}</div>
    <div class="catalog-title"><h1>{title(p.pipe)}</h1><Start pipe={p.pipe} admin={p.admin} /></div>
    <p>{p.pipe.metadata.description || p.pipe.entry}</p>
    <div class="subnav">
      <For each={p.admin ? ["overview","runs","insights","revisions","triggers","settings"] : ["overview","runs","revisions"]}>{tab =>
        <a href={`${href(p.pipe)}/${tab}`} aria-current={page()===tab ? "page" : undefined}>{label(tab)}</a>
      }</For>
    </div>
    <Switch fallback={<History {...p} overview={page()!=="runs"} />}>
      <Match when={page()==="insights"}>
        <Show when={p.admin} fallback={<p>Insights require administrator access.</p>}>
          <Insights hash={p.hash} runs={p.runs} pipe={p.pipe} coordinator />
        </Show>
      </Match>
      <Match when={page()==="triggers" && p.admin}><Triggers catalog={p.catalog} hash={p.hash} pipe={p.pipe} /></Match>
      <Match when={page()==="settings" && p.admin}><Settings {...p} /></Match>
      <Match when={page()==="revisions"}><Show when={entries()}>{list => <Revisions {...p} entries={list()} />}</Show></Match>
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
