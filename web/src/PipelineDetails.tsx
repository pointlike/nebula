import { createEffect, createMemo, createSignal, createUniqueId, For, Match, onSettled, Show, Switch } from "solid-js"
import {
  ArrowRight, ChevronDown, ChevronLeft, ChevronRight, Ellipsis, Folder, GitCommitHorizontal, History,
  ListFilter, Play, Search, Settings, Shield, UserCheck,
} from "@lucide/solid"
import { boundaryHref, permissionsHref } from "./admin/routes"
import { api, canRun, description, href, key, short, title, type Catalog, type Pipeline } from "./catalog"
import { createPager, watchRuns, type Feed } from "./history"
import { dateTime, duration, elapsed, label, request, runHref, runPhase, RunSource, RunStart, Status, type Run } from "./model"
import { filterRuns, projectHref, runFilters } from "./navRoutes"
import { HeaderActions } from "./PageHeader"
import { durationPlot, runtime, timestamp, type DurationPoint } from "./pipelineDuration"
import { pipelineFilters, pipelineRunsHref } from "./pipelineFilters"
import { PipelineForecast } from "./PipelineForecast"
import { createQuery } from "./query"
import { runActivity } from "./runActivity"
import "./listPage.css"
import "./pipelineDetails.css"

export function PipelineHeader(p: {
  pipe: Pipeline; catalog: Catalog; admin: boolean; managed?: boolean; page: string; maintain?: boolean
}) {
  const menu = createUniqueId()
  let options!: HTMLElement
  const path = () => href(p.pipe)
  const permissions = () => p.catalog.permissions?.[key(p.pipe)]
  const unavailable = () => p.pipe.state === "active" ? "Run unavailable" : label(p.pipe.state)
  const tabs = createMemo(() => p.admin
    ? ["overview", "runs", "insights", "triggers", "revisions"]
    : ["overview", "runs", "revisions"])
  return <header class="pd-heading">
    <h1 class="sr-only" aria-describedby={`${menu}-description`}>{key(p.pipe)}</h1>
    <HeaderActions>
      <div class="pd-more" onFocusOut={e => {
        const next = e.relatedTarget
        if (next instanceof Node && !e.currentTarget.contains(next) && options.matches(":popover-open")) options.hidePopover()
      }}>
        <button class="icon" popovertarget={menu} aria-controls={menu} aria-label="More pipeline actions" title="More pipeline actions">
          <Ellipsis />
        </button>
        <nav class="pd-menu" ref={options} id={menu} popover="auto" aria-label="Pipeline actions"
          onClick={e => { if (e.target.closest("a")) options.hidePopover() }}>
          <Show when={p.maintain}>
            <a autofocus href={path() + "/settings"} aria-current={p.page === "settings" ? "page" : undefined}>
              <Settings /><span>Settings<Show when={p.admin && permissions()}><span>Effective configuration</span></Show></span>
            </a>
          </Show>
          <a autofocus={!p.maintain} href={projectHref("@pipelines", p.pipe.project)}><Folder />Project pipelines</a>
          <Show when={permissions() && p.admin && p.managed}>
            <a href={permissionsHref("explorer", "", key(p.pipe))}><UserCheck />Check access</a>
            <a href={boundaryHref(key(p.pipe))}><Shield />Execution boundary</a>
          </Show>
          <p id={`${menu}-description`}>{description(p.pipe)}</p>
          <Show when={permissions()}>{actions => <p><strong>Your access</strong>{actions().join(", ")}</p>}</Show>
          <Show when={!canRun(p.pipe, p.admin)}><p class="pd-state">{unavailable()}</p></Show>
        </nav>
      </div>
      <Show when={canRun(p.pipe, p.admin)} fallback={<span class="pd-unavailable">{unavailable()}</span>}>
        <a class="primary header-action" href={path() + "/run"} aria-label="Run pipeline" title={`Run ${title(p.pipe)} at ${short(p.pipe.current)}`}>
          <Play /><span>Run pipeline</span>
        </a>
      </Show>
    </HeaderActions>
    <nav class="pd-links" aria-label="Pipeline">
      <For each={tabs()}>{tab =>
        <a href={path() + (tab === "overview" ? "" : "/" + tab)} aria-current={p.page === tab ? "page" : undefined}>
          {label(tab)}
        </a>
      }</For>
    </nav>
  </header>
}

type Stats = { total: number; passed: number; decided: number; pending: number; medianUs?: number; recent?: DurationPoint[] }

function DurationChart(p: { recent: DurationPoint[] }) {
  let bars!: HTMLDivElement
  const [width, measure] = createSignal(880)
  const [focus, setFocus] = createSignal<string>()
  const [preview, inspect] = createSignal<string>()
  const plot = createMemo(() => durationPlot(p.recent, width()))
  const points = () => plot().points
  const tabStop = createMemo(() => (points().find(r => r.id === focus()) ?? points().at(-1))?.id)
  const tooltip = createMemo(() => points().find(r => r.id === preview()))
  const height = (r: DurationPoint) => `${25 * runtime(r) / plot().step}%`
  const center = (i: number) => `${100 * (i + .5) / points().length}%`
  onSettled(() => {
    const observer = new ResizeObserver(([entry]) => measure(entry.contentRect.width))
    observer.observe(bars)
    return () => observer.disconnect()
  })
  function navigate(e: KeyboardEvent) {
    const link = e.target as HTMLAnchorElement
    if (e.key === "Escape") return inspect()
    const next = e.key === "ArrowRight" ? link.nextElementSibling : e.key === "ArrowLeft" ? link.previousElementSibling
      : e.key === "Home" ? bars.firstElementChild : e.key === "End" ? bars.lastElementChild : null
    if (next instanceof HTMLAnchorElement) {
      e.preventDefault()
      next.focus()
    }
  }
  return <section class="pd-chart" aria-label="Run duration">
    <div class="pd-toolbar">
      <h2>Run duration</h2>
      <span>Last {points().length} completed {points().length === 1 ? "run" : "runs"}</span>
      <div class="pd-legend">
        <For each={plot().outcomes}>{status =>
          <span data-outcome={status}><i />{label(status)}</span>
        }</For>
      </div>
    </div>
    <div class="pd-graph">
      <div class="pd-scale" aria-hidden="true">
        <For each={[4, 3, 2, 1, 0]}>{i => <span>{duration(i * plot().step)}</span>}</For>
      </div>
      <div class="pd-plot">
        <div class="pd-lines" aria-hidden="true"><i /><i /><i /><i /><i /></div>
        <div class="pd-bars" ref={bars} role="group" aria-label="Run duration, oldest to newest"
          aria-description="Use the left and right arrow keys to explore runs. Press Enter to open a run."
          onKeyDown={navigate} onMouseLeave={() => inspect(focus())}>
          <For each={points()} keyed={r => r.id}>{r =>
            <a href={runHref(r().id)} data-outcome={r().status} tabindex={r().id === tabStop() ? 0 : -1}
              aria-label={`${r().id}, ${r().status}, ${duration(runtime(r()))}, ${dateTime(r().startedAt)}`}
              onMouseEnter={() => inspect(r().id)} onFocus={() => { setFocus(r().id); inspect(r().id) }}
              onBlur={() => { setFocus(); inspect() }}>
              <i style={{ height: height(r()) }} />
            </a>
          }</For>
        </div>
        <Show when={tooltip()}>{r =>
          <div class="pd-tooltip" aria-hidden="true" style={{ "--center": center(points().indexOf(r())), bottom: `calc(${height(r())} + 7px)` }}>
            <strong>{label(r().status)} · {duration(runtime(r()))}</strong>
            <code>{r().id}</code>
            <span>{dateTime(r().startedAt)}</span>
          </div>
        }</Show>
        <div class="pd-stamps" aria-hidden="true">
          <For each={plot().labels}>{tick => <span style={{ "--center": center(tick.at) }}>{tick.text}</span>}</For>
        </div>
      </div>
    </div>
  </section>
}

const pending = (r: Run) => r.status === "running" || r.status === "waiting" || r.status === "interrupted"

function Overview(p: { pipe: Pipeline; feed: Feed }) {
  // Logs, heartbeats and transitions between unfinished states don't change the aggregates.
  const changes = createMemo(() => JSON.stringify(p.feed.runs.map(r => [r.id, pending(r) ? "" : r.status])))
  const controller = new AbortController()
  onSettled(() => () => controller.abort())
  let loaded = ""
  const stats = createQuery(() => p.feed.ready && api(p.pipe) + "/stats", url => {
    loaded = changes()
    return request<Stats>(url, { signal: controller.signal })
  })
  // Coalesce bursts while a request is in flight. Off-page completions don't
  // change the SSE window, so poll only while there are pending runs outside it.
  createEffect(() => {
    if (!p.feed.connected || stats.loading) return
    if (changes() !== loaded) return 500
    if (p.feed.next && !stats.error && stats.data && stats.data.pending > p.feed.runs.filter(pending).length) return 15_000
  }, delay => {
    if (!delay) return
    const timer = setInterval(() => { if (!document.hidden) void stats.refetch() }, delay)
    return () => clearInterval(timer)
  })
  const recent = createMemo(() => stats.error ? [] : stats.data?.recent?.filter(r => r.endedAt >= r.startedAt) ?? [])
  return <Switch>
    <Match when={stats.error}>
      <div role="alert" class="error">Could not load pipeline statistics. <button onClick={stats.refetch}>Retry</button></div>
    </Match>
    <Match when={stats.data}>{s => <>
      <dl class="pd-metrics" aria-label="Pipeline statistics">
        <div><dt>Total runs</dt><dd>{s().total.toLocaleString()}</dd></div>
        <div title={`${s().passed} passed out of ${s().decided} passed or failed runs`}>
          <dt>Success rate</dt><dd>{s().decided ? `${Math.round(100 * s().passed / s().decided)}%` : "—"}</dd>
        </div>
        <div title="Median duration of passed and failed runs"><dt>Median duration</dt><dd>{duration(s().medianUs)}</dd></div>
        <div><dt>Current revision</dt><dd>
          <a title={p.pipe.current} href={href(p.pipe) + "/revisions"} aria-label={`Revision history, current ${short(p.pipe.current)}`}>
            <GitCommitHorizontal /><code>{short(p.pipe.current)}</code>
          </a>
        </dd></div>
      </dl>
      <Show when={recent().length} fallback={
        <Show when={s().total}><p>Run durations will appear when completed runs have timing data.</p></Show>
      }><DurationChart recent={recent()} /></Show>
      <PipelineForecast pipe={p.pipe} revision={p.pipe.current} passed={s().passed} />
    </>}</Match>
    <Match when={p.feed.ready}><p role="status">Loading pipeline statistics…</p></Match>
  </Switch>
}

function RunRow(p: { pipe: Pipeline; run: Run; recent: boolean; now: number }) {
  const activity = createMemo(() => runActivity(p.run))
  const started = createMemo(() => p.run.startedAt && dateTime(p.run.startedAt))
  const detail = () => [p.run.id, label(runPhase(p.run)), activity(), started()].filter(Boolean).join(" · ")
  return <tr data-phase={runPhase(p.run)}>
    <td>
      <a class="runs-row pd-run" href={runHref(p.run.id)} aria-label={`Open run ${p.run.id}`} title={detail()}>
        <code>{p.run.id}</code>
      </a>
    </td>
    <td class="pd-status"><Status value={runPhase(p.run)} badge /></td>
    <td class="pd-activity">{activity()}</td>
    <td class="pd-trigger"><span class="runs-source"><RunSource source={p.run.source} /></span></td>
    <td class="pd-revision">
      <Show when={p.run.revision} fallback="—">{revision =>
        <a class="hash" href={pipelineRunsHref(href(p.pipe), revision())} title={`Filter runs by revision ${revision()}`}
          aria-label={`Filter runs by revision ${short(revision())}`}>
          <code>{short(revision())}</code>
        </a>
      }</Show>
    </td>
    <td class="pd-start">
      <Show when={p.recent} fallback={
        <Show when={p.run.startedAt} fallback="—">{at =>
          <time datetime={new Date(at() / 1000).toISOString()} title={started() || undefined}>{timestamp.format(at() / 1000)}</time>
        }</Show>
      }><RunStart at={p.run.startedAt} now={p.now} /></Show>
    </td>
    <td class="pd-duration">{elapsed(p.run, p.run.endedAt ?? p.now)}</td>
  </tr>
}

export function PipelineHistory(p: { pipe: Pipeline; overview: boolean; now: number; hash?: string }) {
  let heading!: HTMLHeadingElement
  let input!: HTMLInputElement
  const filters = createMemo(() => pipelineFilters(p.hash ?? ""))
  const [query, search] = createSignal(() => filters().q)
  const pending = () => query().trim() !== filters().q.trim()
  const path = () => href(p.pipe)
  const pager = createPager(filters, () => {
    const saved = window.history.state?.pipelineRuns
    if (p.hash && saved?.hash === p.hash) return saved.stack
  })
  // Keep the search in the URL for revision links and Back from a run.
  // Never apply a draft after navigation, or open a stream per keystroke.
  createEffect(() => pending() && pipelineRunsHref(path(), query(), filters().phase), target => {
    if (!target) return
    const timer = setTimeout(() => {
      if (location.hash.slice(1) === p.hash) location.replace(target)
    }, 200)
    return () => clearTimeout(timer)
  })
  const params = createMemo(() => {
    const q = pager.params()
    filterRuns(q, p.pipe.project, filters().phase)
    q.set("pipeline", p.pipe.pipeline)
    q.set("limit", p.overview ? "6" : "20")
    if (filters().q.trim()) q.set("q", filters().q.trim())
    return q.toString()
  })
  const [received, setReceived] = createSignal<string>()
  const [slow, setSlow] = createSignal(false)
  const feed = watchRuns(() => new URLSearchParams(params()))
  // watchRuns retains the previous snapshot until the new first event arrives.
  // EventSource retries network failures itself, but a failed handshake can close it.
  createEffect(() => [params(), feed.connected, feed.failed] as const, ([url, connected]) => {
    if (connected) { setReceived(url); return }
    const timer = setTimeout(() => setSlow(true), 5000)
    return () => { clearTimeout(timer); setSlow(false) }
  })
  const ready = () => !pending() && feed.connected
  function page(older: boolean) {
    if (older && feed.next) pager.more(feed.next)
    if (!older) pager.previous()
    onSettled(() => {
      if (location.hash.slice(1) !== p.hash) return
      const pipelineRuns = { hash: p.hash, stack: pager.stack() }
      window.history.replaceState({ ...window.history.state, pipelineRuns }, "")
    })
    heading.focus({ preventScroll: true })
    heading.scrollIntoView({ block: "start" })
  }
  return <div class={p.overview ? "pd-overview" : undefined}>
    <Show when={p.overview}><Overview pipe={p.pipe} feed={feed} /></Show>
    <section class="pd-history list-page">
      <div class="pd-toolbar list-tools">
        <h2 ref={heading} tabindex="-1">{p.overview ? "Recent runs" : "Run history"}
          <Show when={!p.overview && ready() && pager.atStart()}><small aria-live="polite">
            {feed.runs.length}{feed.next && "+"}
          </small></Show>
        </h2>
        <Show when={!p.overview} fallback={
          <Show when={ready() && feed.runs.length}><a class="link" href={pipelineRunsHref(path())}>View all runs <ArrowRight /></a></Show>
        }>
          <label class="search"><Search />
            <input ref={input} type="search" aria-label="Search by run ID, revision or trigger" placeholder="Run ID, revision or trigger…"
              autocomplete="off" spellcheck={false} value={query()} onInput={e => search(e.currentTarget.value)} />
          </label>
          <label class="filter"><ListFilter />{filters().phase ? label(filters().phase) : "All statuses"}<ChevronDown />
            <select aria-label="Filter by status" value={filters().phase} onChange={e => location.hash = pipelineRunsHref(path(), query(), e.currentTarget.value)}>
              <option value="">All statuses</option>
              <For each={runFilters}>{v => <option value={v}>{label(v)}</option>}</For>
            </select>
          </label>
        </Show>
      </div>
      <Switch>
        <Match when={feed.failed || slow() && !feed.connected}>
          <div class="pd-empty" role="alert">Could not connect to run history.
            <button class="link" onClick={feed.retry}>Retry</button>
          </div>
        </Match>
        <Match when={!ready()}>
          <div class="pd-empty" role="status">{!feed.connected && received() === params() ? "Reconnecting…" : "Loading runs…"}</div>
        </Match>
        <Match when={!feed.runs.length}>
          <div class="pd-empty" role="status">
            <Show when={filters().q || filters().phase || !pager.atStart()} fallback={<><History />No runs yet.</>}>
              No matching runs.
              <Show when={filters().q || filters().phase}>
                <button class="link" onClick={() => { search(""); location.hash = pipelineRunsHref(path()); input.focus() }}>Clear filters</button>
              </Show>
            </Show>
          </div>
        </Match>
        <Match when={feed.runs.length}>
          <table class="run-table pd-table" aria-label={p.overview ? "Recent runs" : "Run history"}>
            <thead><tr>
              <th>Run ID</th><th class="pd-status">Status</th><th>Activity</th><th class="pd-trigger">Trigger</th>
              <th class="pd-revision">Revision</th><th class="pd-start">Started</th><th class="pd-duration">Duration</th>
            </tr></thead>
            <tbody>
              <For each={feed.runs} keyed={run => run.id}>{run =>
                <RunRow pipe={p.pipe} run={run()} recent={p.overview} now={p.now} />
              }</For>
            </tbody>
          </table>
        </Match>
      </Switch>
      <Show when={!p.overview}>
        <footer class="history-pager">
          <a class="link" href={path()}>Recent runs</a>
          <Show when={ready() && feed.next || !pager.atStart()}>
            <button disabled={pager.atStart()} onClick={() => page(false)}><ChevronLeft />Previous</button>
            <button disabled={!ready() || !feed.next} onClick={() => page(true)}>Next<ChevronRight /></button>
          </Show>
        </footer>
      </Show>
    </section>
  </div>
}
