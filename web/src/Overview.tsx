import { createMemo, createSignal, For, Show } from "solid-js"
import { ArrowRight, ChevronDown, ChevronRight, ListFilter, Server, ShieldCheck, Workflow } from "@lucide/solid"
import type { Catalog } from "./catalog"
import { filterRuns, projectHref, runFilters, runsHref } from "./navRoutes"
import { age, dateTime, deadline, duration, label, type Run, runHref, runPhase, Status, time } from "./model"
import { RunLauncher } from "./RunLauncher"
import { runNote } from "./RunPhase"
import { ProjectFilter } from "./ListPage"
import { PipelineName, RunTable, runTitle } from "./RunTable"
import { HeaderActions, HeaderProject } from "./PageHeader"
import { liveQuery } from "./liveQuery"
import { failureNote, type RunLabel } from "./runActivity"
import { activitySummary, type Activity } from "./overviewActivity"
import "./overview.css"

type Props = { catalog: Catalog; projects: string[]; project: string; runs: Run[]; admin: boolean; local: boolean; now: number }
type Snapshot = {
  at: number; runs: Run[]; labels?: Record<string, RunLabel>
  running: number; queued: number; waiting: number; executing: number; oldest?: number
  signals: number; blocked: number; interrupted: number
  signal?: Run; blocker?: Run; interruption?: Run; failures?: Run[]
  fleet?: { agents: number; slots: number; used: number }
}
const phases = ["running", "queued", "waiting"] as const
const periods = [[6, "Last 6 hours"], [24, "Last 24 hours"], [168, "Last 7 days"]] as const
const count = (n: number, noun: string) => `${n} ${noun}${n === 1 ? "" : "s"}`

function Counts(p: { data: Snapshot; phase: string; filter: (v: string) => void; now: number }) {
  function description(phase: typeof phases[number]) {
    const d = p.data
    if (phase === "running") return d.executing ? `${count(d.executing, "step")} executing` : "No active steps"
    if (phase === "queued") return d.oldest ? `Oldest ${duration(p.now - d.oldest, true)}` : "Queue clear"
    return d.signals ? `${d.signals} awaiting signal` : d.waiting ? "Suspended runs" : "No pending waits"
  }
  return <For each={phases}>{phase => {
    const detail = createMemo(() => description(phase))
    return <button aria-pressed={p.phase === phase ? "true" : "false"} onClick={() => p.filter(p.phase === phase ? "" : phase)}
      aria-label={`${p.data[phase]} ${label(phase)}`} aria-description={detail()} title={`Filter recent runs by ${phase} status · ${detail()}`}>
      <Status value={phase} /><b>{p.data[phase]}</b><span>{label(phase)}</span>
    </button>
  }}</For>
}

function Fleet(p: { fleet: NonNullable<Snapshot["fleet"]>; scoped: boolean; at: number }) {
  const segments = createMemo(() => Math.min(p.fleet.slots, 36))
  const used = createMemo(() => Math.round(segments() * p.fleet.used / (p.fleet.slots || 1)))
  return <a class="home-fleet" href="#@cluster" title={`All projects · Slots include reserved offers · ${dateTime(p.at)}`}>
    <strong>Infrastructure <Show when={p.scoped}><span>All projects</span></Show><ArrowRight /></strong>
    <span class="home-capacity">
      <Server />{count(p.fleet.agents, "agent")} online
      <span>{p.fleet.slots ? `${p.fleet.used}/${p.fleet.slots} slots in use` : count(p.fleet.used, "active lease")}</span>
    </span>
    <Show when={segments()}>
      <span class="home-segments" aria-hidden="true">
        <For each={Array.from({ length: segments() }, (_, i) => i)}>{i => <i class={i < used() ? "used" : ""} />}</For>
      </span>
    </Show>
  </a>
}

function Attention(p: { data: Snapshot; admin: boolean; scoped: boolean; now: number }) {
  const [expanded, expand] = createSignal(false)
  const items = createMemo(() => {
    const d = p.data
    const entries: { run: Run; action: string; note: string; queues?: boolean }[] = []
    const [failure, ...older] = d.failures || []
    const failed = (run: Run) => ({ run, action: "Investigate", note: failureNote(d.labels?.[run.id]) })
    if (failure) entries.push(failed(failure))
    if (d.interruption) entries.push({ run: d.interruption, action: "Investigate",
      note: d.interrupted > 1 ? `${d.interrupted} interrupted runs` : "Run interrupted" })
    if (d.signal) {
      const name = d.labels?.[d.signal.id]?.signal
      entries.push({ run: d.signal, action: "Review", note: name ? `Waiting for “${name}”` : "Waiting for a signal" })
    }
    if (d.blocker) entries.push({ run: d.blocker, action: p.admin ? "View queues" : "Inspect",
      note: (runNote(d.blocker) || "Waiting for capacity") + (d.blocked > 1 ? ` · ${d.blocked} blocked runs` : ""), queues: p.admin })
    return entries.concat(older.map(failed))
  })
  return <Show when={items().length}>
    <section class="home-attention">
      <h2 title="Latest three pipeline failures in 24 hours, latest interruption, next signal deadline and oldest blocked run">
        Needs attention <span>{items().length}</span>
        <Show when={items().length > 3}><button class="link" aria-expanded={expanded() ? "true" : "false"} onClick={() => expand(!expanded())}>
          {expanded() ? "Show fewer" : "Show all"}
        </button></Show>
      </h2>
      <For each={items().slice(0, expanded() ? undefined : 3)} keyed={entry => entry.run.id}>{item => {
        const run = () => item().run
        const detail = createMemo(() => {
          const r = run()
          if (r.endedAt) return `${age(p.now - r.endedAt)} ago`
          if (r.reason === "signal") {
            const at = deadline(r.wakeAt)
            if (at) return `Due ${at > p.data.at + 86400e6 ? dateTime(at) : time(at)}`
          }
          if (r.phaseSince) return `${age(p.now - r.phaseSince)} waiting`
        })
        return <a class="home-alert" href={item().queues ? "#@cluster/queues" : runHref(run().id)}
          aria-description={item().action} title={`${item().action} · ${runTitle(run())} · ${item().note}`}>
          <Status value={runPhase(run())} />
          <PipelineName run={run()} scoped={p.scoped} />
          <span class="home-issue">{item().note}</span>
          <span class="home-age">{detail()}</span>
          <ChevronRight />
        </a>
      }}</For>
    </section>
  </Show>
}

const clock = new Intl.DateTimeFormat("en-GB", { hour: "2-digit", minute: "2-digit" })
const day = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" })
const weekday = new Intl.DateTimeFormat(undefined, { weekday: "short" })

function ActivityPlot(p: { data: ReturnType<typeof activitySummary>; hours: number }) {
  const [cursor, inspect] = createSignal<number>()
  const size = () => p.data.series.length
  const index = createMemo(() => Math.min(cursor() ?? size() - 1, size() - 1))
  const at = (fraction: number) => (p.data.from + (p.data.to - p.data.from) * fraction) / 1000
  const ticks = createMemo(() => {
    const steps = p.hours === 168 ? 7 : 6
    const format = p.hours === 168 ? weekday : clock
    return Array.from({ length: steps + 1 }, (_, i) => ({
      left: `${100 * i / steps}%`, label: i === steps ? "Now" : format.format(at(i / steps)),
    }))
  })
  // Only the inspected bucket needs a full local date range, including midnight crossings.
  const reading = createMemo(() => {
    const i = index(), b = p.data.series[i]
    const from = at(i / size()), to = at((i + 1) / size())
    const start = day.format(from), end = day.format(to)
    return {
      interval: `${start}, ${clock.format(from)}–${start === end ? "" : end + ", "}${clock.format(to)}`,
      outcomes: `${b.passed} passed · ${b.failed} failed · ${b.canceled} canceled`,
    }
  })
  function point(e: PointerEvent & { currentTarget: HTMLDivElement }) {
    const box = e.currentTarget.getBoundingClientRect()
    const i = Math.floor(size() * (e.clientX - box.left) / box.width)
    inspect(Math.max(0, Math.min(size() - 1, i)))
  }
  function navigate(e: KeyboardEvent) {
    switch (e.key) {
      case "ArrowLeft": case "ArrowDown": inspect(Math.max(0, index() - 1)); break
      case "ArrowRight": case "ArrowUp": inspect(Math.min(size() - 1, index() + 1)); break
      case "Home": inspect(0); break
      case "End": inspect(size() - 1); break
      case "Escape": inspect(); break
      default: return
    }
    e.preventDefault()
  }
  return <div class="home-graph" style={{ "--axis": `${String(p.data.scale).length}ch` }}>
    <div class="home-plot" role="slider" tabindex={0} aria-label="Run activity by completion time"
      aria-description="Use the arrow keys to inspect intervals. Home and End go to the first and last intervals."
      aria-valuemin={0} aria-valuemax={size() - 1} aria-valuenow={index()} aria-valuetext={`${reading().interval} · ${reading().outcomes}`}
      onKeyDown={navigate} onFocus={() => inspect(index())} onBlur={() => inspect()}
      onPointerMove={point} onPointerDown={point} onPointerCancel={() => inspect()}
      onPointerLeave={e => { if (e.pointerType === "mouse") inspect() }}>
      <div class="home-scale" aria-hidden="true"><span>{p.data.scale}</span><span>{p.data.scale / 2}</span><span>0</span></div>
      <For each={p.data.bars} keyed={false}>{(style, i) =>
        <div class="home-bar" aria-hidden="true" data-active={cursor() === i ? "" : undefined} style={style()} />
      }</For>
      <Show when={cursor() != null}>
        <div class="home-tip" aria-hidden="true" style={{ "--x": `${100 * (index() + .5) / size()}%` }}>
          <strong>{reading().interval}</strong>{reading().outcomes}
        </div>
      </Show>
    </div>
    <div class="home-axis" aria-hidden="true">
      <For each={ticks()} keyed={false}>{tick => <span style={{ left: tick().left }}>{tick().label}</span>}</For>
    </div>
  </div>
}

function Chart(p: { project: string; runs: Run[] }) {
  const [hours, setHours] = createSignal(24)
  const query = liveQuery<Activity>(
    () => `/api/overview/activity?${new URLSearchParams({ hours: String(hours()), project: p.project })}`,
    () => p.runs.filter(r => r.endedAt).map(r => r.id).join("\n"), 60_000, 3000)
  const stats = createMemo(() => {
    const data = query.result()
    return data && activitySummary(data)
  })
  return <section class="home-chart">
    <div class="home-row">
      <h2 title="Top-level catalog runs by completion time">Run activity</h2>
      <Show when={stats()}>{s =>
        <div class="home-totals">
          <span><b>{s().completed.toLocaleString()}</b> completed</span>
          <Show when={s().passRate != null}>
            <span title="Passed out of passed and failed pipeline runs"><b>{s().passRate}%</b> pass rate</span>
          </Show>
        </div>
      }</Show>
      <div class="home-period" role="group" aria-label="Activity time range">
        <For each={periods}>{([h, name]) =>
          <button title={name} aria-label={name} aria-pressed={hours() === h ? "true" : "false"}
            onClick={() => setHours(h)}>{h === 168 ? "7d" : `${h}h`}</button>
        }</For>
      </div>
    </div>
    <Show when={!query.failed()} fallback={<div class="home-empty" role="alert">
      Activity unavailable. <button class="link" onClick={query.retry}>Retry</button>
    </div>}>
      <Show when={stats()} fallback={<div class="home-empty" role="status">Loading activity…</div>}>{s =>
        <Show when={s().completed} fallback={<div class="home-empty">No pipeline runs completed in this period.</div>}>
          <ActivityPlot data={s()} hours={hours()} />
        </Show>
      }</Show>
    </Show>
  </section>
}

function LocalAccess() {
  const key = "nebula.keepLocal"
  const [hidden, hide] = createSignal(() => {
    try { return localStorage.getItem(key) === "yes" } catch { return false }
  })
  function dismiss() {
    hide(true)
    try { localStorage.setItem(key, "yes") } catch { /* Optional preference. */ }
  }
  return <Show when={!hidden()}>
    <section class="local-access">
      <span class="glyph"><ShieldCheck /></span>
      <div>
        <h2>Trusted local mode</h2>
        <p>Anyone who can reach this coordinator has administrator access. Set up sign-in to manage users and teams.</p>
      </div>
      <button onClick={dismiss}>Keep local</button>
      <a class="launch-link" href="#@access/setup">Enable sign-in <ArrowRight /></a>
    </section>
  </Show>
}

function Recent(p: {
  data?: Snapshot; summary?: Snapshot; failed: boolean; project: string; phase: string; filter: (v: string) => void; now: number
}) {
  return <section class="home-recent" aria-busy={!p.data && !p.failed ? "true" : "false"}>
    <div class="home-row">
      <h2>Recent runs</h2>
      <div class="home-counts" role="group" aria-label="Current activity">
        <Show when={p.summary}>{data =>
          <Counts data={data()} phase={p.phase} filter={p.filter} now={p.now} />
        }</Show>
      </div>
      <div class="home-filters">
        <label class="home-picker" data-filtered={p.phase || undefined}><ListFilter />{p.phase ? label(p.phase) : "All statuses"}<ChevronDown />
          <select aria-label="Filter by status" value={p.phase} onChange={e => p.filter(e.currentTarget.value)}>
            <option value="">All statuses</option>
            <For each={runFilters}>{v => <option value={v}>{label(v)}</option>}</For>
          </select>
        </label>
        <a class="link" href={runsHref(p.project, p.phase)}>View all<ArrowRight /></a>
      </div>
    </div>
    <Show when={p.data} fallback={!p.failed && <div role="status" class="home-empty">Loading runs…</div>}>{data =>
      <Show when={data().runs.length} fallback={<div class="home-empty" role="status">
        <Show when={p.phase} fallback={<>No runs yet. <a class="link" href={projectHref("@pipelines", p.project)}>Browse pipelines</a> to get started.</>}>
          No matching runs. <button class="link" onClick={() => p.filter("")}>Clear filter</button>
        </Show>
      </div>}>
        <RunTable recent runs={data().runs} labels={data().labels} scoped={!!p.project} now={p.now} />
      </Show>
    }</Show>
  </section>
}

export default function Overview(p: Props) {
  const project = () => p.project
  const [phase, filter] = createSignal(() => { project(); return "" })
  const url = createMemo(() => {
    const params = new URLSearchParams({ limit: "12" })
    filterRuns(params, project(), phase())
    return `/api/overview?${params}`
  })
  const live = liveQuery<Snapshot>(url, () => JSON.stringify(p.runs.map(r =>
    [r.id, runPhase(r), r.reason, r.executing, r.queued, r.canceling, r.wakeAt])), 10_000)
  // Filtering the table does not invalidate the project totals.
  const summary = createMemo(() => {
    const latest = live.latest()
    if (latest && (new URL(latest.path, location.href).searchParams.get("project") || "") === project()) return latest.data
  })
  const now = createMemo(() => Math.max(p.now, summary()?.at || 0))
  return <div class="catalog scroll home">
    <div class="catalog-body">
      <h1 class="sr-only">Overview</h1>
      <HeaderProject>
        <ProjectFilter project={project()} projects={p.projects}
          onProject={name => location.hash = projectHref("@overview", name)} />
      </HeaderProject>
      <HeaderActions>
        <RunLauncher pipelines={p.catalog.pipelines} project={project()} admin={p.admin} fallback={
          <a class="primary header-action" href={projectHref("@pipelines", project())} aria-label="Browse pipelines" title="Browse pipelines">
            <Workflow /><span>Browse pipelines</span>
          </a>
        } />
      </HeaderActions>
      <Show when={p.local}><LocalAccess /></Show>
      <For each={p.catalog.diagnostics}>{message => <div role="alert" class="error">{message}</div>}</For>
      <Show when={live.failed()}><div role="alert" class="error">Overview unavailable. <button onClick={live.retry}>Retry</button></div></Show>
      <div class="home-grid">
        <Recent data={live.result()} summary={summary()} failed={live.failed()} project={project()}
          phase={phase()} filter={filter} now={now()} />
        <aside class="home-side" aria-label="Workspace health">
          <Show when={summary()}>{data =>
            <Attention data={data()} admin={p.admin} scoped={!!project()} now={now()} />
          }</Show>
          <Chart project={project()} runs={p.runs} />
          <Show when={p.admin && summary()}>{data =>
            <Show when={data().fleet}>{fleet => <Fleet fleet={fleet()} scoped={!!project()} at={data().at} />}</Show>
          }</Show>
        </aside>
      </div>
    </div>
  </div>
}
