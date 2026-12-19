import { createMemo, createSignal, For, Show } from "solid-js"
import { ChartSpline, Search, SquareTerminal, X } from "@lucide/solid"
import type { View } from "./insights/types"
import { CopyButton, dateTime, label } from "./model"
import { DataTable, Measures, number, stamp, Trend } from "./InsightUI"

export type Observation = {
  at: number; kind: "counter" | "gauge" | "histogram" | "log"; name?: string; description?: string
  labels?: Record<string, string>; value: number; level?: string; message?: string; fields?: Record<string, unknown>
}

function Metric(p: { samples: Observation[] }) {
  const first = p.samples[0]
  const values = p.samples.map(s => s.value)
  const latest = values[values.length - 1]
  const sum = values.reduce((a,b) => a + b, 0)
  values.sort((a,b) => a - b)
  const percentile = (q: number) => number(values[Math.ceil(q * values.length) - 1])
  return <>
    <Show when={first.description}><p>{first.description}</p></Show>
    <Show when={first.labels}><p class="metric-labels">
      <For each={Object.entries(first.labels || {})}>{([key,value]) => <code>{key}={value}</code>}</For>
    </p></Show>
    <Measures items={first.kind === "histogram" ? [
      ["Samples", values.length], ["P50", percentile(.5)], ["P95", percentile(.95)], ["P99", percentile(.99)],
    ] : [
      ["Samples", values.length], first.kind === "counter" ? ["Total", number(sum)] : ["Latest", number(latest)],
      ["Minimum", number(values[0])], ["Maximum", number(values[values.length - 1])],
    ]} />
    <Trend title={first.name || label(first.kind)} rows={p.samples}
      lines={[[first.kind === "counter" ? "Increment" : "Value", "accent", s => s.value]]} />
    <h2>Measurements</h2>
    <DataTable label="Measurements" rows={p.samples} columns={["Time", first.kind === "counter" ? "Increment" : "Value"]} limit={10}>{s => <>
      <th scope="row" title={dateTime(s.at)}>{stamp(s.at)}</th><td>{s.value}</td>
    </>}</DataTable>
  </>
}

export function AppMetrics(p: { entries: Observation[]; view: View }) {
  const groups = new Map<string, Observation[]>()
  for (const sample of p.entries) {
    const labels = Object.entries(sample.labels || {}).sort(([a],[b]) => a.localeCompare(b))
    const key = JSON.stringify([sample.kind, sample.name, labels])
    if (!groups.has(key)) groups.set(key, [])
    groups.get(key)!.push(sample)
  }
  const series = [...groups.values()]
  const selected = createMemo(() => {
    const value = p.view.query.get("series")
    const index = series.findIndex(([s], i) => value === String(i) || value === s.name)
    return Math.max(0, index)
  })
  return <Show when={series.length} fallback={<p class="missing">No application metrics recorded for this run.</p>}>
    <div class="ia-tools">
      <h2><ChartSpline />App metrics <small>{number(series.length)} series</small></h2>
      <select aria-label="Metric and labels" value={selected()} onChange={e => location.replace(p.view.href({ series: e.currentTarget.value }))}>
        <For each={series}>{([s],i) =>
          <option value={i()}>{s.name} · {label(s.kind)} {Object.entries(s.labels || {}).map(([k,v]) => `${k}=${v}`).join(", ")}</option>
        }</For>
      </select>
    </div>
    <Show when={series[selected()]} keyed>{samples => <Metric samples={samples} />}</Show>
  </Show>
}

export function StructuredLogs(p: { entries: Observation[]; view: View }) {
  const query = createMemo(() => p.view.query.get("logSearch") || "")
  const level = createMemo(() => p.view.query.get("level") || "")
  const field = createMemo(() => p.view.query.get("field") || "")
  const update = (values: Record<string, string>) => location.replace(p.view.href(values))
  const [count, setCount] = createSignal(50)
  const levels = new Set<string>(), fields = new Set<string>()
  const entries = p.entries.map(log => {
    const level = log.level || "info"
    levels.add(level)
    const context = { ...log.labels, ...log.fields }
    const keys = Object.keys(context)
    for (const key of keys) fields.add(key)
    const preview = keys.length ? JSON.stringify(context) : ""
    const text = `${level} ${log.message || ""} ${preview}`.toLowerCase()
    return { log, level, context, preview, text }
  })
  const visible = createMemo(() => {
    const q = query().toLowerCase().trim(), key = field(), severity = level()
    return entries.filter(e => (!severity || e.level === severity) && (!key || Object.hasOwn(e.context, key)) && e.text.includes(q))
  })
  function clear() { update({ logSearch: "", field: "", level: "" }) }
  return <Show when={entries.length} fallback={<p class="missing">No structured logs recorded for this run.</p>}>
    <div class="ia-tools structured-tools" role="group" aria-label="Filter structured logs">
      <h2><SquareTerminal />Structured logs <small role="status">{number(visible().length)} of {number(entries.length)}</small></h2>
      <label class="search"><Search /><input type="search" aria-label="Search structured logs" placeholder="Search messages and fields…"
        value={query()} onInput={e => update({ logSearch: e.currentTarget.value })} /></label>
      <select aria-label="Log level" value={level()} onChange={e => update({ level: e.currentTarget.value })}>
        <option value="">All levels</option>
        <For each={[...levels].sort()}>{s => <option>{s}</option>}</For>
      </select>
      <Show when={fields.size}>
        <select aria-label="Log field" value={field()} onChange={e => update({ field: e.currentTarget.value })}>
          <option value="">All fields</option>
          <For each={[...fields].sort()}>{name => <option>{name}</option>}</For>
        </select>
      </Show>
      <Show when={level() || query() || field()}>
        <button class="link" onClick={clear} title="Clear log filters">Clear filters <X /></button>
      </Show>
    </div>
    <div class="sheet rows structured">
      <For each={visible().slice(0,count())} fallback={<p class="missing">No matching logs. Try another search or clear the filters.</p>}>{entry =>
        <article>
          <time title={dateTime(entry.log.at)}>{stamp(entry.log.at)}</time>
          <small data-level={entry.level.toLowerCase()}>{entry.level}</small>
          <div>
            <code>{entry.log.message}</code>
            <Show when={entry.preview}><details>
              <summary>{entry.preview}</summary>
              <pre>{JSON.stringify(entry.context, null, 2)}</pre>
            </details></Show>
          </div>
          <CopyButton what="log entry" value={JSON.stringify(entry.log)} />
        </article>
      }</For>
      <Show when={visible().length > count()}><button class="more" onClick={() => setCount(n => n + 50)}>
        Show more · {count()} of {visible().length}
      </button></Show>
    </div>
  </Show>
}
