import { createEffect, createMemo, createSignal, For, Match, onSettled, Show, Switch } from "solid-js"
import {
  ArrowRight, ChartSpline, ChevronDown, ChevronLeft, ChevronRight, CircleCheck, GitCommitHorizontal,
  History, LayoutDashboard, ListFilter, Play, Search, Settings, Timer, Zap, type LucideIcon,
} from "@lucide/solid"
import { boundaryHref, permissionsHref } from "./admin/routes"
import { api, canRun, description, href, key, short, title, type Catalog, type Pipeline } from "./catalog"
import { createPager, watchRuns, type Feed } from "./history"
import { dateTime, duration, elapsed, label, request, runHref, RunSource, RunStart, type Run } from "./model"
import { ProjectIcon } from "./ProjectIcon"
import { PipelineForecast } from "./PipelineForecast"
import { createQuery } from "./query"
import { RunBadge } from "./RunPhase"
import "./pipelineDetails.css"

const tabIcons: Record<string, LucideIcon> = {
  overview: LayoutDashboard, runs: History, insights: ChartSpline, revisions: GitCommitHorizontal, triggers: Zap, settings: Settings,
}
const phases = ["running", "queued", "waiting", "passed", "failed", "canceled", "interrupted"]
const timestamp = new Intl.DateTimeFormat("en-US", {
  month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23",
})
const clock = new Intl.DateTimeFormat("en-GB", { timeStyle: "medium" })
const precise = new Intl.DateTimeFormat("en-GB", {
  hour: "2-digit", minute: "2-digit", second: "2-digit", fractionalSecondDigits: 3,
})

export function PipelineHeader(p: { pipe: Pipeline; catalog: Catalog; admin: boolean; managed?: boolean; page: string; tabs: string[] }) {
  return <>
    <div class="pd-heading">
      <ProjectIcon project={p.pipe.project} />
      <div>
        <h1>{p.pipe.pipeline}</h1>
        <p><a href={"#@pipelines/" + p.pipe.project}>{p.pipe.project}</a> · {description(p.pipe)}</p>
      </div>
      <Show when={canRun(p.pipe, p.admin)} fallback={
        <small>{p.pipe.state === "active" ? "Unavailable" : label(p.pipe.state)}</small>
      }>
        <a class="primary" href={href(p.pipe) + "/run"} title={`Run ${title(p.pipe)} at ${short(p.pipe.current)}`}>
          <Play />Run pipeline
        </a>
      </Show>
    </div>
    <Show when={p.catalog.permissions?.[key(p.pipe)]}>{actions =>
      <div class="pd-access">
        <details><summary>Your access</summary><p>{actions().join(", ")}</p></details>
        <Show when={p.admin && p.page !== "settings"}>
          <a class="link" href={href(p.pipe) + "/settings"}>Effective configuration</a>
        </Show>
        <Show when={p.admin && p.managed}>
          <a class="link" href={permissionsHref("explorer", "", key(p.pipe))}>Check access</a>
          <a class="link" href={boundaryHref(key(p.pipe))}>Execution boundary</a>
        </Show>
      </div>
    }</Show>
    <nav class="subnav pd-tabs" aria-label="Pipeline">
      <For each={p.tabs}>{tab => {
        const Icon = tabIcons[tab]
        return <a href={href(p.pipe) + (tab === "overview" ? "" : "/" + tab)} aria-current={p.page === tab ? "page" : undefined}>
          <Icon />{label(tab)}
        </a>
      }}</For>
    </nav>
  </>
}

type Point = { id: string; startedAt: number; endedAt: number; status: string }
type Stats = { total: number; passed: number; decided: number; pending: number; medianUs?: number; recent?: Point[] }
const chartLimit = 32
const runtime = (r: Point) => r.endedAt - r.startedAt

function chartRuns(recent?: Point[]) {
  const runs = recent?.filter(r => r.endedAt >= r.startedAt)
  return runs?.length ? runs : undefined
}

function tickSize(peak: number) {
  const step = peak / 4
  const unit = [3600e6, 900e6, 300e6, 60e6, 30e6, 15e6, 5e6, 1e6, 100e3, 10e3, 1e3, 100, 10]
    .find(u => u * 3 <= step) || 1
  return Math.max(1, Math.ceil(step / unit)) * unit
}

function DurationChart(p: { recent: Point[] }) {
  let bars!: HTMLDivElement
  const [limit, setLimit] = createSignal(chartLimit)
  const [focus, setFocus] = createSignal<string>()
  const [preview, inspect] = createSignal<string>()
  // Keep the newest results and a full-height, at least 24px wide link per bar.
  onSettled(() => {
    const observer = new ResizeObserver(([entry]) => {
      setLimit(Math.max(1, Math.min(chartLimit, Math.floor(entry.contentRect.width / 24))))
    })
    observer.observe(bars)
    return () => observer.disconnect()
  })
  const points = createMemo(() => p.recent.slice(0, limit()).reverse())
  const tabStop = createMemo(() => (points().find(r => r.id === focus()) || points()[0])?.id)
  const tooltip = createMemo(() => points().find(r => r.id === preview()))
  const step = createMemo(() => tickSize(Math.max(...points().map(runtime))))
  const height = (r: Point) => `${25 * runtime(r) / step()}%`
  const center = (i: number) => `${100 * (i + .5) / points().length}%`
  const ticks = createMemo(() => {
    const n = points().length, count = Math.min(n, Math.max(2, Math.floor(limit() / 5)))
    const indices = Array.from({ length: count }, (_, i) => Math.round(i * (n - 1) / Math.max(1, count - 1)))
    // A burst can start many runs within the same minute. Use the same
    // precision across the axis and omit duplicate timestamps.
    const times = indices.map(at => points()[at].startedAt / 1000)
    const gap = Math.min(...times.slice(1).map((t, i) => t - times[i]))
    const format = gap >= 60_000 || times.at(-1)! - times[0] >= 86_400_000 ? timestamp : gap >= 1000 ? clock : precise
    const labels = indices.map((at, i) => ({ at, text: format.format(times[i]) }))
    return labels.filter((tick, i) => tick.text !== labels[i - 1]?.text)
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
  return <section class="sheet pd-chart">
    <div class="pd-toolbar">
      <h2>Run duration</h2>
      <span>Last {points().length} completed {points().length === 1 ? "run" : "runs"}</span>
      <div class="pd-legend">
        <For each={["passed", "failed", "canceled"]}>{status =>
          <span data-outcome={status}><i />{label(status)}</span>
        }</For>
      </div>
    </div>
    <div class="pd-graph">
      <div class="pd-scale" aria-hidden="true">
        <For each={[4, 3, 2, 1, 0]}>{i => <span>{duration(i * step())}</span>}</For>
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
          <For each={ticks()}>{tick => <span style={{ "--center": center(tick.at) }}>{tick.text}</span>}</For>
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
  return <Switch>
    <Match when={stats.error}>
      <div role="alert" class="error">Could not load pipeline statistics. <button onClick={stats.refetch}>Retry</button></div>
    </Match>
    <Match when={stats.data}>{s => <>
      <dl class="sheet pd-metrics">
        <div><dt><span><History /></span>Total runs</dt><dd>{s().total.toLocaleString()}</dd></div>
        <div title="Passed runs out of all passed and failed runs"><dt><span><CircleCheck /></span>Success rate</dt>
          <dd>{s().decided ? `${Math.round(100 * s().passed / s().decided)}%` : "—"}</dd></div>
        <div title="Median duration of passed and failed runs"><dt><span><Timer /></span>Median duration</dt><dd>{duration(s().medianUs)}</dd></div>
        <div><dt><span><GitCommitHorizontal /></span>Current revision</dt><dd>
          <a title={p.pipe.current} href={href(p.pipe) + "/revisions"} aria-label={`Revision history, current ${short(p.pipe.current)}`}>
            {short(p.pipe.current)}<ChevronRight />
          </a>
        </dd></div>
      </dl>
      <PipelineForecast pipe={p.pipe} revision={p.pipe.current} passed={s().passed} />
      <Show when={chartRuns(s().recent)}>{runs => <DurationChart recent={runs()} />}</Show>
    </>}</Match>
    <Match when={p.feed.ready}><p role="status">Loading pipeline statistics…</p></Match>
  </Switch>
}

function RunRow(p: { run: Run; recent: boolean; now: number }) {
  return <a class="pd-row" href={runHref(p.run.id)}>
    <code title={p.run.id}>{p.run.id}</code>
    <RunBadge run={p.run} />
    <span class="hash" title={p.run.revision}><GitCommitHorizontal />{p.run.revision ? short(p.run.revision) : "—"}</span>
    <span class="pd-trigger"><RunSource source={p.run.source} /></span>
    <Show when={p.recent} fallback={
      <Show when={p.run.startedAt} fallback={<time>—</time>}>{at =>
        <time datetime={new Date(at() / 1000).toISOString()} title={dateTime(at())}>{timestamp.format(at() / 1000)}</time>
      }</Show>
    }><RunStart at={p.run.startedAt} now={p.now} /></Show>
    <span class="pd-duration">{elapsed(p.run, p.run.endedAt ?? p.now)}</span>
    <ChevronRight />
  </a>
}

export function PipelineHistory(p: { pipe: Pipeline; overview: boolean; now: number }) {
  let heading!: HTMLHeadingElement
  let input!: HTMLInputElement
  const pager = createPager()
  const [query, search] = createSignal("")
  const [term, setTerm] = createSignal("")
  const [phase, setPhase] = createSignal("")
  function filter(value: string, q = query().trim()) {
    pager.reset()
    setTerm(q)
    setPhase(value)
  }
  createEffect(() => [query().trim(), term()] as const, ([q, active]) => {
    if (q === active) return
    const timer = setTimeout(() => { pager.reset(); setTerm(q) }, 200)
    return () => clearTimeout(timer)
  })
  // Compare the actual URL so catalog refreshes don't reopen the stream.
  const params = createMemo(() => {
    const q = pager.params()
    q.set("project", p.pipe.project)
    q.set("pipeline", p.pipe.pipeline)
    q.set("limit", p.overview ? "6" : "20")
    if (term()) q.set("q", term())
    if (phase()) q.set("phase", phase())
    return q.toString()
  })
  const [attempt, retry] = createSignal(0)
  const [received, setReceived] = createSignal<string>()
  const [slow, setSlow] = createSignal(false)
  const feed = watchRuns(() => { attempt(); return new URLSearchParams(params()) })
  // watchRuns retains the previous snapshot until the new first event arrives.
  // EventSource retries network failures itself, but a failed handshake can close it.
  createEffect(() => [params(), feed.connected, attempt()] as const, ([url, connected]) => {
    if (connected) { setReceived(url); return }
    const timer = setTimeout(() => setSlow(true), 5000)
    return () => { clearTimeout(timer); setSlow(false) }
  })
  const ready = () => query().trim() === term() && feed.connected
  function page(older: boolean) {
    if (older && feed.next) pager.more(feed.next)
    if (!older) pager.previous()
    heading.focus({ preventScroll: true })
    heading.scrollIntoView({ block: "start" })
  }
  return <div class={p.overview ? "pd-overview" : undefined}>
    <Show when={p.overview}><Overview pipe={p.pipe} feed={feed} /></Show>
    <section class="sheet pd-history">
      <div class="pd-toolbar">
        <h2 ref={heading} tabindex="-1">{p.overview ? "Recent runs" : "Run history"}
          <Show when={!p.overview && ready() && pager.atStart()}><small aria-live="polite">
            {feed.runs.length}{feed.next && "+"}
          </small></Show>
        </h2>
        <Show when={!p.overview} fallback={
          <Show when={ready() && feed.runs.length}><a class="link" href={href(p.pipe) + "/runs"}>View all <ArrowRight /></a></Show>
        }>
          <label class="search"><Search />
            <input ref={input} type="search" aria-label="Search by run ID, revision or trigger" placeholder="Run ID, revision or trigger…"
              value={query()} onInput={e => search(e.currentTarget.value)} />
          </label>
          <label class="pd-filter"><ListFilter />{phase() ? label(phase()) : "All statuses"}<ChevronDown />
            <select aria-label="Filter by status" value={phase()} onChange={e => filter(e.currentTarget.value)}>
              <option value="">All statuses</option>
              <For each={phases}>{v => <option value={v}>{label(v)}</option>}</For>
            </select>
          </label>
        </Show>
      </div>
      <Switch>
        <Match when={slow() && !feed.connected}>
          <div class="pd-empty" role="alert">Could not connect to run history.
            <button class="link" onClick={() => retry(n => n + 1)}>Retry</button>
          </div>
        </Match>
        <Match when={!ready()}>
          <div class="pd-empty" role="status">{!feed.connected && received() === params() ? "Reconnecting…" : "Loading runs…"}</div>
        </Match>
        <Match when={!feed.runs.length}>
          <div class="pd-empty" role="status">
            <Show when={term() || phase() || !pager.atStart()} fallback={<><History />No runs yet.</>}>
              No matching runs.
              <Show when={term() || phase()}>
                <button class="link" onClick={() => { search(""); filter("", ""); input.focus() }}>Clear filters</button>
              </Show>
            </Show>
          </div>
        </Match>
        <Match when={feed.runs.length}>
          <div class="pd-row pd-columns">
            <span>Run ID</span><span>Status</span><span>Revision</span><span>Trigger</span><span>Started</span><span>Duration</span>
          </div>
          <For each={feed.runs}>{run => <RunRow run={run} recent={p.overview} now={p.now} />}</For>
        </Match>
      </Switch>
      <Show when={!p.overview && (ready() && feed.next || !pager.atStart())}>
        <div class="history-pager">
          <button disabled={pager.atStart()} onClick={() => page(false)}><ChevronLeft />Previous</button>
          <button disabled={!ready() || !feed.next} onClick={() => page(true)}>Next<ChevronRight /></button>
        </div>
      </Show>
    </section>
  </div>
}
