import { createMemo, createSignal, Errored, For, Match, onSettled, Show, Switch } from "solid-js"
import { Activity, ArrowRight, ChartSpline, CircleAlert, History, Layers3 } from "@lucide/solid"
import { href, short, type Identity } from "./catalog"
import { dateTime, duration, label, recoveryCount, request, runPhase, size, Status, type Run } from "./model"
import { analysisHref } from "./insightRoutes"
import { DataTable, HistoryFilters, Measures, number, periods, Report, runHref, type SignalStats, SignalSummary, TimingBar, Trend, type Work } from "./InsightUI"
import { Comparison, RunAnalysis } from "./RunAnalysis"
import "./insights.css"

type Stats = Work & {
  count: number; passed: number; failed: number; canceled: number; blocked?: number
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
  onSettled(() => {
    const controller = new AbortController()
    const to = Date.now() * 1000
    request<System>(`/api/insights/system?from=${to - 60e6}&to=${to}`, {signal: controller.signal})
      .then(data => setAlerts(data.alerts))
      .catch(() => { if (!controller.signal.aborted) fail(true) })
    return () => controller.abort()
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
    : p.data.pipelines || [])
  const peak = createMemo(() => rows().reduce((max,s) => Math.max(max, s.p95Us), 0))
  const columns = () => [
    steps() ? "Step" : "Pipeline", steps() ? "Calls" : "Runs", "Success",
    ...detail() === "Timing" ? ["P50", "P95", "P99", "Total queue", "Total execution"] :
      detail() === "Resources" ? ["CPU time", "Peak memory"] :
      ["Passed", "Failed", "Canceled", ...steps() ? ["Blocked"] : [], "Retries", "Recoveries", "Preemptions"],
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
    <p class="hint table-note">{steps()
      ? "Up to 20 steps with the most total execution time, ordered by P95 execution per call."
      : "Up to 20 busiest pipelines, ordered by run count. Select a pipeline to narrow the report."}</p>
    <DataTable<Stats & (Identity | {name: string})> columns={columns()} rows={rows()} label={steps() ? "Step performance" : "Pipeline performance"}
      empty={steps() ? "No worker steps recorded for these runs." : "No pipelines recorded for these runs."}>{s => <>
      <th scope="row">{"name" in s ? s.name : <a class="link" href={p.link(s)}>{scope(s)}</a>}</th>
      <td>{number(s.count)}</td><td>{rate(s)}</td>
      <Switch>
        <Match when={detail() === "Timing"}>
          <td>{duration(s.p50Us)}</td><td>{duration(s.p95Us)}<TimingBar us={s.p95Us} max={peak()} /></td><td>{duration(s.p99Us)}</td>
          <td>{duration(s.queueUs)}</td><td>{duration(s.executionUs)}</td>
        </Match>
        <Match when={detail() === "Resources"}>
          <td>{duration(s.cpuUs)}</td><td>{size(s.peakMemoryBytes)}</td>
        </Match>
        <Match when={detail() === "Reliability"}>
          <td>{number(s.passed)}</td><td class={s.failed ? "failure-count" : ""}>{number(s.failed)}</td><td>{number(s.canceled)}</td>
          <Show when={steps()}><td>{number(s.blocked ?? 0)}</td></Show>
          <td>{number(s.retries)}</td><td>{number(s.recoveries ?? 0)}</td><td>{number(s.preemptions)}</td>
        </Match>
      </Switch>
    </>}</DataTable>
  </>
}

function RecentRuns(p: { data: Overview; pipe?: Identity }) {
  const recent = p.data.recent || []
  const longest = recent.reduce((max,r) => Math.max(max,r.durationUs), 0)
  const [failed, setFailed] = createSignal(false)
  const [order, setOrder] = createSignal("newest")
  const rows = createMemo(() => {
    const runs = failed() ? recent.filter(r => runPhase(r) === "failed") : recent
    return order() === "duration" ? [...runs].sort((a,b) => b.durationUs - a.durationUs) : runs
  })
  return <>
    <div class="section-tools">
      <h2><History />Recent runs <small>{failed() ? `${rows().length} failed in latest ${recent.length}` : `Latest ${recent.length} of ${number(p.data.totals.count)}`}</small></h2>
      <label><input type="checkbox" checked={failed()} onChange={e => setFailed(e.currentTarget.checked)} />Failed only</label>
      <select aria-label="Order recent runs" onChange={e => setOrder(e.currentTarget.value)}>
        <option value="newest">Newest first</option><option value="duration">Longest first</option>
      </select>
      <a class="link" href="#@insights/compare">Compare runs <ArrowRight /></a>
    </div>
    <DataTable label="Recent runs" rows={rows()} limit={10} columns={["Run", "Analysis", "Duration", "Queue", "Execution", "Started", "Revision"]}
      empty={failed() ? "No failures among the most recent runs." : "No recent runs available."}>{r => <>
      <th scope="row"><a href={runHref(r.id)} class="report-run"><Status value={runPhase(r)} /><code>{r.id}</code></a>
        <p class="hint">{label(runPhase(r))}<Show when={!p.pipe}> · {scope(r)}</Show></p>
        <Show when={r.recoveries}>{n => <p class="hint">{recoveryCount(n())} scheduled</p>}</Show></th>
      <td><a class="link analyze" aria-label={`Analyze ${r.id}`} href={analysisHref(r.id)}><ChartSpline />Analyze</a></td>
      <td>{duration(r.durationUs)}<TimingBar us={r.durationUs} max={longest} /></td>
      <td>{duration(r.queueUs)}</td><td>{duration(r.executionUs)}</td><td>{dateTime(r.startedAt)}</td>
      <td><code title={r.revision}>{r.revision ? short(r.revision) : "—"}</code></td>
    </>}</DataTable>
  </>
}

function OverviewView(p: { data: Overview; pipe?: Identity; coordinator?: boolean; link: (pipe: Identity) => string }) {
  const { totals: t, series, from, to } = p.data
  return <>
    <p class="hint report-window">Completed runs started between {dateTime(from)} and {dateTime(to)}</p>
    <Alerts alerts={p.data.alerts} />
    <Show when={p.coordinator}><SystemAlerts /></Show>
    <Show when={t.count} fallback={<div class="sheet empty-report">
      <History /><strong>No completed runs in this period</strong>
      <p>Try a wider range or check <a class="link" href="#@runs">run history</a>. Newly completed runs can take a moment to appear.</p>
    </div>}>
      <Measures items={[
        ["Total runs", number(t.count), <span><span class={t.failed ? "failure-count" : ""}>{number(t.failed)} failed</span> · {number(t.canceled)} canceled</span>],
        ["Success rate", rate(t), t.passed + t.failed ? `${number(t.passed)} of ${number(t.passed + t.failed)} non-canceled runs passed` : "All runs canceled"],
        ["Median duration", duration(t.p50Us), `P95 ${duration(t.p95Us)} · P99 ${duration(t.p99Us)}`],
        ["Total execution", duration(t.executionUs), `${duration(t.queueUs)} total queue time`],
      ]} />
      <SignalSummary stats={t} />
      <div class="trend-pair">
        <Trend title="Run outcomes" rows={series || []} bucketEnd={to} stacked lines={[
          ["Passed", "green", s => s.passed], ["Failed", "red", s => s.failed], ["Canceled", "mute", s => s.canceled],
        ]} />
        <Trend title="Run duration" rows={series || []} bucketEnd={to} format={duration} defined={s => s.count > 0} lines={[
          ["P99", "mute", s => s.p99Us], ["P95", "blue", s => s.p95Us], ["P50", "accent", s => s.p50Us],
        ]} />
      </div>
      <RecentRuns data={p.data} pipe={p.pipe} />
      <h2><Activity />Work across all runs</h2>
      <p>Execution and queue times add up across attempts. Parallel steps can exceed the run duration.</p>
      <Measures items={[
        ["CPU time", duration(t.cpuUs)], ["Peak memory", size(t.peakMemoryBytes), "Largest attempt peak"],
        ["Retries", number(t.retries)], ["Recoveries", number(t.recoveries ?? 0), "Scheduled repeats"], ["Preemptions", number(t.preemptions)],
      ]} />
      <Breakdown {...p} />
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
      <p class="report-window"><strong>{live ? "Live snapshot" : "Last recorded sample"}</strong> · {dateTime(row().at)}{p.coordinator && " · Refreshes every 15 seconds"}</p>
      <Measures items={[
        ["Running", row().running, `${row().ready} ready`], ["Agents", row().agents],
        ["Coordinator heap", size(row().heapBytes), `${row().goroutines} goroutines`],
        ["Pending events", row().pendingEvents, size(row().pendingBytes)],
      ]} />
      <Show when={p.data.recovery}>{counts => <>
        <h2>Recovery since coordinator startup</h2>
        <Measures items={[
          ["Scheduled retries", counts().retries], ["Scheduled recoveries", counts().recoveries],
          ["Indeterminate attempts", counts().indeterminate], ["Recovery refusals", counts().refusals],
        ]} />
      </>}</Show>
      <h2><Activity />Reservations <Show when={p.coordinator}><a href="#@cluster">Agents <ArrowRight /></a></Show></h2>
      <p class="hint table-note">Reserved / scheduling capacity. Reservations show allocated CPU and memory.</p>
      <div class="sheet reservations">
        <For each={[
          { label: "CPU cores", reserved: row().reservedCpuMilli, total: row().cpuMilli, fmt: cores },
          { label: "Memory", reserved: row().reservedMemoryBytes, total: row().memoryBytes, fmt: size },
        ]}>{r => <div>
          <strong>{r.label}</strong><span>{r.fmt(r.reserved)} / {r.total ? r.fmt(r.total) : "—"}</span>
          <Show when={r.total}><progress aria-label={`Reserved ${r.label}`} value={r.reserved} max={r.total}
            aria-valuetext={`${r.fmt(r.reserved)} of ${r.fmt(r.total)}`} /></Show>
        </div>}</For>
      </div>
      <h2><ChartSpline />System history</h2>
      <Show when={series?.length} fallback={<p>No historical samples in this period.</p>}>
        <div class="trend-pair">
          <Trend title="Workload" rows={series} lines={[["Running","accent",s => s.running], ["Ready","blue",s => s.ready]]} />
          <Trend title="Event backlog" rows={series} lines={[["Pending","accent",s => s.pendingEvents]]} />
          <Trend title="CPU cores" rows={series} format={cores} lines={[
            ["Capacity","mute",s => s.cpuMilli], ["Reserved","accent",s => s.reservedCpuMilli],
          ]} />
          <Trend title="Memory" rows={series} format={size} lines={[
            ["Capacity","mute",s => s.memoryBytes], ["Reserved","blue",s => s.reservedMemoryBytes],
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
    <HistoryFilters range={period[0]} project={project} pipeline={pipeline} link={link}
      runs={!p.system && !p.pipe ? p.runs : undefined} />
    <Show when={!p.pipe && !p.system && (project || pipeline)}><a class="link" href={link(period[0], "", "")}>Clear filters</a></Show>
    <Show when={p.pipe}><a class="link" href={`#@insights?range=${period[0]}`}>All insights <ArrowRight /></a></Show>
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
  if (p.pipe) return <div class="insights insight-page"><Dashboard {...p} system={false} query={query} /></div>
  return <div class="catalog scroll"><div class="catalog-body insights insight-page">
    <Show when={path === "@insights/run"} fallback={<>
      <h1>Insights</h1>
      <div class="subnav" role="navigation" aria-label="Insights">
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
    <Errored fallback={err => <div class="error" role="alert">{String(err())} <a href="#@insights">Back to Insights</a></div>}>
      <Page {...p} hash={hash} />
    </Errored>
  }</Show>
}
