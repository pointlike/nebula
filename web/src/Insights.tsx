import { createMemo, createSignal, ErrorBoundary, For, Match, onCleanup, onMount, Show, Switch } from "solid-js"
import { Activity, ArrowRight, ChartSpline, CircleAlert, History, Layers3 } from "lucide-solid"
import { href, short, type Identity } from "./catalog"
import { dateTime, duration, recoveryCount, request, size, Status, type Run } from "./model"
import { analysisHref } from "./insightRoutes"
import { DataTable, Measures, number, Report, runHref, type SignalStats, SignalSummary, Trend, type Work } from "./InsightUI"
import { Comparison, RunAnalysis } from "./RunAnalysis"
import "./insights.css"

type Stats = Work & {
  count: number; passed: number; failed: number; canceled: number
  p50Us: number; p95Us: number; p99Us: number; cpuUs?: number; peakMemoryBytes?: number
}
type Alert = { kind: string; message: string }
type Overview = {
  from: number; to: number; totals: Stats & SignalStats; series: (Stats & { at: number })[]
  alerts?: Alert[]
  pipelines: (Stats & Identity)[]; steps: (Stats & { name: string })[]
  recent: (Identity & Work & { id: string; revision: string; status: string; startedAt: number; durationUs: number })[]
}
type Sample = {
  at: number; ready: number; running: number; agents: number; heapBytes: number; goroutines: number
  pendingEvents: number; pendingBytes: number; cpuMilli: number; reservedCpuMilli: number
  memoryBytes: number; reservedMemoryBytes: number
}
type System = {
  live?: Sample; series: Sample[]; alerts: Alert[]
  recovery?: { retries: number; recoveries: number; indeterminate: number; refusals: number }
}
type Props = { hash: string; runs: Run[]; pipe?: Identity; coordinator?: boolean }

const periods = [
  ["1h", "Last hour", 1], ["24h", "Last 24 hours", 24], ["7d", "Last 7 days", 168],
  ["30d", "Last 30 days", 720], ["90d", "Last 90 days", 2160], ["1y", "Last year", 8760],
] as const
const scope = (p: Identity) => [p.project,p.pipeline].filter(Boolean).join("/") || "Local runs"
const rate = (s: Stats) => s.passed + s.failed ? `${+(100 * s.passed / (s.passed + s.failed)).toFixed(1)}%` : "—"
const cores = (milli: number) => number(milli / 1000)

function Alerts(p: { alerts?: Alert[]; system?: boolean }) {
  return <For each={p.alerts}>{a => <div role="alert" class="error">
    <CircleAlert /> <strong>{a.kind}</strong> · {a.message}
    <Show when={p.system}> <a href="#@insights/system">System metrics</a></Show>
  </div>}</For>
}

// Coordinator alerts are live. Request only a minute of samples when showing
// them alongside pipeline alerts, independently of the selected history range.
function SystemAlerts() {
  const [alerts, setAlerts] = createSignal<Alert[]>()
  const [failed, fail] = createSignal(false)
  onMount(() => {
    const controller = new AbortController()
    const to = Date.now() * 1000
    request<System>(`/api/insights/system?from=${to - 60e6}&to=${to}`, {signal: controller.signal})
      .then(data => setAlerts(data.alerts))
      .catch(() => { if (!controller.signal.aborted) fail(true) })
    onCleanup(() => controller.abort())
  })
  return <Show when={!failed()} fallback={<p class="hint"><a class="link" href="#@insights/system">System alerts unavailable</a></p>}>
    <Alerts alerts={alerts()} system />
  </Show>
}

function Breakdown(p: { data: Overview; pipe?: Identity; link: (pipe: Identity) => string }) {
  const [detail, setDetail] = createSignal("Timing")
  const [steps, setSteps] = createSignal(!!p.pipe)
  const rows = createMemo(() => steps()
    ? [...p.data.steps || []].sort((a,b) => b.p95Us - a.p95Us)
    : [...p.data.pipelines || []].sort((a,b) => b.count - a.count))
  const columns = () => [
    steps() ? "Step" : "Pipeline", "Count", "Success",
    ...detail() === "Timing" ? ["P50", "P95", "P99", "Total queue", "Total execution"] :
      detail() === "Resources" ? ["CPU time", "Peak memory"] : ["Passed", "Failed", "Canceled", "Retries", "Recoveries", "Preemptions"],
  ]
  return <>
    <div class="section-tools">
      <h2><Layers3 />{p.pipe ? "Step performance" : "Breakdown"}</h2>
      <Show when={!p.pipe}>
        <select aria-label="Group by" onChange={e => setSteps(e.currentTarget.value === "Steps")}>
          <option>Pipelines</option><option>Steps</option>
        </select>
      </Show>
      <select aria-label="Show statistics" onChange={e => setDetail(e.currentTarget.value)}>
        <option>Timing</option><option>Reliability</option><option>Resources</option>
      </select>
    </div>
    <DataTable<Stats & (Identity | {name: string})> columns={columns()} rows={rows()}>{s => <>
      <td>{"name" in s ? s.name : <a class="link" href={p.link(s)}>{scope(s)}</a>}</td>
      <td>{number(s.count)}</td><td>{rate(s)}</td>
      <Switch>
        <Match when={detail() === "Timing"}>
          <td>{duration(s.p50Us)}</td><td>{duration(s.p95Us)}</td><td>{duration(s.p99Us)}</td>
          <td>{duration(s.queueUs)}</td><td>{duration(s.executionUs)}</td>
        </Match>
        <Match when={detail() === "Resources"}>
          <td>{duration(s.cpuUs)}</td><td>{size(s.peakMemoryBytes)}</td>
        </Match>
        <Match when={detail() === "Reliability"}>
          <td>{s.passed}</td><td>{s.failed}</td><td>{s.canceled}</td>
          <td>{s.retries}</td><td>{s.recoveries ?? 0}</td><td>{s.preemptions}</td>
        </Match>
      </Switch>
    </>}</DataTable>
  </>
}

function OverviewView(p: { data: Overview; pipe?: Identity; coordinator?: boolean; link: (pipe: Identity) => string }) {
  const { totals: t, series, recent, from, to } = p.data
  return <>
    <Alerts alerts={p.data.alerts} />
    <Show when={p.coordinator}><SystemAlerts /></Show>
    <p class="hint">Completed runs started between {dateTime(from)} and {dateTime(to)}</p>
    <Show when={t.count} fallback={<div class="sheet empty-report">
      <History /><strong>No completed runs in this period</strong><p>Choose a wider time range or check <a class="link" href="#@runs">run history</a>.</p>
    </div>}>
      <Measures items={[
        ["Total runs", number(t.count), `${t.failed} failed · ${t.canceled} canceled`],
        ["Success rate", rate(t), `${t.passed} of ${t.passed + t.failed} passed`],
        ["Median duration", duration(t.p50Us), `P95 ${duration(t.p95Us)} · P99 ${duration(t.p99Us)}`],
        ["Total execution", duration(t.executionUs), `${duration(t.queueUs)} queued`],
      ]} />
      <SignalSummary stats={t} />
      <div class="trend-pair">
        <Trend title="Run outcomes" rows={series || []} stacked lines={[
          ["Passed", "green", s => s.passed], ["Failed", "red", s => s.failed], ["Canceled", "line", s => s.canceled],
        ]} />
        <Trend title="Run duration" rows={series || []} format={duration} defined={s => s.count > 0} lines={[
          ["P99", "line", s => s.p99Us], ["P95", "blue", s => s.p95Us], ["P50", "accent", s => s.p50Us],
        ]} />
      </div>
      <Measures items={[
        ["CPU time", duration(t.cpuUs)], ["Peak memory", size(t.peakMemoryBytes)],
        ["Retries", t.retries], ["Recoveries", t.recoveries ?? 0, "Scheduled repeats"], ["Preemptions", t.preemptions],
      ]} />
      <Breakdown {...p} />
      <h2><History />Recent runs <a href="#@insights/compare">Compare runs <ArrowRight /></a></h2>
      <DataTable rows={recent || []} limit={10} columns={["Run", "Analysis", "Duration", "Started", "Revision"]}>{r => <>
        <td><a href={runHref(r.id)} class="report-run"><Status value={r.status} /><code>{r.id}</code></a>
          <Show when={!p.pipe}><p class="hint">{scope(r)}</p></Show>
          <Show when={r.recoveries}>{n => <p class="hint">{recoveryCount(n())} scheduled</p>}</Show></td>
        <td><a class="link analyze" href={analysisHref(r.id)}><ChartSpline />Analyze</a></td>
        <td>{duration(r.durationUs)}</td><td>{dateTime(r.startedAt)}</td>
        <td><code title={r.revision}>{r.revision ? short(r.revision) : "—"}</code></td>
      </>}</DataTable>
    </Show>
  </>
}

function SystemView(p: { data: System; coordinator?: boolean }) {
  const { live, series, alerts } = p.data
  const latest = live || series?.at(-1)
  return <>
    <Alerts alerts={alerts} />
    <Show when={latest} fallback={<div class="sheet empty-report">
      <Activity /><strong>No system samples in this period</strong>
      <p>{p.coordinator ? "Try a longer time range." : "Live system metrics are available on the coordinator."}</p>
    </div>}>{row => <>
      <p>{live ? "Live snapshot" : "Last recorded sample"} · {dateTime(row().at)}{live && " · Refreshes every 15 seconds"}</p>
      <Measures items={[
        ["Running", row().running, `${row().ready} ready`], ["Agents", row().agents],
        ["Coordinator heap", size(row().heapBytes), `${row().goroutines} goroutines`],
        ["Pending events", row().pendingEvents, size(row().pendingBytes)],
      ]} />
      <Show when={p.data.recovery}>{counts => <>
        <p>Since coordinator startup</p>
        <Measures items={[
          ["Scheduled retries", counts().retries], ["Scheduled recoveries", counts().recoveries],
          ["Indeterminate attempts", counts().indeterminate], ["Recovery refusals", counts().refusals],
        ]} />
      </>}</Show>
      <h2><Activity />Reservations <Show when={p.coordinator}><a href="#@cluster">Cluster <ArrowRight /></a></Show></h2>
      <div class="sheet reservations">
        <For each={[
          { label: "CPU cores", reserved: row().reservedCpuMilli, total: row().cpuMilli, fmt: cores },
          { label: "Memory", reserved: row().reservedMemoryBytes, total: row().memoryBytes, fmt: size },
        ]}>{r => <div>
          <strong>{r.label}</strong><span>{r.fmt(r.reserved)} / {r.total ? r.fmt(r.total) : "—"}</span>
          <progress aria-label={`Reserved ${r.label}`} value={r.reserved} max={r.total || r.reserved || 1} />
        </div>}</For>
      </div>
      <h2><ChartSpline />System history</h2>
      <Show when={series?.length} fallback={<p>No historical samples in this period.</p>}>
        <div class="trend-pair">
          <Trend title="Workload" rows={series} lines={[["Running","accent",s => s.running], ["Ready","blue",s => s.ready]]} />
          <Trend title="Event backlog" rows={series} lines={[["Pending","accent",s => s.pendingEvents]]} />
          <Trend title="CPU cores" rows={series} format={cores} lines={[
            ["Capacity","line",s => s.cpuMilli], ["Reserved","accent",s => s.reservedCpuMilli],
          ]} />
          <Trend title="Memory" rows={series} format={size} lines={[
            ["Capacity","line",s => s.memoryBytes], ["Reserved","blue",s => s.reservedMemoryBytes],
          ]} />
          <Trend title="Coordinator heap" rows={series} format={size} lines={[["Heap","accent",s => s.heapBytes]]} />
          <Trend title="Goroutines" rows={series} lines={[["Active","blue",s => s.goroutines]]} />
        </div>
      </Show>
    </>}</Show>
  </>
}

function Dashboard(p: Props & { system: boolean; query: URLSearchParams }) {
  const period = periods.find(([key]) => key === p.query.get("range")) || periods[2]
  const project = p.pipe?.project || p.query.get("project") || ""
  const pipeline = p.pipe?.pipeline || p.query.get("pipeline") || ""
  const base = p.pipe ? `${href(p.pipe)}/insights` : p.system ? "#@insights/system" : "#@insights"
  function link(range: string, proj: string, pipe: string) {
    const q = new URLSearchParams({ range })
    if (!p.pipe && !p.system) {
      if (proj) q.set("project", proj)
      if (pipe) q.set("pipeline", pipe)
    }
    return `${base}?${q}`
  }
  function url() {
    const to = Date.now() * 1000
    const q = new URLSearchParams({ from: String(to - period[2] * 3600e6), to: String(to) })
    if (!p.system) {
      if (project) q.set("project", project)
      if (pipeline) q.set("pipeline", pipeline)
    }
    return `/api/insights${p.system ? "/system" : ""}?${q}`
  }
  const tools = <>
    <select aria-label="Time range" onChange={e => location.hash = link(e.currentTarget.value, project, pipeline)}>
      <For each={periods}>{([key, name]) => <option value={key} selected={key === period[0]}>{name}</option>}</For>
    </select>
    <Show when={!p.system && !p.pipe}>{_visible => {
      const filters = createMemo(() => {
        const projects = new Set([project]), pipelines = new Set([pipeline])
        for (const r of p.runs) {
          if (r.project) projects.add(r.project)
          if (!project || r.project === project) pipelines.add(r.pipeline || r.name)
        }
        return { projects: [...projects].filter(Boolean).sort(), pipelines: [...pipelines].filter(Boolean).sort() }
      })
      return <>
        <label class="search"><input type="search" aria-label="Project" placeholder="All projects" value={project}
          list="insight-projects" title="Choose a recent project or enter a project name"
          onChange={e => location.hash = link(period[0], e.currentTarget.value, "")} /></label>
        <datalist id="insight-projects"><For each={filters().projects}>{name => <option value={name} />}</For></datalist>
        <label class="search"><input type="search" aria-label="Pipeline" placeholder="All pipelines" value={pipeline}
          list="insight-pipelines" title="Choose a recent pipeline or enter a pipeline name"
          onChange={e => location.hash = link(period[0], project, e.currentTarget.value)} /></label>
        <datalist id="insight-pipelines"><For each={filters().pipelines}>{name => <option value={name} />}</For></datalist>
      </>
    }}</Show>
    <Show when={p.pipe}><a class="link" href="#@insights">All insights <ArrowRight /></a></Show>
  </>
  return <Show when={p.system} fallback={
    <Report<Overview> url={url} tools={tools}>{data =>
      <OverviewView data={data} pipe={p.pipe} coordinator={p.coordinator} link={s => link(period[0], s.project, s.pipeline)} />
    }</Report>
  }>
    <Report<System> url={url} tools={tools} live={p.coordinator}>{data => <SystemView data={data} coordinator={p.coordinator} />}</Report>
  </Show>
}

function Page(p: Props) {
  const [path, search] = p.hash.split("?")
  const query = new URLSearchParams(search)
  const system = path === "@insights/system", compare = path === "@insights/compare"
  if (p.pipe) return <div class="insights"><Dashboard {...p} system={false} query={query} /></div>
  return <div class="catalog scroll"><div class="catalog-body insights">
    <Show when={path === "@insights/run"} fallback={<>
      <h1>Insights</h1>
      <div class="subnav">
        <a href="#@insights" aria-current={!system && !compare ? "page" : undefined}>Overview</a>
        <a href="#@insights/system" aria-current={system ? "page" : undefined}>System</a>
        <a href="#@insights/compare" aria-current={compare ? "page" : undefined}>Compare runs</a>
      </div>
      <Show when={compare} fallback={<Dashboard {...p} system={system} query={query} />}>
        <Comparison runs={p.runs} first={query.get("first") || ""} second={query.get("second") || ""} />
      </Show>
    </>}>
      <RunAnalysis runs={p.runs} id={query.get("id") || ""} coordinator={p.coordinator} />
    </Show>
  </div></div>
}

export default function Insights(p: Props) {
  return <Show when={p.hash} keyed>{hash =>
    <ErrorBoundary fallback={err => <div class="error">{err.message} <a href="#@insights">Back to Insights</a></div>}>
      <Page {...p} hash={hash} />
    </ErrorBoundary>
  }</Show>
}
