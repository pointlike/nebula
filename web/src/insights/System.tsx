import { createEffect, createMemo, createSignal, For, Show } from "solid-js"
import { Portal } from "@solidjs/web"
import { Activity, ChevronRight, CircleAlert, Database, ListOrdered, MemoryStick, Server } from "@lucide/solid"
import { Inspector } from "../cluster/Inspector"
import { Meter, Metric } from "../cluster/ui"
import { dateTime, request, size } from "../model"
import { ChartPair } from "./Charts"
import { sampleAxis, type Plot } from "./chartData"
import type { View, Window } from "./types"
import "./system.css"

type Sample = {
  at: number; ready: number; running: number; agents: number; heapBytes: number; goroutines: number
  pendingEvents: number; pendingBytes: number; cpuMilli: number; reservedCpuMilli: number
  memoryBytes: number; reservedMemoryBytes: number
}
type Alert = { kind: string; message: string }
type Report = {
  live?: Sample; series: Sample[]; intervalUs: number; alerts: Alert[]
  recovery?: { retries: number; recoveries: number; indeterminate: number; refusals: number }
}
type Props = View & {
  window: Window; live: boolean; zoom: (range: Window) => void
  refresh: () => void; refreshKey?: number; panel: HTMLElement
}

const number = new Intl.NumberFormat().format
const cores = (milli: number) => number(milli / 1000)
const load = ({ from, to }: Window, signal: AbortSignal) =>
  request<Report>(`/api/insights/system?from=${from}&to=${to}`, {
    signal: AbortSignal.any([signal, AbortSignal.timeout(30000)]),
  })

function Alerts(p: { alerts?: Alert[]; link?: string }) {
  return <For each={p.alerts} keyed={a => a.kind}>{a => <div role="alert" class="error ix-system-alert">
    <CircleAlert aria-hidden="true" /> <strong>Current coordinator alert · {a().kind}</strong> — {a().message}
    <Show when={p.link}> <a href={p.link}>System metrics</a></Show>
  </div>}</For>
}

// Trends needs only current alerts, independent of the selected run history.
export function SystemAlerts(p: { link: string; refreshKey: number }) {
  const [alerts, setAlerts] = createSignal<Alert[]>()
  const [failed, fail] = createSignal(false)
  createEffect(() => p.refreshKey, () => {
    const controller = new AbortController()
    const to = Date.now() * 1000
    fail(false)
    load({ from: to - 60e6, to }, controller.signal)
      .then(data => { if (!controller.signal.aborted) setAlerts(data.alerts) })
      .catch(() => { if (!controller.signal.aborted) fail(true) })
    return () => controller.abort()
  })
  return <Show when={!failed()} fallback={
    <p class="hint"><a class="link" href={p.link}>System alerts unavailable</a></p>
  }><Alerts alerts={alerts()} link={p.link} /></Show>
}

function createSystemReport(p: Props) {
  type Result = { key: string; data?: Report & { range: Window }; loading: boolean; error?: string }
  const [result, setResult] = createSignal<Result>()
  // A relative refresh advances both bounds. Keep its last good response
  // (including its original axis), but never carry it to another range.
  const key = createMemo(() => {
    const { from, to } = p.window
    if (p.live) return `live:${to - from}`
    if (!p.coordinator && !p.query.has("from")) return `relative:${to - from}`
    return `${from}:${to}`
  })
  const current = createMemo(() => result()?.key === key() ? result() : undefined)
  createEffect(() => [p.window, key(), p.refreshKey] as const, ([range, id]) => {
    const controller = new AbortController()
    setResult(prev => ({ key: id, loading: true, data: prev?.key === id ? prev.data : undefined }))
    load(range, controller.signal).then(report => {
      if (!controller.signal.aborted) setResult({ key: id, loading: false, data: { ...report, range } })
    }).catch(e => {
      if (!controller.signal.aborted) setResult(prev => ({ ...prev, key: id, loading: false, error: e.message }))
    })
    return () => controller.abort()
  })
  createEffect(() => p.live, live => {
    if (!live) return
    const poll = () => { if (!document.hidden && !current()?.loading) p.refresh() }
    const timer = setInterval(poll, 15000)
    document.addEventListener("visibilitychange", poll)
    return () => {
      clearInterval(timer)
      document.removeEventListener("visibilitychange", poll)
    }
  })
  return current
}

function plots(group: string, rows: Sample[]): Plot[] {
  const line = (label: string, field: keyof Sample, color: string) =>
    ({ label, color: `var(--${color})`, values: rows.map(s => s[field]) })
  if (group === "capacity") return [
    { title: "CPU cores", format: cores, lines: [
      line("Capacity", "cpuMilli", "faint"), line("Reserved", "reservedCpuMilli", "accent"),
    ] },
    { title: "Memory", format: size, lines: [
      line("Capacity", "memoryBytes", "faint"), line("Reserved", "reservedMemoryBytes", "blue"),
    ] },
  ]
  if (group === "coordinator") return [
    { title: "Coordinator heap", format: size, lines: [line("Heap", "heapBytes", "accent")] },
    { title: "Goroutines", format: number, lines: [line("Active", "goroutines", "blue")] },
  ]
  const events = { title: "Event backlog", format: number, lines: [line("Pending", "pendingEvents", "amber")] }
  if (group === "events") return [
    events, { title: "Buffered data", format: size, lines: [line("Pending", "pendingBytes", "blue")] },
  ]
  return [
    { title: "Workload", format: number, lines: [line("Running", "running", "accent"), line("Ready", "ready", "blue")] },
    events,
  ]
}

function cpu(s: Sample) {
  return `${cores(s.reservedCpuMilli)} / ${s.cpuMilli ? cores(s.cpuMilli) : "—"} cores`
}
function memory(s: Sample) {
  return `${size(s.reservedMemoryBytes)} / ${s.memoryBytes ? size(s.memoryBytes) : "—"}`
}

function Capacity(p: { row: Sample }) {
  return <>
    <h2>Scheduling capacity</h2>
    <div class="ix-resources sheet">
      <div>
        <strong>CPU reserved</strong><span>{cpu(p.row)}</span>
        <Show when={p.row.cpuMilli}><Meter used={p.row.reservedCpuMilli} total={p.row.cpuMilli} /></Show>
      </div>
      <div>
        <strong>Memory reserved</strong><span>{memory(p.row)}</span>
        <Show when={p.row.memoryBytes}><Meter used={p.row.reservedMemoryBytes} total={p.row.memoryBytes} tone="blue" /></Show>
      </div>
    </div>
  </>
}

function Infrastructure(p: { live?: Sample }) {
  const links = [
    { href: "#@cluster/queues", icon: ListOrdered, text: "Queues", detail: () => p.live
      ? `${number(p.live.running)} running · ${number(p.live.ready)} ready` : "View current workload" },
    { href: "#@cluster", icon: Server, text: "Agents", detail: () => p.live
      ? `${number(p.live.agents)} online` : "View connected agents" },
    { href: "#@storage", icon: Database, text: "Storage", detail: () => p.live
      ? `${size(p.live.pendingBytes)} pending` : "View current usage" },
  ]
  return <>
    <h2>Infrastructure</h2>
    <div class="cx-table ix-infra">
      <For each={links}>{link => <a class="cx-row" href={link.href}>
        <span class="glyph"><link.icon /></span><strong>{link.text}</strong><span>{link.detail()}</span><ChevronRight />
      </a>}</For>
    </div>
  </>
}

function SampleDetail(p: { row: Sample }) {
  const sections = createMemo(() => {
    const s = p.row
    return [
      { title: "Queues", rows: [["Running steps", number(s.running)], ["Ready steps", number(s.ready)]] },
      { title: "Agents", rows: [
        ["Online", number(s.agents)], ["CPU reserved", cpu(s)], ["Memory reserved", memory(s)],
      ] },
      { title: "Events", rows: [["Pending events", number(s.pendingEvents)], ["Buffered data", size(s.pendingBytes)]] },
      { title: "Coordinator", rows: [["Heap", size(s.heapBytes)], ["Goroutines", number(s.goroutines)]] },
    ]
  })
  return <div class="ix-detail">
    <strong>{dateTime(p.row.at)}</strong><p>Recorded interval averages</p>
    <For each={sections()}>{section => <>
      <h3>{section.title}</h3>
      <dl><For each={section.rows}>{([label, value]) => <div><dt>{label}</dt><dd>{value}</dd></div>}</For></dl>
    </>}</For>
  </div>
}

export function System(p: Props) {
  const result = createSystemReport(p)
  const data = createMemo(() => result()?.data)
  const rows = createMemo(() => data()?.series ?? [])
  // The coordinator always sends its current snapshot, even for custom ranges.
  const live = () => p.live ? data()?.live : undefined
  const latest = () => live() ?? rows().at(-1)
  const group = createMemo(() => {
    const key = p.query.get("system")
    return key === "capacity" || key === "coordinator" || key === "events" ? key : "workload"
  })
  const focus = (system: string) => location.hash = p.href({ system, inspect: "" })
  const charts = createMemo(() => plots(group(), rows()))
  const axis = createMemo(() => {
    const report = data()
    if (report?.series?.length) return sampleAxis(report.range, report.series, report.intervalUs)
  })
  const selected = createMemo(() => {
    const id = p.query.get("inspect") || ""
    return id.startsWith("sample:") ? id : ""
  })
  const sample = createMemo(() => {
    const id = selected()
    if (id) return rows().find(s => `sample:${s.at}` === id)
  })
  return <>
    <Show when={result()?.error}>{message => <div role="alert" class="error ix-system-alert">
      {message()} {data() && "Showing the previous result. "}<button onClick={p.refresh}>Retry</button>
    </div>}</Show>
    <Show when={data()} fallback={<Show when={!result()?.error}><p role="status">Loading system metrics…</p></Show>}>
      <Show when={p.coordinator}><Alerts alerts={data()?.alerts} /></Show>
      <Show when={latest()} fallback={<div class="sheet ix-empty">
        <Activity /><h2>No system samples in this period</h2>
        <p>{p.coordinator ? "Try a longer time range." : "Live system metrics are available on the coordinator."}</p>
      </div>}>{row => <>
        <p class="hint" aria-busy={result()?.loading ? "true" : "false"}>
          {live() ? "Live snapshot" : "Last recorded sample"} · {dateTime(row().at)}
          {p.live && " · Refreshes every 15 seconds"}
        </p>
        <div class="cx-metrics">
          <Metric icon={Activity} label="Running steps" tone="blue" value={number(row().running)} note={`${number(row().ready)} ready`}
            active={group() === "workload"} onClick={() => focus("workload")} />
          <Metric icon={Server} label="Online agents" tone="green" value={number(row().agents)} note={`${cores(row().cpuMilli)} cores total`}
            active={group() === "capacity"} onClick={() => focus("capacity")} />
          <Metric icon={MemoryStick} label="Coordinator heap" value={size(row().heapBytes)} note={`${number(row().goroutines)} goroutines`}
            active={group() === "coordinator"} onClick={() => focus("coordinator")} />
          <Metric icon={Database} label="Pending events" tone="amber" value={number(row().pendingEvents)} note={size(row().pendingBytes)}
            active={group() === "events"} onClick={() => focus("events")} />
        </div>
        <Show when={axis()} fallback={<p class="hint">No historical samples in this period.</p>}>{timeline => <>
          <ChartPair axis={timeline()} charts={charts()} zoom={p.zoom}
            select={i => location.hash = p.href({ inspect: `sample:${rows()[i].at}` })} />
          <p class="hint ix-sample-note">Charts show recorded interval averages.
            {rows()[0]?.at < timeline().range.from && " The first interval overlaps the start of this range."}
          </p>
        </>}</Show>
        <Capacity row={row()} />
      </>}</Show>
      <Show when={p.coordinator}>
        <Infrastructure live={live()} />
        <Show when={data()?.recovery}>{counts => <>
          <h2>Recovery since coordinator startup</h2>
          <div class="sheet ix-recovery">
            <div>Scheduled retries<strong>{number(counts().retries)}</strong></div>
            <div>Scheduled recoveries<strong>{number(counts().recoveries)}</strong></div>
            <div>Indeterminate attempts<strong>{number(counts().indeterminate)}</strong></div>
            <div>Recovery refusals<strong>{number(counts().refusals)}</strong></div>
          </div>
          <p class="hint">Current totals across all projects, independent of the selected range.{" "}
            <a class="link" href={p.href({ inspect: "recovery" })}>Inspect recovered runs in this range</a>
          </p>
        </>}</Show>
      </Show>
    </Show>
    <Show when={selected()}>
      <Portal mount={p.panel}>
        <div style={{ display: "contents" }}>
          <Inspector open={selected()} title="System sample" agent={false} widthKey="nebula.insightsInspectorWidth"
            close={() => location.replace(p.href({ inspect: "" }))}>
            <Show when={sample()} fallback={<p role="status">{result()?.loading ? "Loading sample…"
              : result()?.error ? "Unable to load this sample." : "This sample is no longer available in the selected range."}</p>}>
              {row => <SampleDetail row={row()} />}
            </Show>
          </Inspector>
        </div>
      </Portal>
    </Show>
  </>
}
