import type { JSX } from "@solidjs/web"
import { createMemo, createSignal, For, Show } from "solid-js"
import {
  Activity, ArrowRight, ChartSpline, ChevronRight, CircleCheck, CircleX, Cpu, FlaskConical, Hourglass,
  Layers3, Lightbulb, Repeat2, Search, ServerOff, ShieldCheck, Workflow,
} from "@lucide/solid"
import { FleetPager, pageSize } from "../FleetPager"
import type { Draft, Metrics, SimulationReport } from "../simulation"
import { duration } from "../timing"
import {
  count, expectations, p95, p95Delta, percent, recommendation, recovery, sensitivity, sweepMetrics, sweepPlot,
  type Comparison, type SweepMetric,
} from "./analysis"
import { value } from "./comparison"
import { stamp } from "./playback"
import { parseUs } from "./time"
import type { SectionName } from "./Editor"
import "./analysis.css"

type Props = {
  report: SimulationReport
  draft: Draft
  inspect: (kind: "agent" | "step", name: string) => void
  tryChange: (change: Comparison) => void
  configure: (section: SectionName) => void
}

function action(row: Comparison) {
  if (row.kind === "step") return `Reducing ${row.target} duration by 20%`
  if (row.kind === "sweep") return `Setting global traffic to ${row.target}×`
  const pool = row.target === "gpu" ? "GPU" : row.target || "unpooled"
  return `Adding one ${pool} agent`
}

function Try(p: { row: Comparison; apply: Props["tryChange"] }) {
  return <button class="sa-try" aria-label={`Try change: ${action(p.row)}`} onClick={() => p.apply(p.row)}>
    Try change <ArrowRight />
  </button>
}

export function Recommendation(p: Props) {
  const best = createMemo(() => recommendation(p.report))
  const fallback = () => {
    const c = p.report.candidate
    if (!c.arrivals) return "No arrivals to compare. Check the workload and traffic settings."
    if (c.unfinished || c.failed || c.indeterminate) return "Compare successful runs first. P95 includes failures and excludes unfinished runs."
    if (!p.report.comparisons?.some(r => r.kind === "pool" || r.kind === "step")) {
      return "Enable sensitivity to test shorter steps and extra agents."
    }
    return "No clear improvement from the tested step and pool changes."
  }
  return <div class="sa-finding"><Lightbulb />
    <Show when={best()} fallback={<>
      <strong>{fallback()}</strong>
      <button class="sa-try" onClick={() => p.configure(p.report.candidate.arrivals ? "Advanced" : "Workload")}>Configure <ArrowRight /></button>
    </>}>{result => <>
      <strong>{action(result().row)} {result().benefit}</strong>
      <Show when={result().before}><span>{result().before} <ArrowRight /> {result().after}</span></Show>
      <Try row={result().row} apply={p.tryChange} />
    </>}</Show>
  </div>
}

// Reports can contain thousands of agents, pipelines and step names. Keep
// the same bounded, searchable window in the tables and the inspector.
export function Pages<T>(p: {
  label: string; rows: T[]; text?: (row: T) => string; children: (rows: T[]) => JSX.Element
}) {
  const [query, search] = createSignal("")
  const rows = createMemo(() => {
    const text = p.text, term = query().trim().toLowerCase()
    return text && term ? p.rows.filter(r => text(r).toLowerCase().includes(term)) : p.rows
  })
  const [start, move] = createSignal(() => { rows(); return 0 })
  return <>
    <Show when={p.rows.length > pageSize}>
      <div class="sa-pages">
        <Show when={p.text}><label class="search"><Search />
          <input type="search" placeholder="Filter…" aria-label={`Filter ${p.label}`}
            onInput={e => search(e.currentTarget.value)} />
        </label></Show>
        <FleetPager count={rows().length} start={start()} move={move} subject={p.label} />
      </div>
    </Show>
    <Show when={rows().length} fallback={<div class="sa-note">{query() ? "No matches." : "No data recorded."}</div>}>
      {p.children(rows().slice(start(), start() + pageSize))}
    </Show>
  </>
}

function Table<T>(p: {
  label: string; columns: string[]; rows: T[]; text?: (row: T) => string; reference?: T; children: (row: T) => JSX.Element[]
}) {
  return <Pages label={p.label} rows={p.rows} text={p.text}>{rows =>
    <table class="sa-table" data-wide={p.columns.length > 5 ? "" : undefined} aria-label={p.label}>
      <thead><tr><For each={p.columns}>{name => <th scope="col">{name}</th>}</For></tr></thead>
      <tbody><For each={p.reference ? [p.reference, ...rows] : rows}>{row => {
        const [name, ...values] = p.children(row)
        return <tr>
          <th scope="row">{name}</th>
          {values.map((cell, i) => <td data-label={p.columns[i + 1]}>{cell}</td>)}
        </tr>
      }}</For></tbody>
    </table>
  }</Pages>
}

function Meter(p: { ratio: number }) {
  return <span aria-hidden="true" class="sa-meter"><i style={{ width: `${100 * p.ratio}%` }} /></span>
}

function Inspect(p: { kind: "step" | "agent"; name: string; inspect: Props["inspect"] }) {
  return <button class="sa-inspect" aria-label={`Inspect ${p.kind} ${p.name}`} onClick={() => p.inspect(p.kind, p.name)}>
    {p.name}<ChevronRight />
  </button>
}

const times = { executionUs: "Execution", queueUs: "Queue", criticalUs: "Critical" }
type Time = keyof typeof times

export function Bottlenecks(p: Props) {
  const c = () => p.report.candidate
  const [rank, setRank] = createSignal<Time>("criticalUs")
  const agents = createMemo(() => [...c().agents ?? []].sort((a, b) => b.utilization - a.utilization))
  const steps = createMemo(() => {
    const field = rank()
    return [...c().steps ?? []].sort((a, b) => b[field] - a[field])
  })
  const waiting = createMemo(() => Object.entries(c().waiting ?? {}).sort((a, b) => b[1] - a[1]))
  const hotspot = createMemo(() => {
    const rows = c().steps
    if (!rows?.length) return
    const field = c().queueUs ? "queueUs" : "criticalUs"
    const step = rows.reduce((a, b) => a[field] >= b[field] ? a : b)
    if (!step[field]) return
    const total = rows.reduce((sum, row) => sum + row[field], 0)
    const kind = field === "queueUs" ? "queue time" : "critical-path execution"
    return { name: step.name, text: `${step.name} accounts for ${percent(step[field] / total)} of ${kind}`, us: step[field] }
  })
  return <div class="sa-report">
    <Show when={hotspot()}>{step =>
      <div class="sa-finding">
        <Lightbulb /><strong>{step().text}</strong><span>{duration(step().us)} total</span>
        <button class="sa-try" onClick={() => p.inspect("step", step().name)}>Inspect step <ArrowRight /></button>
      </div>
    }</Show>
    <div class="sa-pair">
      <section class="sa-card">
        <div class="sa-head"><h2><Cpu />Agent utilization</h2></div>
        <Table label="Agent utilization" rows={agents()} text={a => `${a.id} ${a.pool || "Unpooled"}`}
          columns={["Agent", "Busy time", "Utilization"]}>{a => [
          <><Inspect kind="agent" name={a.id} inspect={p.inspect} />
            <span class="sa-sub">{a.pool || "Unpooled"} · {count(a.attempts)} {a.attempts === 1 ? "attempt" : "attempts"}</span></>,
          duration(a.busyUs), <div class="sa-util"><Meter ratio={a.utilization} /><b>{percent(a.utilization)}</b></div>,
        ]}</Table>
        <div class="sa-note">Utilization is the share of available slot time spent busy while the agent was present. Pools reflect the last recorded assignment.</div>
      </section>
      <section class="sa-card">
        <div class="sa-head"><h2><Layers3 />Step timing</h2>
          <label>Rank by
            <select value={rank()} onChange={e => setRank(e.currentTarget.value as Time)}>
              <option value="criticalUs">Critical path</option><option value="queueUs">Queue</option>
              <option value="executionUs">Execution</option>
            </select>
          </label>
        </div>
        <Table label="Step timing" rows={steps()} text={s => s.name} columns={["Step", "Attempts", ...Object.values(times)]}>{step => [
          <Inspect kind="step" name={step.name} inspect={p.inspect} />, count(step.attempts),
          ...Object.keys(times).map(key => {
            const field = key as Time
            return <>{duration(step[field])}<Show when={rank() === field}>
              <Meter ratio={step[field] / (steps()[0][field] || 1)} />
            </Show></>
          }),
        ]}</Table>
        <div class="sa-note">Totals by step name across pipelines. Critical time counts execution on completed runs’ longest paths.</div>
      </section>
      <section class="sa-card">
        <div class="sa-head"><h2><Hourglass />Waiting reasons</h2><span>{duration(c().queueUs)} total</span></div>
        <Show when={c().queueUs && waiting().length} fallback={<div class="sa-note">No recorded waiting reasons.</div>}>
          <For each={waiting()}>{([reason, us]) =>
            <div class="sa-wait"><b>{reason}</b><span>{duration(us)}</span>{percent(us / c().queueUs)}
              <Meter ratio={us / c().queueUs} />
            </div>
          }</For>
        </Show>
      </section>
      <section class="sa-card">
        <div class="sa-head"><h2><Workflow />Pipelines</h2></div>
        <Table label="Pipelines" rows={c().pipelines ?? []} text={r => r.pipeline}
          columns={["Pipeline", "Completed", "Failed", "Unfinished", "P95"]}>{r => [
          <>{r.pipeline}<Show when={r.arrivals && !r.completed}><span class="sa-stalled">Stalled</span></Show></>,
          `${count(r.completed)} / ${count(r.arrivals)}`, count(r.failed), count(r.arrivals - r.completed), p95(r),
        ]}</Table>
        <div class="sa-note">Completed out of arrivals, including failed and indeterminate runs. P95 excludes unfinished runs.</div>
      </section>
    </div>
  </div>
}

function Risk(p: { row: Metrics }) {
  const text = () => [
    p.row.failed && `${count(p.row.failed)} failed`,
    p.row.indeterminate && `${count(p.row.indeterminate)} indeterminate`,
    p.row.blocked && `${count(p.row.blocked)} blocked`,
    p.row.growingQueue && "Growing queue",
  ].filter(Boolean).join(" · ")
  return <Show when={text()}><span class="sa-risk">{text()}</span></Show>
}

function Delta(p: { candidate: Metrics; row: Comparison }) {
  const value = p95Delta(p.candidate, p.row)
  if (value == null) return "—"
  if (!value) return "0%"
  return <b class={value < 0 ? "sa-good" : "sa-bad"}>{value > 0 ? "+" : "−"}{Math.abs(value)}%</b>
}

function Sweep(p: { rows: Comparison[]; frequency: number; apply: Props["tryChange"] }) {
  const [metric, setMetric] = createSignal<SweepMetric>("p95Us")
  const [picked, pick] = createSignal<string>()
  const selected = createMemo(() => p.rows.find(r => r.target === picked()) ??
    p.rows.find(r => r.unfinished) ?? p.rows.find(r => +r.target > p.frequency) ?? p.rows[0])
  const plot = createMemo(() => sweepPlot(p.rows, metric()))
  const format = (n: number) => metric() === "p95Us" ? duration(n) : count(n)
  const label = (r: Comparison) => `${r.target}× · ${sweepMetrics[metric()]}: ${metric() === "p95Us" ? p95(r) : format(r[metric()])}`
  return <section class="sa-card">
    <div class="sa-head"><h2><ChartSpline />Traffic sweep</h2>
      <div class="sa-switch" role="group" aria-label="Sweep metric">
        <For each={Object.keys(sweepMetrics) as SweepMetric[]}>{key =>
          <button aria-pressed={metric() === key ? "true" : "false"} onClick={() => setMetric(key)}>{sweepMetrics[key]}</button>
        }</For>
      </div>
    </div>
    <div class="sa-note">Each point replaces the global {p.frequency}× multiplier. Pipeline overrides still apply.</div>
    <div class="sa-sweep">
      <div class="sa-graph">
        <div class="sa-ticks" aria-hidden="true"><For each={plot().ticks}>{t => <span>{format(t)}</span>}</For></div>
        <div class="sa-plot">
          <svg aria-hidden="true" viewBox="0 0 100 100" preserveAspectRatio="none">
            <path d="M0,0H100 M0,50H100 M0,100H100" stroke="var(--edge)" />
            <path d={plot().path} stroke="var(--accent)" stroke-width="2.4" />
          </svg>
          <For each={plot().points}>{pt =>
            <button style={{ left: `${pt.x}%` }} onClick={() => pick(pt.row.target)} title={label(pt.row)}
              aria-label={label(pt.row)} aria-pressed={selected() === pt.row ? "true" : "false"}>
              <Show when={pt.y != null} fallback={<b>—</b>}><i style={{ top: `${pt.y}%` }} /></Show>
              <Show when={pt.label}><span>{+Number(pt.row.target).toPrecision(4)}×</span></Show>
            </button>
          }</For>
        </div>
      </div>
      <div class="sa-sample">
        <div>
          <select aria-label="Traffic multiplier" value={selected().target} onChange={e => pick(e.currentTarget.value)}>
            <For each={p.rows}>{r => <option value={r.target}>{r.target}× traffic</option>}</For>
          </select>
          <Show when={+selected().target !== p.frequency} fallback={<b>Candidate</b>}>
            <Try row={selected()} apply={p.apply} />
          </Show>
        </div>
        <dl class="sa-stats" aria-live="polite">
          <div><dt>P95 duration</dt><dd>{p95(selected())}</dd></div>
          <div><dt>Peak backlog</dt><dd>{count(selected().maxBacklog)}</dd></div>
          <div><dt>Unfinished</dt><dd class={selected().unfinished ? "sa-warn" : ""}>{count(selected().unfinished)}</dd></div>
          <div><dt>Completed</dt><dd>{count(selected().completed)} / {count(selected().arrivals)}</dd></div>
          <div><dt>Runs / hour</dt><dd>{count(selected().throughput)}</dd></div>
          <div><dt>Passed</dt><dd>{count(selected().passed)}</dd></div>
        </dl>
        <Risk row={selected()} />
      </div>
    </div>
    <Show when={p.rows.some(r => r.unfinished || r.failed || r.indeterminate)}>
      <div class="sa-note">P95 includes failed and indeterminate runs and excludes unfinished runs. Compare outcomes before comparing duration.</div>
    </Show>
  </section>
}

export function WhatIf(p: Props) {
  const c = () => p.report.candidate
  const rows = (kind: string) => p.report.comparisons?.filter(r => r.kind === kind) ?? []
  const changes = createMemo(() => sensitivity(p.report))
  const sweep = createMemo(() => rows("sweep").filter((r, i, all) => r.target !== all[i - 1]?.target))
  const removals = createMemo(() => rows("removal").sort((a, b) =>
    (b.stalled?.length ?? 0) - (a.stalled?.length ?? 0) || a.passed - b.passed))
  return <div class="sa-report">
    <Show when={changes().length}>
      <section class="sa-card">
        <div class="sa-head"><h2><FlaskConical />Sensitivity</h2><span>One change at a time vs. the candidate</span></div>
        <Table<Metrics | Comparison> label="Sensitivity" rows={changes()} reference={c()} text={r => "kind" in r ? action(r) : ""}
          columns={["Scenario", "P95", "Δ P95", "Peak backlog", "Completed", "Unfinished", ""]}>{r => [
          <>{"kind" in r ? action(r) : <b>Candidate</b>}<span class="sa-sub">{value("throughput", r)}</span><Risk row={r} /></>,
          p95(r), "kind" in r ? <Delta candidate={c()} row={r} /> : "—",
          count(r.maxBacklog), `${count(r.completed)} / ${count(r.arrivals)}`, count(r.unfinished),
          "kind" in r && <Try row={r} apply={p.tryChange} />,
        ]}</Table>
        <Show when={changes().some(row => p95Delta(c(), row) == null)}>
          <div class="sa-note">P95 includes failures and excludes unfinished runs. Deltas require all runs to pass and a nonzero candidate P95.</div>
        </Show>
      </section>
    </Show>
    <Show when={sweep().length}><Sweep rows={sweep()} frequency={p.draft.frequency} apply={p.tryChange} /></Show>
    <Show when={removals().length}>
      <section class="sa-card">
        <div class="sa-head"><h2><ServerOff />Critical agents · N−1</h2><span>Remove one agent at a time</span></div>
        <Table label="Agent removal" rows={removals()} text={r => r.target}
          columns={["Removed agent", "Completed", "Unfinished", "Peak backlog", "P95"]}>{r => [
          <><Inspect kind="agent" name={r.target} inspect={p.inspect} />
            <span class="sa-sub">{value("throughput", r)}</span>
            <Show when={r.stalled?.length}>{n => <span class="sa-stalled">Stalled: {r.stalled?.slice(0, 2).join(", ")}
              {n() > 2 && ` +${count(n() - 2)} more`}</span>}</Show>
            <Risk row={r} /></>,
          `${count(r.completed)} / ${count(r.arrivals)}`, count(r.unfinished), count(r.maxBacklog), p95(r),
        ]}</Table>
        <div class="sa-note">Stalled pipelines have arrivals but no completions. Inspect an agent for the full list. P95 covers completed runs only.</div>
      </section>
    </Show>
    <Show when={!changes().length || !sweep().length || !removals().length}>
      <div class="sa-finding"><FlaskConical /><strong>Configure sensitivity, a traffic sweep or N−1 to compare scenarios.</strong>
        <button class="sa-try" onClick={() => p.configure("Advanced")}>Configure <ArrowRight /></button>
      </div>
    </Show>
  </div>
}

function Recovery(p: Props) {
  const timing = createMemo(() => recovery(p.report, p.draft.faults))
  const width = (us: number) => `${100 * us / p.report.durationUs}%`
  const fault = () => p.draft.faults[0]
  return <section class="sa-card">
    <div class="sa-head"><h2><Activity />Recovery timeline</h2>
      <Show when={timing()}>
        <b class={p.report.candidate.unrecovered ? "sa-warn" : "sa-good"}>
          {p.report.candidate.unrecovered ? "Not recovered · ≥ " : "Total recovery · "}{duration(p.report.candidate.recoveryUs ?? 0)}
        </b>
      </Show>
    </div>
    <Show when={timing()} keyed fallback={<div class="sa-note">
      {p.draft.faults.length ? "No fault recorded in this window." : "No faults configured."}
      <button onClick={() => p.configure("Faults")}>Configure faults</button>
    </div>}>{r => <>
      <div class="sa-track" aria-hidden="true">
        <span>00:00</span>
        <div>
          <i style={{ "margin-left": width(r.start), width: width(r.service) }} />
          <i style={{ width: width(r.workload) }} />
        </div>
        <span>{stamp(p.report.durationUs)}</span>
      </div>
      <dl class="sa-stats sa-phases">
        <div><dt>First fault</dt><dd>{stamp(r.start)}</dd>
          <span>{p.draft.faults.length === 1 ? `${fault().type} · ${fault().target}` : `${p.draft.faults.length} faults configured`}</span>
        </div>
        <div><dt>Service restored</dt><dd>{r.restoredAt == null ? "Not restored" : stamp(r.restoredAt)}</dd>
          <span>{r.restoredAt == null ? "At least " : ""}{duration(r.service)} from first fault</span>
        </div>
        <div><dt>Workload recovered</dt><dd>{r.recoveredAt == null ? "Not recovered" : stamp(r.recoveredAt)}</dd>
          <span>{r.restoredAt == null ? "Awaiting service" :
            `${r.recoveredAt == null ? "At least " : ""}${duration(r.workload)} after restoration`}</span>
        </div>
      </dl>
      <div class="sa-note">Times are elapsed from the start. Service returns when the last fault ends. Workload recovery requires the queue to return to its pre-fault level and all pending receipts to clear.</div>
    </>}</Show>
    <Show when={p.draft.faults.length}>
      <details class="sa-faults">
        <summary>Configured faults · {count(p.draft.faults.length)}</summary>
        <Table label="Configured faults" rows={p.draft.faults} text={f => `${f.type} ${f.target}`}
          columns={["Fault", "Target", "Start", "Duration", "Effect"]}>{f => [
          f.type, `${f.scope}: ${f.target}`, f.at, parseUs(f.duration) ? f.duration : "Until end",
          f.type === "failure" || f.type === "timeout" ? `${count(100 * f.value)}%`
            : f.type === "latency" || f.type === "burst" ? `${f.value}×` : "—",
        ]}</Table>
      </details>
    </Show>
  </section>
}

export function Resilience(p: Props) {
  const checks = createMemo(() => expectations(p.report, p.draft.expectations))
  const repeats = () => (p.report.distribution?.iterations ?? 0) > 1 ? p.report.distribution : undefined
  const c = () => p.report.candidate
  const bound = () => p.report.candidate.unrecovered || p.report.warnings?.some(w => w.includes("recovery times are lower bounds"))
  const later = () => p.report.violations?.some(v => v.startsWith("iteration "))
  return <div class="sa-report">
    <Recovery {...p} />
    <div class="sa-pair sa-resilience">
      <section class="sa-card">
        <div class="sa-head"><h2><ShieldCheck />Candidate expectations</h2>
          <button onClick={() => p.configure("Expectations")}>Configure</button>
        </div>
        <Show when={checks().length} fallback={<div class="sa-note">No expectations set.</div>}>
          <Table label="Candidate expectations" rows={checks()} columns={["Metric", "Expected", "Actual", "Result"]}>{r => [
            r.name, r.expected, r.actual, <Show when={r.violation} fallback={<span class="sa-status sa-good"><CircleCheck />Pass</span>}>
              <span class="sa-status sa-bad" title={r.violation}><CircleX />Fail</span>
            </Show>,
          ]}</Table>
        </Show>
        <Show when={p.report.violations?.length}>{n =>
          <details class="sa-violations" open={later()}>
            <summary>{later() ? "First violation in a later iteration" : `${n()} candidate ${n() === 1 ? "violation" : "violations"}`}</summary>
            <For each={p.report.violations}>{message => <div>{message}</div>}</For>
          </details>
        }</Show>
        <Show when={p.draft.expectations.p95Duration && (c().failed || c().indeterminate || c().unfinished)}>
          <div class="sa-note">P95 checks completed runs, including failures. Set separate limits for unfinished, failed and indeterminate runs.</div>
        </Show>
      </section>
      <section class="sa-card">
        <div class="sa-head"><h2><Repeat2 />{repeats() ? "Repeated runs" : "Run outcomes"}</h2><span>Seed {p.report.seed}</span></div>
        <Show when={repeats()} fallback={<>
          <div class="sa-note">Run multiple iterations to see the distribution.<button onClick={() => p.configure("Advanced")}>Configure iterations</button></div>
          <dl class="sa-stats sa-distribution">
            <div><dt>Passed</dt><dd>{count(c().passed)}</dd></div>
            <div><dt>Failed</dt><dd>{count(c().failed)}</dd></div>
            <div><dt>Unfinished</dt><dd>{count(c().unfinished)}</dd></div>
            <div><dt>Indeterminate</dt><dd>{count(c().indeterminate)}</dd></div>
            <div><dt>Retries</dt><dd>{count(c().retries)}</dd></div>
            <div><dt>Recoveries</dt><dd>{count(c().recoveries)}</dd></div>
            <div><dt>Preemptions</dt><dd>{count(c().preemptions)}</dd></div>
            <div><dt>Wasted time</dt><dd>{duration(c().wastedUs)}</dd></div>
          </dl>
        </>}>{d => <>
          <div class="sa-note">{count(d().iterations)} iterations, starting with the candidate. Later seeds resample eligible historical runs within each pipeline.</div>
          <dl class="sa-stats sa-distribution">
            <div><dt>Pass rate</dt><dd>{checks().length ? percent(d().passRate) : "—"}</dd></div>
            <div><dt>Indeterminate risk</dt><dd>{percent(d().indeterminateRisk)}</dd></div>
            <div><dt>P95 peak backlog</dt><dd>{count(d().p95Backlog)}</dd></div>
            <Show when={p.draft.faults.length}>
              <For each={["p50RecoveryUs", "p95RecoveryUs", "p99RecoveryUs"] as const}>{key =>
                <div><dt>{key.slice(0, 3).toUpperCase()} recovery</dt><dd>{bound() && "≥ "}{duration(d()[key])}</dd></div>
              }</For>
            </Show>
          </dl>
          <div class="sa-note">{checks().length ? "Pass rate counts iterations meeting every expectation." : "Set expectations to measure pass rate."} Indeterminate risk counts iterations with at least one indeterminate run.</div>
          <Show when={bound()}><div class="sa-note sa-warn">Some iterations did not recover. Recovery times are lower bounds.</div></Show>
        </>}</Show>
      </section>
    </div>
  </div>
}
