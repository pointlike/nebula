import type { JSX } from "@solidjs/web"
import { createMemo, createSignal, For, onCleanup, onSettled, Show } from "solid-js"
import { Folder, Radio, RefreshCw, Workflow } from "@lucide/solid"
import { dateTime, duration, request, time, type Run } from "./model"

export { runHref } from "./model"
const numbers = new Intl.NumberFormat(undefined, { maximumSignificantDigits: 6 })
export const number = (n: number) => numbers.format(n)
export const stamp = (at: number) => `${time(at)}.${String(Math.floor(at / 1000) % 1000).padStart(3, "0")}`

export const periods = [
  ["1h", "Last hour", 1], ["24h", "Last 24 hours", 24], ["7d", "Last 7 days", 168],
  ["30d", "Last 30 days", 720], ["90d", "Last 90 days", 2160], ["1y", "Last year", 8760],
] as const

export function HistoryFilters(p: {
  range: string; project: string; pipeline: string; runs?: Run[]
  link: (range: string, project: string, pipeline: string) => string
}) {
  const filters = createMemo(() => {
    const projects = new Set([p.project]), pipelines = new Set([p.pipeline])
    for (const r of p.runs || []) {
      if (r.project) projects.add(r.project)
      if (!p.project || r.project === p.project) pipelines.add(r.pipeline || r.name)
    }
    return { projects: [...projects].filter(Boolean).sort(), pipelines: [...pipelines].filter(Boolean).sort() }
  })
  return <>
    <select aria-label="Time range" onChange={e => location.hash = p.link(e.currentTarget.value, p.project, p.pipeline)}>
      <For each={periods}>{([key, name]) => <option value={key} selected={key === p.range}>{name}</option>}</For>
    </select>
    <Show when={p.runs}>
      <label class="search"><Folder aria-hidden="true" /><input type="search" aria-label="Project" placeholder="All projects" value={p.project}
        list="insight-projects" title="Choose a recent project or enter a project name"
        onChange={e => location.hash = p.link(p.range, e.currentTarget.value, "")} /></label>
      <datalist id="insight-projects"><For each={filters().projects}>{name => <option value={name} />}</For></datalist>
      <label class="search"><Workflow aria-hidden="true" /><input type="search" aria-label="Pipeline" placeholder="All pipelines" value={p.pipeline}
        list="insight-pipelines" title="Choose a recent pipeline or enter a pipeline name"
        onChange={e => location.hash = p.link(p.range, p.project, e.currentTarget.value)} /></label>
      <datalist id="insight-pipelines"><For each={filters().pipelines}>{name => <option value={name} />}</For></datalist>
    </Show>
  </>
}

// Each report belongs to one hash route. Only the live system view polls.
export function Report<T>(p: {
  url: () => string; live?: boolean; tools?: JSX.Element; loadingText?: string; children: (data: T) => JSX.Element
}) {
  const [data, setData] = createSignal<T>()
  const [error, fail] = createSignal("")
  const [loading, setLoading] = createSignal(false)
  const controller = new AbortController()
  async function refresh() {
    if (loading()) return
    setLoading(true)
    try {
      const result = await request<T>(p.url(), { signal: controller.signal })
      if (!controller.signal.aborted) {
        setData(() => result)
        fail("")
      }
    } catch (e) {
      if (!controller.signal.aborted) fail((e as Error).message)
    } finally { setLoading(false) }
  }
  onSettled(() => {
    void refresh()
    if (p.live) {
      const timer = setInterval(() => { if (!document.hidden) void refresh() }, 15000)
      return () => clearInterval(timer)
    }
  })
  onCleanup(() => controller.abort())
  return <>
    <div class="report-tools">
      {p.tools}
      <button class="icon" title="Refresh data" aria-label="Refresh data" disabled={loading()} onClick={refresh}>
        <RefreshCw class={loading() ? "spin" : ""} />
      </button>
    </div>
    <Show when={error()}><div role="alert" class="error">
      {error()} <Show when={data()}>Showing the previous result. </Show><button disabled={loading()} onClick={refresh}>Retry</button>
    </div></Show>
    <Show when={data()} keyed fallback={<Show when={loading()}><p role="status">{p.loadingText || "Loading insights…"}</p></Show>}>
      {result => p.children(result)}
    </Show>
  </>
}

export function Measures(p: { items: [string, JSX.Element, JSX.Element?][] }) {
  return <dl class="sheet measures">
    <For each={p.items}>{([name, value, hint]) => <div>
      <dt>{name}</dt><dd>{value}</dd><Show when={hint}><dd class="hint">{hint}</dd></Show>
    </div>}</For>
  </dl>
}

export type Work = {
  queueUs: number; executionUs: number; retries: number; recoveries?: number; preemptions: number
}
export type SignalStats = { signalWaitUs?: number; signalsReceived?: number; signalsTimedOut?: number }

export function SignalSummary(p: { stats: SignalStats }) {
  const { signalWaitUs = 0, signalsReceived = 0, signalsTimedOut = 0 } = p.stats
  return <Show when={signalWaitUs || signalsReceived || signalsTimedOut}>
    <p class="signal-summary" title="Time summed across signal waits, separate from worker execution.">
      <span><Radio />Total signal wait <strong>{duration(signalWaitUs)}</strong></span>
      <span><strong>{number(signalsReceived)}</strong> received</span>
      <span><strong>{number(signalsTimedOut)}</strong> timed out</span>
    </p>
  </Show>
}

export function DataTable<T>(p: {
  columns: string[]; rows: T[]; children: (row: T) => JSX.Element; empty?: string; limit?: number; label?: string
}) {
  const limit = p.limit || 30
  const [count, setCount] = createSignal(limit)
  return <div class="sheet rows">
    <Show when={p.rows.length} fallback={<p class="missing">{p.empty || "No data recorded."}</p>}>
      <div class="scroll" tabindex={0} role="group" aria-label={p.label}>
        <table aria-label={p.label}>
          <thead><tr><For each={p.columns}>{name => <th scope="col">{name}</th>}</For></tr></thead>
          <tbody><For each={p.rows.slice(0, count())}>{row => <tr>{p.children(row)}</tr>}</For></tbody>
        </table>
      </div>
      <Show when={p.rows.length > count()}>
        <button class="more" onClick={() => setCount(n => n + limit)}>Show more · {count()} of {p.rows.length}</button>
      </Show>
    </Show>
  </div>
}

// Keep bars on the same scale even when a table is filtered or paged.
export function TimingBar(p: { us: number; max: number; muted?: boolean }) {
  return <span aria-hidden="true" class="timing-bar">
    <i class={p.muted ? "muted" : ""} style={{ width: `${p.max ? p.us / p.max * 100 : 0}%` }} />
  </span>
}

type Line<T> = [label: string, color: string, value: (row: T) => number]
const day = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" })
const interval = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" })

// One SVG path per series, including stacked bars. Empty buckets break a line
// rather than implying a measured zero.
export function Trend<T extends { at: number }>(p: {
  title: string; rows: T[]; lines: Line<T>[]; format?: (n: number) => string; stacked?: boolean
  defined?: (row: T) => boolean; bucketEnd?: number
}) {
  const [cursor, setCursor] = createSignal<number>()
  const format = (n: number) => (p.format || number)(n)
  const chart = createMemo(() => {
    const rows = [...p.rows].sort((a,b) => a.at - b.at)
    const last = rows.length - 1
    const start = rows[0]?.at, end = rows[last]?.at
    const span = end - start
    const width = Math.min(42, 480 / rows.length)
    const inset = p.stacked ? width / 2 : 0
    const defined = rows.map(r => !p.defined || p.defined(r))
    const latest = defined.lastIndexOf(true)
    const x = rows.map((r,i) => {
      const t = span ? (r.at - start) / span : last ? i / last : 0.5
      return inset + t * (600 - inset * 2)
    })
    let min = 0, max = 0
    const base = rows.map(() => 0)
    for (const [, , read] of p.lines) rows.forEach((row,i) => {
      if (!defined[i]) return
      const n = p.stacked ? (base[i] += read(row)) : read(row)
      min = Math.min(min, n)
      max = Math.max(max, n)
    })
    if (max === min) max = 1
    const y = (v: number) => 140 * (max - v) / (max - min)
    base.fill(0)
    const paths = p.lines.map(([label, color, read]) => {
      const path = rows.map((row,i) => {
        if (!defined[i]) return ""
        const n = read(row)
        if (!p.stacked) {
          if (!defined[i-1] && !defined[i+1]) return `M${x[i]-2},${y(n)}h4`
          return `${defined[i-1] ? "L" : "M"}${x[i]},${y(n)}`
        }
        if (!n) return ""
        const bottom = y(base[i])
        base[i] += n
        return `M${x[i] - width/2},${y(base[i])}h${width}V${bottom}h${-width}Z`
      }).join("")
      return { label, color: `var(--${color})`, read, path }
    })
    return { rows, last, latest, defined, min, max, x, y, paths, span }
  })
  const index = createMemo(() => Math.min(cursor() ?? chart().latest, chart().last))
  const row = () => chart().rows[index()]
  const value = (read: (row: T) => number) => chart().defined[index()] ? format(read(row())) : "—"
  const selectedTime = createMemo(() => {
    if (!row()) return ""
    if (p.bucketEnd) {
      const end = chart().rows[index()+1]?.at ?? p.bucketEnd
      return interval.formatRange(row().at / 1000, end / 1000)
    }
    return chart().span < 1e6 ? `${day.format(row().at / 1000)}, ${stamp(row().at)}` : dateTime(row().at)
  })
  const axis = (at: number) => chart().span >= 86400e6 ? day.format(at / 1000) : chart().span < 1e6 ? stamp(at) : time(at)
  function point(e: PointerEvent & {currentTarget: HTMLDivElement}) {
    const rect = e.currentTarget.getBoundingClientRect()
    const pos = (e.clientX - rect.left) / rect.width * 600
    const { x, last } = chart()
    let lo = 0, hi = last
    while (lo < hi) {
      const mid = (lo + hi) >> 1
      if (pos > (x[mid] + x[mid + 1]) / 2) lo = mid + 1
      else hi = mid
    }
    setCursor(lo)
  }
  function key(e: KeyboardEvent) {
    const last = chart().last
    if (e.key === "ArrowLeft" || e.key === "ArrowDown") setCursor(Math.max(0, index()-1))
    else if (e.key === "ArrowRight" || e.key === "ArrowUp") setCursor(Math.min(last, index()+1))
    else if (e.key === "Home") setCursor(0)
    else if (e.key === "End") setCursor(last)
    else return
    e.preventDefault()
  }
  return <section class="sheet trend">
    <div class="trend-title"><h3>{p.title}</h3><Show when={row()}><time>{selectedTime()}</time></Show></div>
    <Show when={row()} fallback={<p class="missing">No samples in this period.</p>}>
      <div class="trend-key">
        <For each={chart().paths}>{line => <span>
          <i style={{ background: line.color }} />{line.label} <strong>{value(line.read)}</strong>
        </span>}</For>
      </div>
      <div class="trend-grid">
        <div class="y-axis"><span>{format(chart().max)}</span><span>{format(chart().min)}</span></div>
        <div class="plot" role="slider" tabindex={0} aria-label={p.title} aria-valuemin={0} aria-valuemax={chart().last}
          title="Use the arrow keys to inspect samples. Home and End go to the first and last samples."
          aria-valuenow={index()} aria-valuetext={`${selectedTime()} ${chart().defined[index()] ? chart().paths.map(l => `${l.label}: ${value(l.read)}`).join(", ") : "No samples"}`}
          onPointerDown={point} onPointerMove={point} onPointerLeave={e => { if (e.pointerType === "mouse") setCursor() }}
          onKeyDown={key} onBlur={() => setCursor()}>
          <svg viewBox="0 0 600 140" preserveAspectRatio="none" aria-hidden="true">
            <path d="M0 0H600 M0 35H600 M0 70H600 M0 105H600 M0 140H600" stroke="var(--edge)" vector-effect="non-scaling-stroke" />
            <For each={chart().paths}>{line =>
              <path d={line.path} stroke={p.stacked ? "none" : line.color} stroke-linejoin="round" stroke-linecap="round"
                fill={p.stacked ? line.color : "none"} vector-effect="non-scaling-stroke" />
            }</For>
          </svg>
          <div class="crosshair" style={{ left: `${chart().x[index()] / 6}%` }}>
            <Show when={!p.stacked && chart().defined[index()]}><For each={chart().paths}>{line =>
              <i style={{ top: `${chart().y(line.read(row())) / 1.4}%`, background: line.color }} />
            }</For></Show>
          </div>
        </div>
        <div class="x-axis"><span>{axis(chart().rows[0].at)}</span>
          <Show when={chart().span > 0}><span>{axis(chart().rows[chart().last].at)}</span></Show>
        </div>
      </div>
    </Show>
  </section>
}
