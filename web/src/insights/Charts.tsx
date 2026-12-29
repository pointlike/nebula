import { createMemo, createSignal, createUniqueId, For, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { CalendarDays, ChevronDown, MousePointer2 } from "@lucide/solid"
import { duration } from "../timing"
import { bucketAxis, drawing, indexAt, type Axis, type Plot } from "./chartData"
import { fineTime, intervalLabel } from "./Filters"
import { display, measures, percent, reading, trendPlot } from "./overviewData"
import { metrics, rate, type Bucket, type MetricKey, type Overview, type View, type Window } from "./types"
import "./charts.css"

type Pair = {
  axis: Axis
  charts: Plot[]
  heading?: (index: number) => JSX.Element
  compact?: boolean
  pinned?: number
  select: (index: number) => void
  zoom: (range: Window) => void
}

const count = new Intl.NumberFormat().format
const green = "color-mix(in srgb, var(--green) 68%, var(--paper))"
const red = "color-mix(in srgb, var(--red) 76%, var(--paper))"
const blue = "color-mix(in srgb, var(--blue) 80%, var(--paper))"

function plots(rows: Bucket[]) {
  const line = (label: string, color: string, read: (b: Bucket) => number | undefined) =>
    ({ label, color, values: rows.map(read) })
  const failed = line("Failed", red, b => b.failed)
  const canceled = line("Canceled", "var(--line)", b => b.canceled)
  const outcome = (title: string, lines: Plot["lines"]): Plot => ({ title, format: count, stacked: true, lines })
  const time = (title: string, ...lines: Plot["lines"]): Plot => ({ title, unit: "duration", format: duration, lines })
  const metric = (key: MetricKey): Plot => {
    const { title, unit, format } = measures[key]
    return { title, unit, format, lines: [line(title, "var(--accent)", b => reading(key, b))] }
  }
  let total = 0
  return {
    outcomes: outcome("Run outcomes", [line("Passed", green, b => b.passed), failed, canceled]),
    unsuccessful: outcome("Unsuccessful runs", [failed, canceled]),
    success: { title: "Success rate", unit: "percent", format: percent, lines: [line("Passed", green, rate)] },
    firstPass: metric("firstPass"),
    cache: metric("cache"),
    retries: { title: "Failures and retries", format: count, lines: [failed, line("Retries", "var(--amber)", b => b.retries)] },
    duration: time("Run duration", line("P50", blue, b => b.p50Us), line("P95", "var(--accent)", b => b.p95Us),
      line("P99", "var(--faint)", b => b.p99Us)),
    queue: time("Queue time", line("Average per run", blue, b => b.count ? Math.round(b.queueUs / b.count) : undefined)),
    wait: metric("queue"),
    execution: time("Cumulative execution", line("All steps", "var(--accent)", b => total += b.executionUs)),
    cpu: time("CPU time", line("Recorded", blue, b => b.count ? b.cpuUs : undefined)),
  } satisfies Record<string, Plot>
}

type ChartKey = keyof ReturnType<typeof plots>
const defaults: Record<MetricKey, [ChartKey, ChartKey]> = {
  runs: ["outcomes", "duration"], success: ["success", "retries"],
  duration: ["duration", "queue"], execution: ["execution", "cpu"],
  median: ["duration", "outcomes"], firstPass: ["firstPass", "retries"],
  queue: ["wait", "queue"], cache: ["cache", "duration"],
}

type ChartProps = View & { report: Overview; metric: MetricKey; zoom: (range: Window) => void; pinned?: number }

export function OverviewTrend(p: ChartProps & { choose: (key: MetricKey) => void }) {
  const rows = () => p.report.series
  const axis = createMemo(() => bucketAxis(p.report, rows()))
  const charts = createMemo(() => [trendPlot(p.metric, p.report)])
  const day = 86400e6
  const daily = () => rows().length > 0 && rows()[0].to - rows()[0].from === day
  const days = () => (p.report.to - p.report.from) / day
  const spanLabel = () => Number.isInteger(days()) ? `${days()} ${days() === 1 ? "day" : "days"}` : "Current"
  const selected = () => p.pinned == null ? undefined : rows()[p.pinned]
  const prior = () => p.pinned == null ? p.report.previous : p.report.previousSeries?.[p.pinned]
  const pin = (interval: string) => { location.hash = p.href({ interval }) }
  return <>
    <div class="io-head">
      <h2>{daily() ? "Daily trend" : "Interval trend"}</h2>
      <label class="ic-choice">
        {measures[p.metric].title}<ChevronDown />
        <select aria-label="Trend metric" value={p.metric} onChange={e => p.choose(e.currentTarget.value as MetricKey)}>
          <For each={metrics}>{key => <option value={key}>{measures[key].title}</option>}</For>
        </select>
      </label>
    </div>
    <div class="io-reading">
      <span>{selected() ? "Selected" : spanLabel()}<strong>{display(p.metric, selected() ?? p.report.totals)}</strong></span>
      <Show when={prior()}>{before =>
        <span>Previous<strong>{display(p.metric, before())}</strong></span>
      }</Show>
    </div>
    <ChartPair compact axis={axis()} charts={charts()} zoom={p.zoom} pinned={p.pinned}
      select={i => pin(i === p.pinned ? "" : String(i))} />
    <div class="io-interval">
      <span><MousePointer2 />Select to filter · Drag to zoom</span>
      <label class="ic-choice">
        <CalendarDays />{selected() ? `Interval ${p.pinned! + 1}` : "All intervals"}<ChevronDown />
        <select aria-label="Filter by interval" value={p.pinned ?? ""} onChange={e => pin(e.currentTarget.value)}>
          <option value="">All intervals</option>
          <For each={rows()}>{(row, i) => <option value={i()}>{i() + 1}. {intervalLabel(row)}</option>}</For>
        </select>
      </label>
    </div>
  </>
}

export function Charts(p: ChartProps) {
  const options = createMemo(() => plots(p.report.series))
  const keys = Object.keys(options()) as ChartKey[]
  // Summary metrics choose a pair; either plot can then be changed independently.
  const fields = ["leftPlot", "rightPlot"]
  const choices = fields.map((field, i) => createMemo(() => {
    const value = p.query.get(field)
    return keys.find(key => key === value) ?? defaults[p.metric][i]
  }))
  const charts = createMemo(() => choices.map(choice => options()[choice()]))
  const axis = createMemo(() => bucketAxis(p.report, p.report.series))
  function choose(i: number) {
    return <label class="ic-choice">
      {charts()[i].title}<ChevronDown />
      <select aria-label={i ? "Second chart metric" : "First chart metric"} value={choices[i]()}
        onChange={e => {
          const key = e.currentTarget.value
          location.hash = p.href({ [fields[i]]: key === defaults[p.metric][i] ? "" : key })
        }}>
        <For each={keys}>{key => <option value={key}>{options()[key].title}</option>}</For>
      </select>
    </label>
  }
  return <ChartPair axis={axis()} charts={charts()} zoom={p.zoom} heading={choose} pinned={p.pinned}
    select={i => location.hash = p.href({ interval: i === p.pinned ? "" : String(i) })} />
}

const date = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric" })
const clock = new Intl.DateTimeFormat("en-GB", { hour: "2-digit", minute: "2-digit" })
const seconds = new Intl.DateTimeFormat("en-GB", { timeStyle: "medium" })

function timeLabels({ from, to }: Window) {
  const span = to - from
  const week = span === 7 * 86400e6
  const labels = Array.from({ length: week ? 7 : 5 }, (_, i) => {
    if (span < 4e6) return i === 0 ? fineTime(from, span) : i === 4 ? fineTime(to, span) : ""
    const t = (from + span * (week ? (i + .5) / 7 : i / 4)) / 1000
    if (span >= 4 * 86400e6) return date.format(t)
    if (span > 86400e6) return `${date.format(t)}\n${clock.format(t)}`
    return (span < 240e6 ? seconds : clock).format(t)
  })
  return { labels, week }
}

function Traces(p: { plot: Plot; graph: ReturnType<typeof drawing> }) {
  const gradient = createUniqueId()
  return <svg aria-hidden="true" viewBox="0 0 100 100" preserveAspectRatio="none">
    <Show when={!p.plot.stacked}>
      <defs><linearGradient id={gradient} x1="0" x2="0" y1="0" y2="1">
        <stop offset="0%" stop-color={p.graph.primary.color} stop-opacity={p.plot.fit ? ".2" : ".045"} />
        <stop offset="100%" stop-color={p.graph.primary.color} stop-opacity="0" />
      </linearGradient></defs>
      <path fill={`url(#${gradient})`} d={p.graph.area} />
    </Show>
    <For each={p.graph.layers} keyed={l => l.line.label}>{layer => <g style={{ color: layer().line.color }}>
      <path d={layer().path} fill={p.plot.stacked ? "currentColor" : "none"} stroke={p.plot.stacked ? "none" : "currentColor"}
        stroke-width={layer().line === p.graph.primary ? 1.9 : 1.55}
        stroke-dasharray={layer().line.dashed || layer().line === p.plot.lines[2] ? "4 5" : undefined}
        stroke-linejoin="round" stroke-linecap="round" vector-effect="non-scaling-stroke" />
      <Show when={layer().dots}><path d={layer().dots} stroke="currentColor" stroke-width="4"
        stroke-linecap="round" vector-effect="non-scaling-stroke" /></Show>
    </g>}</For>
  </svg>
}

type Pointer = PointerEvent & { currentTarget: HTMLDivElement }

export function ChartPair(p: Pair) {
  const time = createMemo(() => timeLabels(p.axis.range))
  // Keep the cursor and either end of a drag on the same readings as the
  // window advances. Paths depend only on data and legend state.
  const [cursor, inspect] = createSignal<number>()
  const [anchor, mark] = createSignal<number>()
  const points = () => p.axis.points
  const last = () => points().length - 1
  const index = createMemo(() => cursor() == null ? p.pinned ?? last() : indexAt(p.axis, cursor()!))
  const selection = createMemo(() => {
    const i = index()
    if (i < 0) return
    const a = anchor() == null ? i : indexAt(p.axis, anchor()!)
    const lo = points()[Math.min(a, i)], hi = points()[Math.max(a, i)]
    const label = i === a && p.axis.samples ? `${date.format(lo.at / 1000)}, ${seconds.format(lo.at / 1000)}`
      : intervalLabel({ from: lo.from, to: hi.to })
    return { label, range: i !== a, x: points()[i].x, left: lo.left, right: hi.right }
  })
  let drag: { id: number; x: number; start: number } | undefined
  function clear() {
    drag = undefined
    mark()
    inspect()
  }
  function activate(i: number, start?: number) {
    clear()
    if (i < 0) return
    const a = start == null ? i : indexAt(p.axis, start)
    if (i === a) p.select(i)
    else p.zoom({ from: points()[Math.min(i, a)].from, to: points()[Math.max(i, a)].to })
  }
  function hit(e: Pointer) {
    const rect = e.currentTarget.getBoundingClientRect()
    const { from, to } = p.axis.range
    return indexAt(p.axis, from + (e.clientX - rect.left) / rect.width * (to - from))
  }
  function down(e: Pointer) {
    if (e.button || !e.isPrimary || !points().length) return
    e.currentTarget.setPointerCapture(e.pointerId)
    drag = { id: e.pointerId, x: e.clientX, start: points()[hit(e)].at }
    mark()
    inspect(drag.start)
  }
  function move(e: Pointer) {
    if (!e.isPrimary || (drag && drag.id !== e.pointerId)) return
    if (drag && Math.abs(e.clientX - drag.x) < 4) return
    mark(drag?.start)
    inspect(points()[hit(e)]?.at)
  }
  function up(e: Pointer) {
    if (drag?.id !== e.pointerId) return
    activate(Math.abs(e.clientX - drag.x) < 4 ? indexAt(p.axis, drag.start) : hit(e), drag.start)
  }
  function navigate(e: KeyboardEvent) {
    const i = index()
    if (i < 0) return
    let next: number
    switch (e.key) {
      case "ArrowLeft": case "ArrowDown": next = Math.max(0, i - 1); break
      case "ArrowRight": case "ArrowUp": next = Math.min(last(), i + 1); break
      case "Home": next = 0; break
      case "End": next = last(); break
      case "Enter": case " ": e.preventDefault(); activate(i, anchor()); return
      case "Escape":
        if (p.pinned != null) p.select(p.pinned)
        else if (cursor() == null) return
        e.preventDefault()
        e.stopPropagation()
        clear()
        return
      default: return
    }
    e.preventDefault()
    mark(e.shiftKey ? anchor() ?? points()[i].at : undefined)
    inspect(points()[next].at)
  }

  const [hidden, hide] = createSignal(new Set<string>())
  function toggle(key: string) {
    const next = new Set(hidden())
    if (!next.delete(key)) next.add(key)
    hide(next)
  }
  const action = () => p.axis.samples ? "inspect" : "filter"
  return <div class={p.compact ? "ic-pair ic-compact" : "ic-pair ix-pair"}>
    <For each={p.charts} keyed={false}>{(plot, i) => {
      const key = (label: string) => `${i}:${plot().title}:${label}`
      const visible = createMemo(() => plot().lines.filter(l => !hidden().has(key(l.label))))
      const measured = createMemo(() => visible().some(l => l.values.some(v => v != null)))
      const graph = createMemo(() => drawing(plot(), visible(), points()))
      const value = (line: Plot["lines"][number], missing: string) => {
        const v = line.values[index()]
        return v == null ? missing : plot().format(v)
      }
      const description = () => selection()?.range ? `Zoom to ${selection()?.label}`
        : `${selection()?.label}. ${visible().map(l => `${l.label}: ${value(l, "unavailable")}`).join(", ")}`
      return <section class="ic-chart">
        <Show when={!p.compact}><div class="ic-head">
          <h2>{p.heading?.(i) ?? plot().title}</h2>
          <div class="ic-legend" role="group" aria-label={`${plot().title} series`}>
            <For each={plot().lines} keyed={l => l.label}>{line =>
              <button type="button" aria-pressed={hidden().has(key(line().label)) ? "false" : "true"} onClick={() => toggle(key(line().label))}>
                <i style={{ color: line().color }} />{line().label}
              </button>
            }</For>
          </div>
        </div></Show>
        <Show when={points().length && measured()} fallback={
          <div class="ic-empty">{visible().length ? "No measurements in this range" : "Select a series above"}</div>
        }>
          <div class="ic-graph">
            <div class="ic-scale" aria-hidden="true">
              <For each={graph().ticks}>{n => <span>{plot().format(n)}</span>}</For>
            </div>
            <div class="ic-plot" role="slider" tabindex={0} aria-label={plot().title}
              aria-description={`Use the arrow keys to explore. Enter ${p.axis.samples ? "inspects the selected reading" : "filters by interval"}. Shift and arrows select a range, then Enter zooms. Escape clears.`}
              aria-valuemin={0} aria-valuemax={last()} aria-valuenow={index()} aria-valuetext={description()}
              onFocus={() => inspect(points()[index()]?.at)} onBlur={() => { if (!drag) clear() }} onKeyDown={navigate}
              onPointerDown={down} onPointerMove={move} onPointerUp={up}
              onPointerLeave={() => { if (!drag) clear() }}
              onPointerCancel={clear} onLostPointerCapture={e => { if (drag?.id === e.pointerId) clear() }}>
              <div class="ic-grid" aria-hidden="true"><For each={graph().ticks}>{() => <i />}</For></div>
              <Show when={p.pinned != null && points()[p.pinned]}>{pin =>
                <div class="ic-pin" aria-hidden="true" style={{ left: `${pin().left}%`, right: `${100 - pin().right}%` }} />
              }</Show>
              <Traces plot={plot()} graph={graph()} />
              <div class="ic-times" aria-hidden="true" data-week={time().week ? "" : undefined}
                data-multiline={time().labels[0].includes("\n") ? "" : undefined}>
                <For each={time().labels}>{text => <span>{text}</span>}</For>
              </div>
              <Show when={cursor() != null && selection()}>{at =>
                <div class="ic-focus" aria-hidden="true" style={{ "--x": `${at().x}%` }}>
                  <Show when={at().range} fallback={<div class="ic-guide">
                    <Show when={!plot().stacked}><For each={visible()}>{line =>
                      <Show when={line.values[index()] != null}>
                        <i style={{ color: line.color, top: `${graph().y(line.values[index()]!)}%` }} />
                      </Show>
                    }</For></Show>
                  </div>}>
                    <div class="ic-band" style={{ left: `${at().left}%`, right: `${100 - at().right}%` }} />
                  </Show>
                  <div class="ic-tip" data-left={at().x > 50 ? "" : undefined}>
                    <strong>{at().label}</strong>
                    <Show when={!at().range} fallback={<span>Zoom to range</span>}>
                      <For each={visible()}>{line =>
                        <span><i style={{ color: line.color }} />{line.label}<b>{value(line, "—")}</b></span>
                      }</For>
                      <div class="ic-hint">
                        <div>Click to {action()} · Drag to zoom</div>
                        <div>Enter to {action()} · Shift + arrows to zoom</div>
                      </div>
                    </Show>
                  </div>
                </div>
              }</Show>
            </div>
          </div>
        </Show>
      </section>
    }}</For>
  </div>
}
