import { createMemo, createSignal, For, Show } from "solid-js"
import { Tabs } from "./Tabs"
import { Activity, ChartColumn, Cpu, FlaskConical, Gauge, Layers3, Lightbulb, Pencil, ShieldCheck, Timer, TriangleAlert } from "@lucide/solid"
import { duration } from "./model"
import { DataTable, Measures, number } from "./InsightUI"
import { Playback } from "./SimulationPlayback"
import type { Draft, Metrics, Previous, Result, SimulationReport, Workload } from "./simulation"

const percent = (ratio: number) => `${+(ratio * 100).toFixed(2)}%`
const p95 = (m: Metrics) => duration(m.completed ? m.p95Us : undefined)
const change = (a: number, b: number) => a ? `${b > a ? "+" : ""}${percent((b - a) / a)}` : b ? "—" : "0%"

function Baseline(p: { value: string; delta?: string }) {
  return <span class="sim-baseline">Baseline {p.value}
    <Show when={p.delta && p.delta !== "—"}><strong>{p.delta}</strong></Show>
  </span>
}

export function Notices(p: { items: string[] }) {
  return <Show when={p.items.length}>
    <div class="sim-notices"><TriangleAlert />
      <div>
        <p>{p.items[0]}</p>
        <Show when={p.items.length > 1}>
          <details>
            <summary>{number(p.items.length - 1)} more notices</summary>
            <For each={p.items.slice(1, 21)}>{text => <p>{text}</p>}</For>
            <Show when={p.items.length > 21}><p>Showing the first 21 notices.</p></Show>
          </details>
        </Show>
      </div>
    </div>
  </Show>
}

function Bar(p: { value: number; max: number; color?: string }) {
  return <span aria-hidden="true" class="sim-bar"><i style={{
    width: `${100 * p.value / (p.max || 1)}%`, background: `var(--${p.color || "accent"})`,
  }} /></span>
}

const observedMetrics = [
  ["throughput", "Runs / hour"], ["p50Us", "P50 duration"], ["p95Us", "P95 duration"], ["p99Us", "P99 duration"],
  ["arrivals", "Arrivals"], ["completed", "Completed"], ["passed", "Passed"], ["failed", "Failed"],
  ["indeterminate", "Indeterminate"], ["unfinished", "Unfinished"],
] as const
const metrics = [
  ...observedMetrics,
  ["maxBacklog", "Peak backlog"], ["backlog", "Final backlog"], ["blocked", "No placement"],
  ["queueUs", "Total queue"], ["wastedUs", "Time wasted"], ["attempts", "Attempts"],
  ["retries", "Retries"], ["recoveries", "Recoveries"], ["preemptions", "Preemptions"],
] as const
const metricName = (key: string) => metrics.find(([k]) => k === key)?.[1] || key
const format = (key: string, value: number) => key.endsWith("Us") ? duration(value) : number(value)

function Compare(p: { report: SimulationReport; previous: Previous[]; history: Workload }) {
  const { candidate: c, observed, baseline, calibration } = p.report
  const [selected, select] = createSignal(0)
  const prior = () => p.previous[selected()]
  const reference = () => prior()?.metrics || baseline
  const rows = metrics.map(([key, name], i) => {
    const available = (m: Metrics) => !["p50Us", "p95Us", "p99Us"].includes(key) || m.completed > 0
    const display = (m: Metrics) => available(m) ? format(key, m[key]) : "—"
    // Historical outcomes lack scheduler counters such as attempts and queue time.
    const actual = observed && i < observedMetrics.length ? display(observed) : "—"
    const delta = () => available(reference()) && available(c) ? change(reference()[key], c[key]) : "—"
    return { name, actual, display, delta }
  })
  return <>
    <div class="section-tools">
      <h2><ChartColumn />Compare results</h2>
      <Show when={p.previous.length}>
        <label>Compare with
          <select aria-label="Compare candidates" value={selected()} onChange={e => select(Number(e.currentTarget.value))}>
            <option value="-1">Baseline</option>
            <For each={p.previous}>{(item, i) => <option value={i()}>{item.name}</option>}</For>
          </select>
        </label>
      </Show>
    </div>
    <p>Observed values cover {duration(p.history.to - p.history.from)} of history. Baseline replays the candidate window without changes.{" "}
      <Show when={prior()} fallback={!p.previous.length && "Edit and rerun to compare up to five previous candidates."}>
        {other => <>Previous: {other().name} · {duration(other().durationUs)} · seed {other().seed}.</>}
      </Show>
    </p>
    <div class="sim-compare">
      <DataTable label="Simulation comparison" rows={rows} limit={observedMetrics.length}
        columns={["Metric", "Candidate", prior() ? "Previous" : "Baseline", `Δ vs ${prior() ? "previous" : "baseline"}`,
          ...prior() ? ["Baseline"] : [], "Observed"]}>
        {row => <>
          <th scope="row">{row.name}</th>
          <td><strong>{row.display(c)}</strong></td><td>{row.display(reference())}</td><td>{row.delta()}</td>
          <Show when={prior()}><td>{row.display(baseline)}</td></Show>
          <td>{row.actual}</td>
        </>}
      </DataTable>
    </div>
    <h2><Gauge />Calibration</h2>
    <p>Replay error against the original historical window. Relative error is undefined when the observed value is zero.</p>
    <DataTable label="Calibration error" rows={calibration || []} columns={["Metric", "Observed", "Replay", "Error"]}
      empty="No completed historical runs with measurements for calibration.">{row => <>
      <th scope="row">{metricName(row.metric)}</th><td>{format(row.metric, row.actual)}</td><td>{format(row.metric, row.simulated)}</td>
      <td>{row.errorPct == null ? "—" : `${row.errorPct > 0 ? "+" : ""}${+row.errorPct.toFixed(2)}%`}</td>
    </>}</DataTable>
  </>
}

function Bottlenecks(p: { result: Result }) {
  const c = p.result
  const agents = [...c.agents || []].sort((a,b) => b.utilization - a.utilization)
  const waiting = Object.entries(c.waiting || {}).sort((a,b) => b[1] - a[1])
  const [sort, setSort] = createSignal<"criticalUs" | "queueUs" | "executionUs">("criticalUs")
  const steps = createMemo(() => [...c.steps || []].sort((a,b) => b[sort()] - a[sort()]))
  return <>
    <h2><Cpu />Agent saturation</h2>
    <DataTable label="Agent saturation" columns={["Agent", "Pool", "Attempts", "Busy time", "Utilization"]} rows={agents} limit={10}>
      {a => <>
        <td>{a.id}</td><td>{a.pool || "Unpooled"}</td><td>{number(a.attempts)}</td><td>{duration(a.busyUs)}</td>
        <td>{percent(a.utilization)}<Bar value={a.utilization} max={1} /></td>
      </>}
    </DataTable>
    <div class="section-tools">
      <h2><Layers3 />Step bottlenecks</h2>
      <label>Rank by<select onChange={e => setSort(e.currentTarget.value as ReturnType<typeof sort>)}>
        <option value="criticalUs">Critical path</option><option value="queueUs">Queue time</option><option value="executionUs">Execution time</option>
      </select></label>
    </div>
    <p>Time summed across attempts. Critical time counts only work on a simulated critical path.</p>
    <DataTable label="Step bottlenecks" columns={["Step", "Attempts", "Execution", "Queue", "Critical"]} rows={steps()} limit={12}>
      {row => <>
        <td>{row.name}</td><td>{number(row.attempts)}</td>
        <For each={["executionUs", "queueUs", "criticalUs"] as const}>{key =>
          <td>{duration(row[key])}<Show when={sort() === key}><Bar value={row[key]} max={steps()[0][key]} /></Show></td>
        }</For>
      </>}
    </DataTable>
    <Show when={waiting.length}>
      <h2>Why steps waited</h2>
      <DataTable label="Queue reasons" rows={waiting} columns={["Reason", "Total wait"]}>{([reason, us]) => <>
        <td>{reason}</td><td>{duration(us)}<Bar value={us} max={waiting[0][1]} color="blue" /></td>
      </>}</DataTable>
    </Show>
    <h2>Pipeline performance</h2>
    <DataTable label="Pipeline performance" rows={c.pipelines || []} columns={["Pipeline", "Arrivals", "Completed", "Failed", "P95"]}>{row => <>
      <td>{row.pipeline}</td><td>{number(row.arrivals)}</td><td>{number(row.completed)}</td>
      <td>{number(row.failed)}</td><td>{duration(row.completed ? row.p95Us : undefined)}</td>
    </>}</DataTable>
  </>
}

function Studies(p: { report: SimulationReport }) {
  const groups = [
    ["sweep", "Traffic sweep", "Traffic"], ["step", "20% shorter step duration", "Step"],
    ["pool", "One more agent per pool", "Pool"], ["removal", "N−1 · loss of a single agent", "Removed agent"],
  ]
  return <>
    <h2><FlaskConical />What-if analysis</h2>
    <p>Each row changes one input from the candidate. A traffic sweep replaces the global multiplier.</p>
    <For each={groups}>{([kind, title, label]) => {
      const rows = p.report.comparisons?.filter(r => r.kind === kind) || []
      const max = (key: "throughput" | "maxBacklog" | "p95Us") => rows.reduce((m,r) => Math.max(m,r[key]), 0)
      const rate = max("throughput"), peak = max("maxBacklog"), latency = max("p95Us")
      return <Show when={rows.length}>
        <h2>{title}</h2>
        <DataTable label={title} rows={rows} limit={12}
          columns={[label, "Runs / hour", "P95", "Peak backlog", "Unfinished", "Blocked", "Failed", "Indeterminate"]}>
          {r => <>
            <td>{r.target || "Unpooled"}{kind === "sweep" && "×"}
              <Show when={r.stalled?.length}>{count => {
                const [open, setOpen] = createSignal(false)
                return <details onToggle={e => setOpen(e.currentTarget.open)}>
                  <summary>{number(count())} stalled</summary>
                  <Show when={open()}><p class="hint">No completions: {r.stalled?.join(", ")}</p></Show>
                </details>
              }}</Show>
            </td>
            <td>{number(r.throughput)}<Bar value={r.throughput} max={rate} color="green" /></td>
            <td>{p95(r)}<Bar value={r.p95Us} max={latency} /></td>
            <td>{number(r.maxBacklog)} {r.growingQueue && <small>Growing</small>}<Bar value={r.maxBacklog} max={peak} color="blue" /></td>
            <td>{number(r.unfinished)}</td><td>{number(r.blocked)}</td><td>{number(r.failed)}</td><td>{number(r.indeterminate)}</td>
          </>}
        </DataTable>
      </Show>
    }}</For>
  </>
}

function Resilience(p: { report: SimulationReport; draft: Draft }) {
  const c = p.report.candidate
  const outcomes = [
    ["Passed", c.passed, "green"], ["Failed", c.failed, "red"],
    ["Indeterminate", c.indeterminate, "accent"], ["Unfinished", c.unfinished, "line"],
  ] as const
  const checks = Object.values(p.draft.expectations).some(v => v != null)
  return <>
    <h2><ShieldCheck />Run outcomes</h2>
    <div class="sheet">
      <div class="sim-outcomes" aria-hidden="true">
        <For each={outcomes}>{([, count, color]) => <i style={{ flex: count, background: `var(--${color})` }} />}</For>
      </div>
      <div class="trend-key"><For each={outcomes}>{([label, count, color]) =>
        <span><i style={{ background: `var(--${color})` }} />{label} <strong>{number(count)}</strong></span>
      }</For></div>
      <p>Retries: {number(c.retries)} · Recoveries: {number(c.recoveries)} · Preemptions: {number(c.preemptions)} · Time wasted: {duration(c.wastedUs)}</p>
    </div>
    <Show when={p.draft.faults.length}>
      <h2><Activity />Recovery</h2>
      <Measures items={[
        ["Service", duration(c.serviceRecoveryUs)], ["Workload", duration(c.workloadRecoveryUs ?? (c.recoveryUs ? 0 : undefined))],
        ["Total recovery", c.unrecovered ? "Not recovered" : duration(c.recoveryUs), c.unrecovered ? `At least ${duration(c.recoveryUs || 0)}` : "From first fault to baseline queue"],
      ]} />
      <DataTable label="Injected faults" rows={p.draft.faults} columns={["Fault", "Target", "Start", "Duration", "Effect"]}>{f => <>
        <td>{f.type}</td><td>{f.scope}: {f.target}</td><td>{f.at}</td><td>{f.duration || "Until end"}</td>
        <td>{f.type === "failure" || f.type === "timeout" ? percent(f.value) : f.type === "latency" || f.type === "burst" ? `${f.value}×` : "—"}</td>
      </>}</DataTable>
    </Show>
    <Show when={p.report.distribution}>{stats => <>
      <h2><FlaskConical />Seeded iterations <small>{number(stats().iterations)}</small></h2>
      <p>The first iteration is the candidate (seed {p.report.seed}). Later iterations resample recorded runs with successive seeds.</p>
      <Measures items={[
        ["Threshold pass rate", checks ? percent(stats().passRate) : "—", checks ? "All limits met" : "No limits set"],
        ["Indeterminate risk", percent(stats().indeterminateRisk), "At least one run"],
        ["P95 peak backlog", number(stats().p95Backlog)],
      ]} />
      <Show when={p.draft.faults.length}>
        <Measures items={[
          ["P50 recovery", duration(stats().p50RecoveryUs)], ["P95 recovery", duration(stats().p95RecoveryUs)],
          ["P99 recovery", duration(stats().p99RecoveryUs)],
        ]} />
      </Show>
    </>}</Show>
  </>
}

export function SimulationResults(p: {
  report: SimulationReport; draft: Draft; name: string; previous: Previous[]; edit: () => void; history: Workload
}) {
  const r = p.report, c = r.candidate, b = r.baseline
  const warnings = [...new Set([...(r.warnings || []), ...(c.warnings || [])])].filter(s => !p.history.warnings?.includes(s))
  return <>
    <div class="section-tools sim-result-head">
      <div>
        <h2>{p.name}</h2>
        <p><Timer />{duration(r.durationUs)} · {p.draft.frequency}× traffic · seed {r.seed}
          <Show when={p.draft.iterations > 1}> · {number(p.draft.iterations)} iterations</Show>
        </p>
      </div>
      <button class="launch-link" onClick={p.edit}><Pencil />Edit scenario</button>
    </div>
    <Notices items={warnings} />
    <For each={r.violations}>{v => <div role="alert" class="error">{v}</div>}</For>
    <Measures items={[
      ["Runs / hour", number(c.throughput), <Baseline value={number(b.throughput)} delta={change(b.throughput, c.throughput)} />],
      ["P95 duration", p95(c), <Baseline value={p95(b)} delta={b.completed && c.completed ? change(b.p95Us, c.p95Us) : undefined} />],
      ["Peak backlog", number(c.maxBacklog), <>
        <Baseline value={number(b.maxBacklog)} />
        {number(c.backlog)} waiting at end{c.growingQueue ? " · Growing" : ""}
      </>],
      ["Completed", `${number(c.completed)} / ${number(c.arrivals)}`, <>
        <Baseline value={`${number(b.completed)} / ${number(b.arrivals)}`} />
        {number(c.failed)} failed · {number(c.indeterminate)} indeterminate
      </>],
    ]} />
    <Show when={r.findings?.length}>
      <div class="sim-findings"><strong><Lightbulb />Findings</strong><For each={r.findings}>{text => <p>{text}</p>}</For></div>
    </Show>
    <Tabs.Root class="analysis-tabs" defaultValue="overview" unmountOnExit>
      <Tabs.List aria-label="Simulation analysis">
        <Tabs.Trigger value="overview"><Activity />Overview</Tabs.Trigger>
        <Tabs.Trigger value="bottlenecks"><Cpu />Bottlenecks</Tabs.Trigger>
        <Show when={r.comparisons?.length}><Tabs.Trigger value="studies"><FlaskConical />What-if</Tabs.Trigger></Show>
        <Tabs.Trigger value="resilience"><ShieldCheck />Resilience</Tabs.Trigger>
      </Tabs.List>
      <Tabs.Content value="overview">
        <Playback result={c} durationUs={r.durationUs} faults={p.draft.faults} />
        <Compare report={r} previous={p.previous} history={p.history} />
      </Tabs.Content>
      <Tabs.Content value="bottlenecks"><Bottlenecks result={c} /></Tabs.Content>
      <Show when={r.comparisons?.length}><Tabs.Content value="studies"><Studies report={r} /></Tabs.Content></Show>
      <Tabs.Content value="resilience"><Resilience report={r} draft={p.draft} /></Tabs.Content>
    </Tabs.Root>
  </>
}
