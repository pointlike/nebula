import { createEffect, createMemo, createSignal, createUniqueId, For, Repeat, Show, untrack } from "solid-js"
import {
  ArrowUpDown, ChevronDown, ChevronLeft, ChevronRight, GitCommitHorizontal, History, Play, Search,
  SquareDashed, Upload, X,
} from "@lucide/solid"
import { boundaryHref } from "./admin/routes"
import { canRun, description, href, key, short, title, type Catalog, type Pipeline } from "./catalog"
import { RunLauncher } from "./RunLauncher"
import { ListHeading } from "./ListPage"
import { age, CopyButton, elapsed, label, request, runHref, runPhase, RunStart, Status, type Run } from "./model"
import { projectHref, runFilters } from "./navRoutes"
import { projectColor } from "./ProjectIcon"
import {
  activityWindow, catalogWindow, historySize, pageSize, pageStart, rankPipelines, recentBatches, recentPage,
  type Activity, type Batch, type Continuation, type RecentPage, type RecentRun,
} from "./pipelineHistory"
import { runLabel } from "./RunPhase"
import "./pipelineCatalog.css"

const refreshDelay = 15_000
const compare = new Intl.Collator(undefined, { numeric: true }).compare
const orders = { activity: "Latest activity", name: "Name", duration: "Duration" }
const states = ["", "active", "disabled", "archived"] as const
const phases = runFilters.filter(value => value !== "active")
type Props = {
  catalog: Catalog; projects: string[]; runs: Run[]; hasMore: boolean; hash: string; now: number; admin: boolean; managed?: boolean
}

function createHistory(p: Props, project: () => string, scope: (activity: Activity) => ReturnType<typeof catalogWindow>) {
  const [batch, receive] = createSignal<Batch>()
  const [older, extend] = createSignal<Continuation>()
  const [failed, fail] = createSignal(false)
  const [attempt, retry] = createSignal(0)
  // watchRuns temporarily hides its cursor when leaving a pinned run.
  // A full shell window alone can't establish that a quiet pipeline never ran.
  const more = () => p.hasMore || p.runs.length === pageSize
  const activity = createMemo<Activity>(prev => activityWindow(p.runs, more(), project(), prev, older()))
  const selection = createMemo(() => scope(activity()))
  const page = createMemo<RecentPage>(prev => recentPage(selection().keys, p.runs, more(), prev, batch()))
  // One request at a time. Live updates within a window don't restart the
  // request, and only unfinished runs outside the feed need polling.
  const plan = createMemo(() => {
    const { missing, pending } = page()
    return { before: selection().before, watch: !missing.size, keys: missing.size ? [...missing] : pending }
  }, { equals: (a, b) => a.before === b.before && a.watch === b.watch &&
    a.keys.length === b.keys.length && a.keys.every((k, i) => k === b.keys[i]) })
  createEffect(() => [plan(), attempt()] as const, ([{ before, keys, watch }, attempt], previous) => {
    fail(false)
    if (!before && !keys.length) return
    const controller = new AbortController()
    const { signal } = controller
    let timer: number
    function paused() {
      if (signal.aborted) return true
      if (!document.hidden) return false
      document.addEventListener("visibilitychange", read, { once: true, signal })
      return true
    }
    async function read() {
      try {
        if (before) {
          if (paused()) return
          const params = new URLSearchParams({ before: String(before.startedAt), beforeID: before.id, limit: "200" })
          if (project()) params.set("project", project())
          const data = await request<Omit<Continuation, "before">>(`/api/runs?${params}`, { signal })
          if (!signal.aborted) extend({ before, ...data })
          return
        }
        const { generation, rows } = page()
        const result = new Map<string, RecentRun[]>()
        const known = new Set<string>()
        for (const params of recentBatches(keys)) {
          if (paused()) return
          const data = await request<Record<string, RecentRun[]>>(`/api/pipelines/recent?${params}`, { signal })
          if (signal.aborted) return
          // Coalesce bursts that displaced the entire live window.
          if (generation !== page().generation) {
            timer = window.setTimeout(read, 500)
            return
          }
          for (const k of params.getAll("key")) {
            // The server omits keys that the caller can no longer view.
            if (!Array.isArray(data[k])) throw new Error("Missing pipeline history")
            result.set(k, data[k])
            for (const r of rows.get(k) || []) known.add(r.id)
          }
        }
        receive({ known, rows: result })
        if (watch) timer = window.setTimeout(read, refreshDelay)
      } catch {
        if (!signal.aborted) fail(true)
      }
    }
    const delay = previous?.[1] !== attempt ? 0 : watch && !before ? refreshDelay : 100
    timer = window.setTimeout(read, delay)
    return () => { clearTimeout(timer); controller.abort() }
  })
  return { page, selection, failed, retry: () => retry(n => n + 1) }
}

function Publish() {
  const command = `nebula publish --server ${location.origin}`
  return <div class="howto pc-howto" id="publish-help">
    <strong>From your project directory</strong>
    <p>Publish entries from <code>nebula.json</code> to this coordinator.</p>
    <div class="command"><code>{command}</code><CopyButton value={command} what="command" /></div>
    <p>Or start a local coordinator with <code>nebula serve --project .</code> to follow edits.</p>
  </div>
}

function Boundary(p: { project: string }) {
  return <a class="pc-boundary project-boundary" href={boundaryHref(p.project)} title="Project boundary"
    aria-label={`Project boundary for ${p.project}`}><SquareDashed /></a>
}

function Outcomes(p: { pipe: Pipeline; runs: RecentRun[]; now: number; loading: boolean }) {
  const tip = createUniqueId()
  const [focus, setFocus] = createSignal<string>()
  const [preview, inspect] = createSignal<string>()
  const tabStop = createMemo(() => focus() && p.runs.some(r => r.id === focus()) ? focus() : p.runs[0]?.id)
  const tooltip = createMemo(() => preview() ? p.runs.find(r => r.id === preview()) : undefined)
  function navigate(e: KeyboardEvent) {
    if (e.key === "Escape") return inspect()
    const bar = e.target as HTMLAnchorElement
    if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(e.key)) return
    e.preventDefault()
    const next = e.key === "ArrowLeft" ? bar.previousElementSibling : e.key === "ArrowRight" ? bar.nextElementSibling
      : e.key === "Home" ? bar.parentElement?.querySelector("a") : e.key === "End" ? bar.parentElement?.querySelector("a:last-of-type") : null
    if (next instanceof HTMLAnchorElement) next.focus()
  }
  // One tab stop, newest on the right. Key by run ID so a live launch
  // doesn't change which run Enter opens under keyboard focus.
  return <div class="pc-history">
    <div class="pc-strip" role="group" aria-label={`Recent runs for ${key(p.pipe)}`} aria-busy={p.loading ? "true" : undefined}
      aria-description="Oldest to newest. Use left and right arrows to move, Enter to inspect."
      onKeyDown={navigate} onMouseLeave={() => inspect(focus())}>
      <Repeat count={historySize - p.runs.length}>{() => <i />}</Repeat>
      <For each={p.runs.slice().reverse()} keyed={r => r.id}>{r =>
        <a href={runHref(r().id)} data-phase={runPhase(r())} tabindex={r().id === tabStop() ? 0 : -1}
          aria-label={`${r().id} · ${runLabel(r())}`} aria-describedby={preview() === r().id ? tip : undefined}
          onMouseEnter={() => inspect(r().id)}
          onFocus={() => { setFocus(r().id); inspect(r().id) }} onBlur={() => { setFocus(); inspect() }} />
      }</For>
      <Show when={tooltip()}>{r => <span id={tip} class="pc-tip" role="tooltip">
        <span>#{r().id}</span> · {runLabel(r())}
        <Show when={r().startedAt}>{at => ` · ${age(p.now - at())} ago · ${elapsed(r(), p.now)}`}</Show>
      </span>}</Show>
    </div>
    <a class="pc-history-link" href={href(p.pipe) + "/runs"} title="View run history"
      aria-label={`Run history for ${key(p.pipe)}`}><History /></a>
  </div>
}

type RowProps = {
  pipe: Pipeline; history: ReturnType<typeof createHistory>; now: number; admin: boolean; boundary: boolean; scoped: boolean
}

function PipelineRow(p: RowProps) {
  const path = () => href(p.pipe)
  const runs = createMemo(() => p.history.page().rows.get(key(p.pipe)) || [])
  const loading = () => p.history.page().missing.has(key(p.pipe))
  const latest = () => runs()[0]
  const detail = () => [...new Set([key(p.pipe), title(p.pipe), description(p.pipe)])].join(" · ")
  return <div class="pc-grid pc-row">
    <div class="pc-identity">
      <Show when={!p.scoped}>
        <div class="pc-project">
          <a href={projectHref("@pipelines", p.pipe.project)} title={`Show only ${p.pipe.project}`}>
            <span class="pc-mark" aria-hidden="true" style={{ "--mark": projectColor(p.pipe.project) }} />
            <span class="pc-clip">{p.pipe.project}</span>
          </a>
          <Show when={p.boundary}><Boundary project={p.pipe.project} /></Show>
        </div>
      </Show>
      <a class="pc-name" href={path()} title={detail()} aria-label={detail()}><strong class="pc-clip">{p.pipe.pipeline}</strong></a>
    </div>
    <Show when={latest()} fallback={
      <span class="pc-latest pc-muted">{loading() ? p.history.failed() ? "Unavailable" : "Loading…" : "No runs yet"}</span>
    }>{run =>
      <a class="pc-latest" href={runHref(run().id)} title={`${run().id} · ${runLabel(run())}`}
        aria-description={`Latest run for ${key(p.pipe)}: ${run().id} · ${runLabel(run())}`}>
        <Status value={runPhase(run())} badge />
        <RunStart at={run().startedAt} now={p.now} />
      </a>
    }</Show>
    <Outcomes pipe={p.pipe} runs={runs()} now={p.now} loading={loading() && !p.history.failed()} />
    <span class="pc-elapsed">{latest() ? elapsed(latest(), latest().endedAt || p.now) : "—"}</span>
    <a class="pc-revision" href={path() + "/revisions"} title={`Current revision · ${p.pipe.current}`}
      aria-label={`Revision history for ${key(p.pipe)}, current ${short(p.pipe.current)}`}>
      <GitCommitHorizontal /><code>{short(p.pipe.current)}</code>
    </a>
    <Show when={canRun(p.pipe, p.admin)} fallback={
      <span class="pc-action pc-muted">{p.pipe.state === "active" ? "Read only" : label(p.pipe.state)}</span>
    }>
      <a class="pc-action link" href={path() + "/run"} aria-label={`Run ${key(p.pipe)}`}
        title={`Run ${p.pipe.pipeline} at ${short(p.pipe.current)}`}><Play /><span>Run</span></a>
    </Show>
  </div>
}

export function PipelineCatalog(p: Props) {
  const [publishing, publish] = createSignal(() => !p.catalog.pipelines.length)
  const canPublish = createMemo(() => p.admin || Object.values(p.catalog.permissions || {}).some(actions => actions.includes("publish")))
  const project = createMemo(() => p.hash.split("?")[0].split("/")[1] || "")
  const boundary = () => !!(p.admin && p.managed)
  const [query, search] = createSignal("")
  const [state, filter] = createSignal("")
  const [phase, setPhase] = createSignal("")
  const [order, sort] = createSignal<keyof typeof orders>("activity")
  const second = createMemo(() => Math.floor(p.now / 1e6) * 1e6)
  let input!: HTMLInputElement
  const names = createMemo(() => p.catalog.pipelines.slice().sort((a, b) =>
    compare(a.pipeline, b.pipeline) || compare(a.project, b.project)))
  const searchable = createMemo(() => names().map(pipe =>
    `${key(pipe)} ${title(pipe)} ${pipe.metadata.description || ""} ${pipe.entry} ${pipe.current}`.toLowerCase()
  ), { lazy: true })
  const filters = createMemo(() => ({ project: project(), value: state(), q: query().trim().toLowerCase() }))
  const filtered = createMemo(() => {
    const { project, value, q } = filters()
    const index = q ? searchable() : undefined
    const rows = new Map<string, Pipeline>()
    const counts = { active: 0, disabled: 0, archived: 0 }
    names().forEach((pipe, i) => {
      if (project && pipe.project !== project) return
      if (index && !index[i].includes(q)) return
      counts[pipe.state]++
      if (value ? pipe.state === value : pipe.state !== "archived") rows.set(key(pipe), pipe)
    })
    return { rows, counts }
  })
  const matches = () => filtered().rows
  // Keep the current page on live transitions and publications.
  const [offset, move] = createSignal(() => { filters(); order(); phase(); return 0 })
  const history = createHistory(p, project, activity => catalogWindow(matches(), order(), phase(), offset(), activity))
  const ranked = createMemo(() => {
    const { keys, global, before } = history.selection()
    // Sample active durations when the data or sort changes, not on each clock tick.
    if (!before) return global ? rankPipelines(keys, history.page(), order(), phase(), untrack(() => p.now)) : keys
  })
  const total = () => phase() ? ranked()?.length ?? 0 : matches().size
  // A status filter needs history. Only fetch it for the selected state.
  function stateCount(value: typeof states[number]) {
    if (phase()) return value === state() ? ranked()?.length : undefined
    const { counts } = filtered()
    return value ? counts[value] : counts.active + counts.disabled
  }
  const start = () => pageStart(offset(), total())
  const visible = createMemo(() => {
    const rows = ranked()
    const keys = history.selection().global ? rows?.slice(start(), start() + pageSize) : rows
    return keys?.map(k => matches().get(k)!)
  })
  function clearSearch() {
    search("")
    input.focus()
  }
  function changePage(offset: number) {
    move(offset)
    input.focus()
  }
  return <>
    <ListHeading title="Pipelines" projects={p.projects} project={project()} onProject={name => location.hash = projectHref("@pipelines", name)}>
      <Show when={boundary() && project() && p.projects.includes(project())}><Boundary project={project()} /></Show>
      <Show when={canPublish()}>
        <button class="launch-link header-action" title="Publish project" aria-label="Publish project" aria-expanded={publishing() ? "true" : "false"}
          aria-controls={publishing() ? "publish-help" : undefined} onClick={() => publish(!publishing())}>
          <Upload /><span>Publish project</span>
        </button>
      </Show>
      <RunLauncher pipelines={p.catalog.pipelines} project={project()} admin={p.admin} />
    </ListHeading>
    <Show when={canPublish() && publishing()}><Publish /></Show>
    <Show when={p.catalog.pipelines.length} fallback={<p class="pc-empty">No pipelines published yet.</p>}>
      <div class="list-toolbar">
        <div class="list-tabs" role="group" aria-label="Pipeline state">
          <For each={states}>{value =>
            <button aria-pressed={state() === value ? "true" : "false"} onClick={() => filter(value)}>
              {value ? label(value) : "Non-archived"}<b>{stateCount(value)}</b>
            </button>
          }</For>
        </div>
        <span class="sr-only" role="status">{phase() && !ranked()
          ? history.failed() ? "Unavailable" : "Checking…"
          : `${total()} ${total() === 1 ? "pipeline" : "pipelines"}`}</span>
        <div class="list-tools">
          <div class="search"><Search />
            <input ref={input} type="search" aria-label="Search pipelines" aria-description="Press Enter to open the first result."
              placeholder="Search pipelines…" value={query()} onInput={e => search(e.currentTarget.value)}
              onKeyDown={e => {
                if (e.isComposing) return
                if (e.key === "Escape") clearSearch()
                const first = visible()?.[0]
                if (e.key === "Enter" && first) {
                  e.preventDefault()
                  location.hash = href(first)
                }
              }} />
            <Show when={query()}><button class="icon" aria-label="Clear search" onClick={clearSearch}><X /></button></Show>
          </div>
          <label class="filter list-status">{phase() === "none" ? "No runs yet" : phase() ? label(phase()) : "All statuses"}<ChevronDown />
            <select aria-label="Latest run status" value={phase()} onChange={e => setPhase(e.currentTarget.value)}>
              <option value="">All statuses</option>
              <For each={phases}>{value => <option value={value}>{label(value)}</option>}</For>
              <option value="none">No runs yet</option>
            </select>
          </label>
          <label class="filter pc-sort" title={`Sort by ${orders[order()]}`}><ArrowUpDown /><span>{orders[order()]}</span><ChevronDown />
            <select aria-label="Sort pipelines" value={order()} onChange={e => sort(e.currentTarget.value as keyof typeof orders)}>
              <option value="name">Name</option><option value="activity">Latest activity</option><option value="duration">Duration</option>
            </select>
          </label>
        </div>
      </div>
      <Show when={history.failed()}><div role="alert" class="error">
        Could not load recent runs. <button onClick={history.retry}>Retry</button>
      </div></Show>
      <Show when={visible()} fallback={
        <Show when={!history.failed()}><p class="pc-empty" role="status">Loading recent runs…</p></Show>
      }>{rows =>
        <Show when={rows().length} fallback={
          <div class="pc-empty">
            <p>No matching pipelines</p>
            <Show when={project() || query() || state() || phase()} fallback={
              <button class="link" onClick={() => filter("archived")}>Show archived pipelines</button>
            }>
              <button class="link" onClick={() => {
                clearSearch(); filter(""); setPhase(""); location.hash = projectHref("@pipelines")
              }}>Clear filters</button>
            </Show>
          </div>
        }>
          <div class="pc-list" data-project={project() ? undefined : ""}>
            <div class="pc-grid pc-head">
              <div class="pc-identity"><Show when={!project()}><span>Project</span></Show><span>Pipeline</span></div>
              <span class="pc-latest">Latest run<span>Started</span></span>
              <span class="pc-history">Last {historySize} runs</span>
              <span class="pc-elapsed">Duration</span><span class="pc-revision">Revision</span>
            </div>
            <For each={rows()} keyed={key}>{pipe =>
              <PipelineRow pipe={pipe()} history={history} admin={p.admin} boundary={boundary()} scoped={!!project()} now={second()} />
            }</For>
          </div>
          <Show when={total() > pageSize}>
            <div class="history-pager pc-pager">
              <button disabled={!start()} onClick={() => changePage(start() - pageSize)}><ChevronLeft /> Previous</button>
              <span>{start() + 1}–{Math.min(start() + pageSize, total())} of {total()}</span>
              <button disabled={start() + pageSize >= total()} onClick={() => changePage(start() + pageSize)}>Next <ChevronRight /></button>
            </div>
          </Show>
        </Show>
      }</Show>
    </Show>
  </>
}
