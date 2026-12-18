import { createQuery } from "./query"
import { createEffect, createMemo, createSignal, For, lazy, onCleanup, Show, Switch, Match, untrack } from "solid-js"
import { ArrowRight, ChevronDown, ChevronLeft, ChevronRight, CircleCheck, Folder, GitCommitHorizontal, Play, Search, Terminal, Workflow } from "@lucide/solid"
import { api, boundaryHref, canRun, href, key, post, short, title, type Catalog, type Pipeline, type Revision } from "./catalog"
import { CopyButton, dateTime, duration, elapsed, label, request, runHref, type Run } from "./model"
import { RunBadge } from "./RunPhase"
import { ExecutionDefaults, LaunchForm } from "./Launch"
import { createPager, Pager, watchRuns } from "./history"
import { Insights } from "./insightRoutes"

const Triggers = lazy(() => import("./Triggers"))
const Sources = lazy(() => import("./Sources"))

type Props = {
  catalog: Catalog; runs: Run[]; hasMore: boolean; admin: boolean; managed?: boolean; hash: string; now: number; refresh: () => void
}
type Selected = Props & { pipe: Pipeline }
type Stats = { total: number; passed: number; decided: number; pending: number; medianUs?: number }
const allowed = (p: Selected, action: string) => p.admin || p.catalog.permissions?.[key(p.pipe)]?.includes(action)
const canReadSources = (p: Selected) => allowed(p, "publish") || allowed(p, "sources")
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
    <a class={p.compact ? "launch-link" : "primary"} href={href(p.pipe) + "/run"}
      title={`Run ${title(p.pipe)} at ${short(p.pipe.current)}`}>
      <Play /> {p.compact ? "Run" : "Run pipeline"}
    </a>
  </Show>
}

function Publish() {
  const command = `nebula publish --server ${location.origin}`
  return <div class="sheet howto">
    <strong>From your project directory</strong>
    <p>Publish entries from <code>nebula.json</code> to this coordinator.</p>
    <div class="command"><code>{command}</code><CopyButton value={command} what="command" /></div>
    <p>Or start a local coordinator with <code>nebula serve --project .</code> to follow edits.</p>
  </div>
}

const batchSize = 100
function MoreRows(p: { remaining: number; more: () => void }) {
  return <Show when={p.remaining > 0}>
    <button class="launch-link pipeline-more" onClick={p.more}>Show more ({p.remaining} remaining)</button>
  </Show>
}

function PipelineIndex(p: Props) {
  const [query, search] = createSignal("")
  const [filter, setFilter] = createSignal("all")
  const [limit, setLimit] = createSignal(batchSize)
  const projectName = () => p.hash.split("/")[1] || ""
  const [publishing, setPublishing] = createSignal(false)
  const canPublish = () => p.admin || Object.values(p.catalog.permissions || {}).some(actions => actions.includes("publish"))
  const projects = createMemo(() => [...new Set(p.catalog.pipelines.map(pipe => pipe.project))])
  function reset() {
    search("")
    setFilter("all")
    setLimit(batchSize)
  }
  const matches = createMemo(() => {
    const q = query().toLowerCase().trim()
    const project = projectName(), state = filter()
    return p.catalog.pipelines.filter(pipe => {
      if (project && project !== pipe.project) return false
      if (state === "all" ? pipe.state === "archived" : pipe.state !== state) return false
      return !q || `${key(pipe)} ${title(pipe)} ${pipe.metadata.description || ""} ${pipe.entry} ${pipe.current}`.toLowerCase().includes(q)
    })
  })
  // Search the full catalog, but only mount the visible batch of rows.
  const groups = createMemo(() => {
    const groups = new Map<string, Pipeline[]>()
    for (const pipe of matches().slice(0, limit())) {
      if (!groups.has(pipe.project)) groups.set(pipe.project, [])
      groups.get(pipe.project)!.push(pipe)
    }
    return groups
  })
  const latest = createMemo(() => {
    const byPipeline = new Map<string, Run>()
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
    head = untrack(() => p.runs[0]?.id)
    return request<Record<string, Run>>(url)
  })
  refreshWhile(() => p.hasMore && !!head && !older.loading && !older.error &&
    (!p.runs.some(r => r.id === head) || Object.values(older.data || {}).some(pending)), older.refetch)
  return <>
    <Show when={projectName()}><div class="pipeline-path"><a href="#@pipelines" onClick={reset}><ChevronLeft /> All projects</a></div></Show>
    <div class="catalog-title pipeline-title">
      <h1>{projectName() || "Pipelines"}</h1>
      <Show when={canPublish() && p.catalog.pipelines.length}>
        <button class="launch-link publish-toggle" aria-expanded={publishing() ? "true" : "false"} onClick={() => setPublishing(!publishing())}>
          <Terminal /> Publish a project <ChevronDown />
        </button>
      </Show>
    </div>
    <Show when={canPublish() && (publishing() || !p.catalog.pipelines.length)}><Publish /></Show>
    <Show when={p.catalog.pipelines.length} fallback={<p class="missing">No pipelines published yet.</p>}>
      <div class="catalog-tools pipeline-tools">
        <label class="search"><Search />
          <input type="search" aria-label="Search pipelines" placeholder={projectName() ? "Search pipelines…" : "Search projects and pipelines…"}
            value={query()} onInput={e => { search(e.currentTarget.value); setLimit(batchSize) }}
            onKeyDown={e => { if (e.key === "Enter" && !e.isComposing && matches().length) location.hash = href(matches()[0]) }} />
        </label>
        <Show when={projects().length > 1}>
          <select aria-label="Project" value={projectName()} onChange={e => {
            reset()
            location.hash = e.currentTarget.value ? `#@pipelines/${e.currentTarget.value}` : "#@pipelines"
          }}>
            <option value="">All projects</option>
            <For each={projects()}>{project => <option value={project}>{project}</option>}</For>
          </select>
        </Show>
        <select aria-label="Filter pipelines" value={filter()} onChange={e => { setFilter(e.currentTarget.value); setLimit(batchSize) }}>
          <option value="all">All non-archived</option><option value="active">Active</option>
          <option value="disabled">Disabled</option><option value="archived">Archived</option>
        </select>
      </div>
      <Show when={older.error}><div role="alert" class="error">
        Could not load earlier runs. <button onClick={older.refetch}>Retry</button>
      </div></Show>
      <For each={[...groups().keys()]} fallback={
        <div class="sheet pipeline-empty">
          <strong>No matching pipelines</strong>
          <p>Try a different search or pipeline state.</p>
          <Show when={query() || filter() !== "all"}><button class="link" onClick={reset}>Clear filters</button></Show>
        </div>
      }>{project => <section class="sheet rows project-group">
        <div class="project-heading">
          <h2><Folder />
            <Show when={!projectName()} fallback="Pipelines">
              <a class="project-link" href={"#@pipelines/" + project} onClick={() => search("")}>{project} <ChevronRight /></a>
            </Show>
            <small>{groups().get(project)?.length}{matches()[limit()]?.project === project && "+"}</small>
            <Show when={p.admin && p.managed}><a class="project-boundary" href={boundaryHref(project)}>Project boundary</a></Show>
          </h2>
          <span>Current revision</span><span>Latest run</span>
        </div>
        <For each={groups().get(project)}>{pipe => <div class="pipeline-row">
          <a class="pipe-label" href={href(pipe)}>
            <span class="glyph"><Workflow /></span>
            <div><strong>{title(pipe)}</strong><p>{pipe.metadata.description || pipe.entry}</p></div>
          </a>
          <a class="hash" title={`Revision history · ${pipe.current}`} href={href(pipe) + "/revisions"}>
            <GitCommitHorizontal /> {short(pipe.current)}
          </a>
          <Show when={latest().get(key(pipe)) || p.hasMore && !older.error && older.data?.[key(pipe)]}
            fallback={<p>{older.loading ? "Loading…" : older.error ? "Unavailable" : "No runs yet"}</p>}>{run =>
            <a class="last-run" href={runHref(run().id)} title={run().id}>
              <RunBadge run={run()} />
              <Show when={run().startedAt}>{at => <time>{dateTime(at())}</time>}</Show>
            </a>
          }</Show>
          <Start pipe={pipe} admin={p.admin} compact />
        </div>}</For>
      </section>}</For>
      <MoreRows remaining={matches().length - limit()} more={() => setLimit(n => n + batchSize)} />
    </Show>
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
    () => p.overview && data.connected && { url: api(p.pipe) + "/stats", runs: data.runs.map(r => [r.id, r.status]) },
    ({ url }) => request<Stats>(url))
  refreshWhile(() => p.overview && !!data.next && !stats.loading && !stats.error &&
    (stats.data?.pending || 0) > data.runs.filter(pending).length, stats.refetch)
  return <>
    <Show when={p.overview && stats.data}>{s =>
      <dl class="sheet pipeline-stats">
        <div><dt>Total runs</dt><dd>{s().total}</dd></div>
        <div><dt>Success rate</dt><dd>{s().decided ? Math.round(100 * s().passed / s().decided) + "%" : "—"}</dd></div>
        <div><dt>Median duration</dt><dd>{duration(s().medianUs)}</dd></div>
        <div><dt>Current revision</dt><dd>
          <a class="hash" title={p.pipe.current} href={href(p.pipe) + "/revisions"}><GitCommitHorizontal /> {short(p.pipe.current)}</a>
        </dd></div>
      </dl>
    }</Show>
    <h2 class="pipeline-section">{p.overview ? "Recent runs" : "Run history"}
      <Show when={p.overview && data.next}><a href={href(p.pipe) + "/runs"}>View all <ArrowRight /></a></Show>
    </h2>
    <Show when={!data.connected}><p role="status">{data.ready ? "Reconnecting…" : "Loading runs…"}</p></Show>
    <div class="sheet rows">
      <Show when={data.runs.length}>
        <div class="run-row row-labels">
          <span>Phase</span><span>Run ID</span><span>Revision</span><span>Started</span><span>Duration</span>
        </div>
      </Show>
      <For each={data.runs} fallback={data.ready && <p class="missing">This pipeline has no runs yet.</p>}>
        {r => <a class="run-row" href={runHref(r.id)}>
          <RunBadge run={r} /><code title={r.id}>{r.id}</code>
          <span class="hash" title={r.revision}>{r.revision ? short(r.revision) : "—"}</span>
          <span class="run-timing"><time>{r.startedAt ? dateTime(r.startedAt) : "—"}</time><span>{elapsed(r, r.endedAt ?? p.now)}</span></span>
          <ChevronRight />
        </a>}
      </For>
    </div>
    <Show when={!p.overview}><Pager pager={pager} next={data.next} /></Show>
  </>
}

function Settings(p: Selected) {
  // Save the version the user actually edited, even if a publication
  // arrives through SSE while the form is open.
  const original = untrack(() => p.pipe)
  const [message, setMessage] = createSignal("")
  const [busy, setBusy] = createSignal(false)
  async function save(e: SubmitEvent & {currentTarget: HTMLFormElement}) {
    e.preventDefault()
    if (busy()) return
    const form = new FormData(e.currentTarget)
    setBusy(true)
    try {
      await post(api(p.pipe) + "/settings", {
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
      <select name="state">
        <For each={["active", "disabled", "archived"]}>{state => <option value={state} defaultSelected={original.state === state}>{label(state)}</option>}</For>
      </select>
    </label>
    <p>Disabling stops new launches. Archiving also hides this pipeline from the default list. Existing runs continue.</p>
    <Show when={p.admin}>
      <label class="inline"><input type="checkbox" name="allowRun" defaultChecked={original.allowRun} /> Allow runner credentials to launch the current revision</label>
    </Show>
    <Show when={message()}><div role="alert" class="error">{message()}</div></Show>
    <div class="form-end"><a href={href(p.pipe)}>Cancel</a><button type="submit" class="primary" disabled={busy()}>Save settings</button></div>
  </form>
}

type Files = Record<string, string>
function Compare(p: { pipe: Pipeline; digest: string }) {
  const files = createQuery(() => ({ url: api(p.pipe), ids: [p.digest, p.pipe.current] }), ({ url, ids }) =>
    Promise.all(ids.map(id => request<Files>(url + "/sources?revision=" + id))))
  const changes = createMemo(() => {
    if (files.error || !files.data) return []
    const [a, b] = files.data
    return [...new Set([...Object.keys(a), ...Object.keys(b)])].filter(k => a[k] !== b[k]).sort()
  })
  return <div class="revision-compare">
    <strong>{short(p.digest)} <ArrowRight class="inline-arrow" /> {short(p.pipe.current)} (current)</strong>
    <Switch>
      <Match when={files.error}><div class="error" role="alert">{files.error?.message} <button onClick={files.refetch}>Retry</button></div></Match>
      <Match when={files.loading}><p role="status">Loading sources…</p></Match>
      <Match when={files.data}>
        <For each={changes()} fallback={<p>Source files match. Entry point or runtime metadata differs.</p>}>{path =>
          <details><summary>{path}</summary><div class="form-pair">
            <For each={files.data}>{(f, i) => <div>
              <code>{short(i() ? p.pipe.current : p.digest)}</code>
              <pre>{Object.hasOwn(f, path) ? f[path] : "File absent"}</pre>
            </div>}</For>
          </div></details>
        }</For>
      </Match>
    </Switch>
  </div>
}

function Revisions(p: Selected & { entries: Revision[] }) {
  const [query, search] = createSignal("")
  const [limit, setLimit] = createSignal(batchSize)
  const [compare, setCompare] = createSignal("")
  const [busy, setBusy] = createSignal(false)
  const [error, fail] = createSignal("")
  const matches = createMemo(() => {
    const q = query().toLowerCase().trim()
    return q ? p.entries.filter(r => `${r.digest} ${r.entry} ${r.source}`.toLowerCase().includes(q)) : p.entries
  })
  async function promote(current: string) {
    if (busy()) return
    const { version, queue, priority, state, allowRun } = p.pipe
    setBusy(true)
    fail("")
    try {
      await post(api(p.pipe) + "/settings", { version, queue, priority, state, allowRun, current })
      setCompare("")
      p.refresh()
    } catch (e) { fail((e as Error).message) }
    finally { setBusy(false) }
  }
  return <>
    <div class="revision-tools">
      <h2>Revision history <small>{p.entries.length}</small></h2>
      <label class="search"><Search />
        <input type="search" aria-label="Search revisions" placeholder="Search revisions…"
          value={query()} onInput={e => { search(e.currentTarget.value); setLimit(batchSize) }} />
      </label>
    </div>
    <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
    <div class="sheet rows">
      <For each={matches().slice(0, limit())} fallback={<p class="missing">No matching revisions.</p>}>{r => {
        const current = () => r.digest === p.pipe.current
        const comparing = () => compare() === r.digest
        return <div>
          <div class="revision-row">
            <span class="hash" title={r.digest}><GitCommitHorizontal /> {short(r.digest)} <CopyButton what="digest" value={r.digest} /></span>
            <div class="revision-entry"><strong>{r.entry}</strong><p>{label(r.source)} · {dateTime(r.created)}</p></div>
            <Show when={current()} fallback={<>
              <Show when={canReadSources(p)}>
                <button aria-expanded={comparing() ? "true" : "false"} onClick={() => setCompare(comparing() ? "" : r.digest)}>
                  {comparing() ? "Hide" : "Compare"}
                </button>
              </Show>
              <Show when={p.admin}><button disabled={busy()} onClick={() => promote(r.digest)}>Make current</button></Show>
            </>}>
              <span class="current"><CircleCheck /> Current</span>
            </Show>
            <Show when={canRun(p.pipe, p.admin) && (p.admin || current())}>
              <a class="launch-link" title={`Run revision ${short(r.digest)}`} href={`${href(p.pipe)}/run?revision=${r.digest}`}><Play /> Run</a>
            </Show>
          </div>
          <Show when={canReadSources(p) && !current() && comparing()}><Compare pipe={p.pipe} digest={r.digest} /></Show>
        </div>
      }}</For>
    </div>
    <MoreRows remaining={matches().length - limit()} more={() => setLimit(n => n + batchSize)} />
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
  return <>
    <Show when={page() === "run"} fallback={
      <div class="pipeline-path detail-path"><a href={"#@pipelines/" + p.pipe.project}><ChevronLeft /> {p.pipe.project}</a></div>
    }>
      <div class="pipeline-path form-shell"><a href={href(p.pipe)}><ChevronLeft /> {key(p.pipe)}</a></div>
    </Show>
    <Show when={page() !== "run"} fallback={
      <Show when={canRun(p.pipe, p.admin)} fallback={<p>Launching is unavailable for this pipeline.</p>}>
        <Show when={!entries.loading && entries.data?.route === p.hash && entries.data} keyed
          fallback={<p class="form-shell" role="status">Loading revisions…</p>}>{entry =>
          <LaunchForm pipe={p.pipe} admin={p.admin} catalog={p.catalog} revisions={entry.list}
            current={entry.current} query={new URLSearchParams(entry.route.split("?")[1])} />
        }</Show>
      </Show>
    }>
      <div class="catalog-title pipeline-title"><h1>{title(p.pipe)}</h1><Start pipe={p.pipe} admin={p.admin} /></div>
      <p>{p.pipe.metadata.description || p.pipe.entry}</p>
      <Show when={p.catalog.permissions?.[key(p.pipe)]}>{actions =>
        <div class="pipeline-access">
          <details><summary>Your access</summary><p>{actions().join(", ")}</p></details>
          <Show when={p.admin && p.managed}><a class="link" href={boundaryHref(key(p.pipe))}>Execution boundary</a></Show>
        </div>
      }</Show>
      <div class="subnav pipeline-tabs">
        <For each={tabs()}>{tab =>
          <a href={`${href(p.pipe)}/${tab}`} aria-current={page() === tab ? "page" : undefined}>{label(tab)}</a>
        }</For>
      </div>
      <Switch fallback={<History {...p} overview />}>
        <Match when={page() === "runs"}><History {...p} overview={false} /></Match>
        <Match when={page() === "insights"}>
          <Show when={p.admin} fallback={<p>Insights require administrator access.</p>}>
            <Insights hash={p.hash} runs={p.runs} pipe={p.pipe} coordinator />
          </Show>
        </Match>
        <Match when={page() === "triggers" && p.admin}><Triggers catalog={p.catalog} hash={p.hash} pipe={p.pipe} /></Match>
        <Match when={page() === "settings" && allowed(p, "maintain")}><Settings {...p} /></Match>
        <Match when={page() === "revisions"}>
          <Show when={entries.data} fallback={<p role="status">Loading revisions…</p>}>{list =>
            <Revisions {...p} entries={list().list} />
          }</Show>
        </Match>
      </Switch>
    </Show>
  </>
}

export default function Pipelines(p: Props) {
  const selection = createMemo(() => {
    const [,project,pipe] = p.hash.split("/")
    return pipe ? `${project}/${pipe}` : ""
  })
  const pipe = createMemo(() => p.catalog.pipelines.find(item => key(item) === selection()))
  let scroll!: HTMLDivElement
  createEffect(() => p.hash.split("?")[0], () => { scroll.scrollTop = 0 })
  return <div ref={scroll} class="catalog scroll"><div class="catalog-body">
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
