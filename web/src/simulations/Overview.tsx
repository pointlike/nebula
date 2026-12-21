import { createMemo, createSignal, For, Show } from "solid-js"
import { Activity, ArrowRight, ChartColumn, CheckCheck, CircleHelp, Gauge, Layers3, Timer, TriangleAlert } from "@lucide/solid"
import { Metric } from "../cluster/ui"
import type { Draft, Workload } from "../simulation"
import { duration } from "../timing"
import { Pages } from "./Analysis"
import { count, p95, percent, type Comparison } from "./analysis"
import { calibrationRows, delta, measures, value, type Measure } from "./comparison"
import { stamp } from "./playback"
import type { History, Run } from "./study"

export type Focus = { kind: "agent" | "step"; name: string } | { kind: "metric"; name: Measure }
type Props = { run: Run; previous?: History; focus?: Focus; open: (target: Focus) => void }

const highlights = [
  ["p95Us", Timer, "violet"], ["maxBacklog", Layers3, "amber"],
  ["completed", CheckCheck, "green"], ["throughput", Gauge, "blue"],
] as const

// Equal totals can hide a change in the mix of pipelines. Keep differences
// descriptive when the window or any traffic setting has changed.
function traffic(d?: Draft) {
  return JSON.stringify([d?.frequency ?? 1, d?.workload ?? [], d?.faults.filter(f => f.type === "burst") ?? []])
}

function comparison(p: Props) {
  const { candidate, baseline, durationUs } = p.run.report
  const metrics = () => p.previous?.metrics ?? baseline
  const same = createMemo(() => (!p.previous || p.previous.durationUs === durationUs) && traffic(p.run.draft) === traffic(p.previous?.draft))
  return { metrics, change: (key: Measure) => delta(key, candidate, metrics(), same()) }
}

export function Highlights(p: Props) {
  const c = p.run.report.candidate
  const ref = comparison(p)
  return <>
    <div class="ix-stats">
      <For each={highlights}>{([name, icon, tone]) => {
        const change = createMemo(() => ref.change(name))
        return <Metric icon={icon} label={measures[name]} value={value(name, c)}
          active={p.focus?.kind === "metric" && p.focus.name === name}
          note={<span class="sw-delta" data-tone={change().tone}>{change().text}</span>}
          tone={name === "completed" && (!c.arrivals || c.passed !== c.arrivals) ? "amber" : tone}
          onClick={() => p.open({ kind: "metric", name })} />
      }}</For>
    </div>
    <Show when={c.unfinished || c.failed || c.indeterminate || !c.arrivals}>
      <div class="sw-caution"><TriangleAlert />
        {c.arrivals ? `${count(c.passed)} passed · ${count(c.failed)} failed · ${count(c.indeterminate)} indeterminate · ${count(c.unfinished)} unfinished. Duration percentiles include all completed runs, even failures.` :
          "No runs arrived in this window. Increase traffic or extend the duration."}
      </div>
    </Show>
  </>
}

export function ComparisonTable(p: Props & { workload: Workload }) {
  const { candidate, observed, warnings } = p.run.report
  const ref = comparison(p)
  const w = p.workload
  const pipelines = w.pipelines ?? []
  const agents = w.agents?.length ?? 0
  const notes = [...new Set([...(warnings ?? []), ...(candidate.warnings ?? []), ...(w.warnings ?? [])])]
  const insights = p.run.report.findings ?? []
  const [more, expand] = createSignal(false)
  const keys = Object.keys(measures) as Measure[]
  return <>
    <section class="sw-section">
      <h3><ChartColumn />Full window comparison</h3>
      <p>{p.previous ? `Comparing with #${p.previous.id} · ${p.previous.draft.name || "Untitled scenario"}, ${duration(p.previous.durationUs)} · seed ${p.previous.draft.seed}.` :
        "Baseline replays the same time window without changes. Candidate includes the simulated changes."}</p>
      <Show when={candidate.growingQueue || candidate.backlog}>
        <p>{count(candidate.backlog)} waiting at the end · {count(candidate.blocked)} without placement{candidate.growingQueue ? " · Growing queue" : ""}</p>
      </Show>
      <div class="sw-grid" role="table" aria-label="Compare results">
        <div role="row"><span role="columnheader">Metric</span><span role="columnheader">{p.previous ? `#${p.previous.id}` : "Baseline"}</span>
          <span role="columnheader">Candidate</span><span role="columnheader">Change</span></div>
        <For each={more() ? keys : keys.slice(0, 8)}>{name => {
          const change = createMemo(() => ref.change(name))
          return <div role="row"><span role="rowheader"><button onClick={() => p.open({ kind: "metric", name })}>{measures[name]}</button></span>
            <span role="cell">{value(name, ref.metrics())}</span><strong role="cell">{value(name, candidate)}</strong>
            <span role="cell" class="sw-delta" data-tone={change().tone}>{change().text}</span></div>
        }}</For>
      </div>
      <button class="sw-more" aria-expanded={more() ? "true" : "false"} onClick={() => expand(!more())}>{more() ? "Show fewer metrics" : "Show all metrics"}</button>
      <Show when={insights.length}>
        <p><strong>Engine findings</strong></p>
        <For each={insights}>{text => <p>{text}</p>}</For>
      </Show>
    </section>
    <details class="sw-section sw-calibration">
      <summary><Show when={notes.length} fallback={<CircleHelp />}><TriangleAlert /></Show>Calibration &amp; model notes
        <small>{observed ? "Observed history" : "No observations"}{notes.length ? ` · ${count(notes.length)} ${notes.length === 1 ? "warning" : "warnings"}` : ""}</small>
      </summary>
      <p>{pipelines.length && pipelines.length <= 3 ? pipelines.join(", ") : `${count(pipelines.length)} pipelines`} · {count(w.runs)} source {w.runs === 1 ? "run" : "runs"} in {duration(w.to - w.from)} · {count(agents)} distinct {agents === 1 ? "agent" : "agents"}</p>
      <Show when={w.changes}><p>Fleet snapshots are replayed throughout the window. Agent counts include machines present for only part of it.</p></Show>
      <Show when={observed} fallback={<p>No measured outcomes available for calibration. Baseline values are simulated.</p>}>
        <p>Observed history and unmodified replay use the original {duration(w.to - w.from)} window. Baseline uses the candidate window ({duration(p.run.report.durationUs)}).</p>
        <div class="sw-grid" role="table" aria-label="Calibration error">
          <div role="row"><span role="columnheader">Metric</span><span role="columnheader">Observed</span>
            <span role="columnheader">Replay</span><span role="columnheader">Error</span></div>
          <For each={calibrationRows(p.run.report)}>{r =>
            <div role="row"><span role="cell">{r.name}</span><span role="cell">{r.actual}</span>
              <span role="cell">{r.replay}</span><span role="cell">{r.error}</span></div>
          }</For>
        </div>
        <p>Replay values appear for calibrated metrics only. Relative error is undefined when the observed value is zero.</p>
      </Show>
      <Show when={notes.length}>
        <p><strong>Model warnings</strong></p>
        <Pages label="model warnings" rows={notes}>{rows => <For each={rows}>{text => <p>{text}</p>}</For>}</Pages>
      </Show>
    </details>
  </>
}

export function Investigation(p: Props & { item: Focus; tryChange: (c: Comparison) => void }) {
  const item = p.item
  const { candidate: c, baseline, comparisons } = p.run.report
  const facts: [string, string | number][] = []
  if (item.kind === "metric") {
    const name = item.name
    facts.push(["Baseline", value(name, baseline)], ["Candidate", value(name, c)])
    facts.push(["Arrivals", c.arrivals], ["Successful", c.passed], ["Failed", c.failed], ["Indeterminate", c.indeterminate], ["Unfinished", c.unfinished],
      ["P50 duration", value("p50Us", c)], ["P95 duration", p95(c)], ["P99 duration", value("p99Us", c)],
      ["Final backlog", c.backlog], ["No placement", c.blocked])
  } else if (item.kind === "agent") {
    const a = c.agents?.find(a => a.id === item.name)
    if (a) facts.push(["Last pool", a.pool || "Unpooled"], ["Attempts", a.attempts], ["Busy time", duration(a.busyUs)], ["Utilization", percent(a.utilization)])
  } else {
    const s = c.steps?.find(s => s.name === item.name)
    if (s) facts.push(["Attempts", s.attempts], ["Execution", duration(s.executionUs)], ["Queue time", duration(s.queueUs)], ["Critical path", duration(s.criticalUs)])
  }
  const events = item.kind === "metric" ? [] : c.trace?.filter(e => e[item.kind] === item.name) ?? []
  const last = c.trace?.at(-1)
  const experiment = item.kind !== "metric" && comparisons?.find(row => row.kind === (item.kind === "step" ? "step" : "removal") && row.target === item.name)
  return <div class="sw-inspection">
    <strong>Candidate #{p.run.id} · {item.kind === "metric" ? "Result breakdown" : item.kind === "step" ? "Step" : "Agent"}</strong>
    <dl>
      {item.kind === "metric" && <Show when={p.previous}>{prev =>
        <div><dt>Candidate #{prev().id}</dt><dd>{value(item.name, prev().metrics)}</dd></div>
      }</Show>}
      <For each={facts}>{([label, v]) => <div><dt>{label}</dt><dd>{typeof v === "number" ? count(v) : v}</dd></div>}</For>
    </dl>
    <Show when={item.kind === "metric"}>
      <p>Throughput counts all terminal outcomes per hour. Duration percentiles exclude unfinished runs. Backlog counts waiting attempts.</p>
      <h3>By pipeline</h3>
      <Pages label="pipelines" rows={c.pipelines ?? []} text={r => r.pipeline}>{rows =>
        <For each={rows}>{row => <p><strong>{row.pipeline}</strong> · {count(row.completed)}/{count(row.arrivals)} completed · {count(row.failed)} failed · {count(row.arrivals - row.completed)} unfinished · P95 {p95(row)}</p>}</For>
      }</Pages>
      <h3>Step queue time</h3>
      <Pages label="steps" rows={c.steps ?? []} text={s => s.name}>{rows =>
        <For each={rows}>{s => <button class="sw-related" onClick={() => p.open({ kind: "step", name: s.name })}>{s.name}<span>{duration(s.queueUs)}</span><ArrowRight /></button>}</For>
      }</Pages>
    </Show>
    <Show when={item.kind === "step" && (c.pipelines?.length ?? 0) > 1}><p>Totals include every pipeline using this step name.</p></Show>
    <Show when={experiment}>{test => <>
      <h3>{item.kind === "agent" ? "Without this agent" : "20% shorter step duration"}</h3>
      <p>{value("completed", test())} completed · {count(test().failed)} failed · {count(test().indeterminate)} indeterminate · {count(test().unfinished)} unfinished · P95 {p95(test())}</p>
      <Show when={item.kind === "step"}><button class="sw-more" onClick={() => p.tryChange(test())}>Try change <ArrowRight /></button></Show>
      <Show when={test().stalled?.length}>
        <h3>Stalled pipelines</h3>
        <Pages label="stalled pipelines" rows={test().stalled ?? []} text={name => name}>{rows =>
          <For each={rows}>{name => <p>{name}</p>}</For>
        }</Pages>
      </Show>
    </>}</Show>
    <Show when={item.kind !== "metric"}>
      <h3><Activity /> Trace · {count(events.length)} {events.length === 1 ? "event" : "events"}</h3>
      <Show when={c.truncated}><p>Partial trace{last ? ` through ${stamp(last.atUs)} elapsed` : ""}.</p></Show>
      <Pages label="trace events" rows={events} text={e => `${e.type} ${e.pipeline ?? ""} ${e.run ?? ""} ${e.step ?? ""} ${e.agent ?? ""} ${e.detail ?? ""}`}>{rows =>
        <For each={rows}>{e => {
          const other = item.kind === "step" ? "agent" : "step"
          return <div class="sw-event">
            <time title={e.atUs + " µs elapsed"}>{stamp(e.atUs)}</time><div>
              <strong>{e.type} {e.detail}</strong><br />{e.run && `#${e.run} · ${e.pipeline} `}
              <Show when={e[other]}>{v => <button class="sw-more" onClick={() => p.open({ kind: other, name: v() })}>{v()}</button>}</Show>
            </div>
          </div>
        }}</For>
      }</Pages>
    </Show>
  </div>
}
