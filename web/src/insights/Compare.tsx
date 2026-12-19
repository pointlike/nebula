import { createEffect, createMemo, createSignal, For, Show } from "solid-js"
import {
  ArrowLeftRight, ArrowUpRight, Check, ChevronDown, GitCompare, History, Layers3, Route, Search,
} from "@lucide/solid"
import { duration, label, runHref, size, Status } from "../model"
import { number } from "../InsightUI"
import { range, reportURL } from "./report"
import { createPhase, createRows, PathBar, RunMeta, RunTotals } from "./RunUI"
import { RunSearch } from "./RunSearch"
import { createPrevious, createRunRequest, Refresh, RequestStatus } from "./runRequest"
import { differences, indexRun, newestTerminal, wallTime, type ComparisonData, type IndexedRun, type Step } from "./runDetails"
import type { View } from "./types"
import "./compare.css"

type Side = "baseline" | "candidate"

function RunCard(p: { view: View; side: Side; id: string; run?: IndexedRun; choose: () => void }) {
  const title = label(p.side)
  const status = createPhase(p.view, () => p.run)
  return <section class="sheet cmp-card">
    <div class="cmp-label">
      <span data-tone={p.side === "baseline" ? "blue" : "violet"}>{p.side === "baseline" ? "A" : "B"}</span>
      {title}
      <Show when={p.id}>
        <a class="link" href={p.view.analyze(p.id)} aria-label={`Run analysis for ${p.id}`}>Run analysis<ArrowUpRight /></a>
      </Show>
    </div>
    <button class="cmp-picker" aria-haspopup="dialog" onClick={p.choose}
      aria-label={`Choose ${p.side} run` + (p.id ? `, ${p.id}` : "") + (status() ? `, ${label(status())}` : "")}>
      <Show when={p.id} fallback={<><Search />Select or enter a run ID</>}><strong>{p.id}</strong></Show>
      <Show when={p.run}>{run => <>
        <Status value={status()} badge />
        <span>{duration(wallTime(run()))}</span>
      </>}</Show>
      <ChevronDown />
    </button>
    <Show when={p.run} keyed>{run => <>
      <RunMeta view={p.view} run={run} workspace />
      <Show when={run.path.length} fallback={<p class="hint">No timed dependency chain recorded.</p>}>
        <details>
          <summary><Route />Critical path <b>{duration(run.pathTime)}</b><ChevronDown /></summary>
          <PathBar view={p.view} run={run} />
        </details>
      </Show>
    </>}</Show>
    <Show when={p.id && !p.run}><a class="link cmp-workspace" href={runHref(p.id)}>View run <ArrowUpRight /></a></Show>
  </section>
}

type PairView = { view: View; baseline: IndexedRun; candidate: IndexedRun; steps: ComparisonData["steps"] }

function ComparedStep(p: { view: View; run: IndexedRun; side: Side; step?: Step; value: string }) {
  return <td data-label={label(p.side)}>
    <Show when={p.step} keyed fallback="—">{step => {
      const describe = () => `${label(p.side)} #${step.id} ${step.name} · ${label(step.status)} · ${p.value}`
      return <a href={p.view.analyze(p.run.id, step.id)} title={describe()} aria-label={describe()}>
        <Status value={step.status} />{p.value}
      </a>
    }}</Show>
  </td>
}

const metrics = [
  ["executionUs", "Execution"], ["queueUs", "Queue"], ["cpuUs", "CPU time"], ["peakMemoryBytes", "Peak memory"],
] as const
const filters = ["All steps", "Slower", "Faster", "Added", "Removed", "Failed in candidate", "Critical path"]
type Row = ReturnType<typeof differences>["rows"][number]

function StepChange(p: { row: Row; max: number; format: (n?: number) => string }) {
  const row = p.row
  const amount = row.delta == null ? undefined : Math.abs(row.delta)
  let text = "—"
  if (!row.baseline) text = "Added"
  else if (!row.candidate) text = "Removed"
  else if (amount === 0) text = "No change"
  return <>
    <td class="cmp-axis" aria-hidden="true">
      <div>
        <Show when={amount}>{n => <i data-tone={row.tone} style={{ width: `${50 * n() / p.max}%` }} />}</Show>
      </div>
    </td>
    <td class="cmp-change" data-tone={row.tone}>
      <Show when={amount} fallback={
        row.baseline && row.candidate ? text : <small data-tone={row.candidate ? "blue" : "neutral"}>{text}</small>
      }>{n => <>
        <b>{row.sign}{p.format(n())}</b> <Show when={row.relative}><span>{row.relative}</span></Show>
      </>}</Show>
    </td>
  </>
}

function StepDifferences(p: PairView) {
  const metric = createMemo(() => metrics.find(([id]) => id === p.view.query.get("cmpMetric"))?.[0] || metrics[0][0])
  const filter = createMemo(() => filters.find(name => name === p.view.query.get("cmpFilter")) || filters[0])
  const select = (cmpFilter: string) => location.replace(p.view.href({ cmpFilter }))
  const diff = createMemo(() => differences(p.steps, p.baseline, p.candidate, metric()))
  const format = (n?: number) => metric() === "peakMemoryBytes" ? size(n) : duration(n)
  function direction(s: string) {
    if (metric() === "queueUs" || metric() === "executionUs") return s
    return s === "Slower" ? "More" : s === "Faster" ? "Less" : s
  }
  const filtered = createMemo(() => {
    const { rows } = diff()
    switch (filter()) {
      case "Slower": return rows.filter(r => r.delta != null && r.delta > 0)
      case "Faster": return rows.filter(r => r.delta != null && r.delta < 0)
      case "Added": return rows.filter(r => !r.baseline)
      case "Removed": return rows.filter(r => !r.candidate)
      case "Failed in candidate": return rows.filter(r => r.candidate?.status === "failed")
      case "Critical path": return rows.filter(r => r.path)
      default: return rows
    }
  })
  const { visible, More } = createRows(filtered)
  return <>
    <div class="ia-tools">
      <h2><Layers3 />Step differences <small>{number(filtered().length)} of {number(p.steps.length)}</small></h2>
      <div class="ia-switch" role="group" aria-label="Compare step measurements">
        <For each={metrics}>{([id,name]) =>
          <button aria-pressed={metric() === id ? "true" : "false"}
            onClick={() => location.replace(p.view.href({ cmpMetric: id }))}>{name}</button>
        }</For>
      </div>
      <select aria-label="Filter step differences" value={filter()} onChange={e => select(e.currentTarget.value)}>
        <For each={filters}>{f => <option value={f}>{direction(f)}</option>}</For>
      </select>
    </div>
    <p class="hint ia-note">Matched by qualified name and occurrence. Select a value to inspect the step. A dash means no measurement.</p>
    <div class="sheet ia-table cmp-diff">
      <table aria-label="Step differences">
        <thead><tr>
          <th>Step</th><th>Baseline</th><th>Candidate</th>
          <th><div class="cmp-scale"><span>{direction("Faster")}</span><b>0</b><span>{direction("Slower")}</span></div></th>
          <th>Change</th>
        </tr></thead>
        <tbody>
          <For each={visible()}>{row =>
            <tr>
              <th scope="row">
                <a href={row.candidate ? p.view.analyze(p.candidate.id, row.candidate.id) : p.view.analyze(p.baseline.id, row.baseline?.id)}>
                  <span>{row.name}</span>
                  <Show when={row.occurrence > 1}><small title="Occurrence">#{row.occurrence}</small></Show>
                  <Show when={row.path}>{side =>
                    <span class="cmp-critical" title={`Critical path · ${side()}`}><Route aria-label={`Critical path · ${side()}`} /></span>
                  }</Show>
                </a>
              </th>
              <ComparedStep view={p.view} run={p.baseline} side="baseline" step={row.baseline} value={format(row.a)} />
              <ComparedStep view={p.view} run={p.candidate} side="candidate" step={row.candidate} value={format(row.b)} />
              <StepChange row={row} max={diff().max} format={format} />
            </tr>
          }</For>
        </tbody>
      </table>
      <More />
      <Show when={!visible().length}>
        <p class="missing" role="status">
          <Show when={p.steps.length} fallback="Neither run recorded worker steps.">
            No steps match this filter. <button class="link" onClick={() => select(filters[0])}>Show all steps</button>
          </Show>
        </p>
      </Show>
    </div>
  </>
}

// The feed is newest first. Fall back to the scoped summary for an older
// window or a pipeline outside that page, including standalone local runs.
function createCandidate(p: View) {
  const scope = createMemo(() => {
    if (p.query.get("first") || p.query.get("second")) return ""
    const params = new URLSearchParams()
    for (const k of ["project", "pipeline", "from", "to", "range"]) {
      const v = p.query.get(k)
      if (v) params.set(k, v)
    }
    return `?${params}`
  })
  const window = createMemo(() => {
    const params = new URLSearchParams(scope())
    return { ...range(params, Date.now() * 1000), params }
  })
  const recent = createMemo(() => scope() && newestTerminal(p.runs, window().params, window()))
  const summary = createRunRequest<{ recent: { id: string }[] }>(() =>
    scope() && !recent() ? reportURL(window().params, window(), "recent") : "")
  return { summary, id: () => recent() || summary.data?.recent[0]?.id || "" }
}

export function Comparison(p: View) {
  const [picker, choose] = createSignal<Side>()
  const candidate = createCandidate(p)
  const second = createMemo(() => p.query.get("second") || candidate.id())
  const previous = createPrevious(second)
  const first = createMemo(() => p.query.get("first") || previous.data?.id || "")
  const valid = () => !!first() && !!second() && first() !== second()
  // Pin inferred IDs so a shared link, swap or drill-down keeps the same pair.
  createEffect(() => !picker() && second() && (!p.query.get("second") || (first() && !p.query.get("first")))
    ? p.compare(first(), second()) : "", link => { if (link) location.replace(link) })
  const report = createRunRequest<ComparisonData>(() => valid()
    ? `/api/insights/compare?${new URLSearchParams({ first: first(), second: second() })}` : "")
  const pair = createMemo(() => {
    const data = report.data
    if (data) return { baseline: indexRun(data.baseline), candidate: indexRun(data.candidate), steps: data.steps }
  })
  return <div class="cmp-compare">
    <div class="cmp-pair">
      <RunCard view={p} id={first()} run={pair()?.baseline} side="baseline" choose={() => choose("baseline")} />
      <Show when={valid()} fallback={<span />}>
        <a class="cmp-swap" href={p.compare(second(), first())} aria-label="Swap runs" title="Swap runs"><ArrowLeftRight /></a>
      </Show>
      <RunCard view={p} id={second()} run={pair()?.candidate} side="candidate" choose={() => choose("candidate")} />
    </div>
    <div class="ia-tools">
      <h2><GitCompare />Run differences</h2>
      <Show when={previous.data?.id}>{base =>
        <Show when={base() !== first()} fallback={<span class="cmp-previous"><Check />Using previous successful run</span>}>
          <a class="link cmp-previous" title={`Use ${base()} as baseline`}
            href={p.compare(base(), second())}><History />Compare with previous success</a>
        </Show>
      }</Show>
      <Show when={previous.data && !previous.data.id}><span class="hint">No previous success for this pipeline.</span></Show>
      <Show when={second()}><Refresh request={report} also={previous.refresh} /></Show>
    </div>
    <RequestStatus request={candidate.summary} loading="Finding the latest completed run…" />
    <RequestStatus request={previous} loading="Looking for a previous success…" />
    <RequestStatus request={report} loading="Comparing runs…" />
    <Show when={!valid() && !candidate.summary.loading && !previous.loading}>
      <p role="status">{first() && first() === second() ? "Choose two different runs." :
        "Choose a baseline and candidate to compare timing, resource use and individual steps."}</p>
    </Show>
    <Show when={pair()} keyed>{data => <>
      <RunTotals baseline={data.baseline} run={data.candidate} />
      <p class="hint">Change = candidate − baseline. Wall time is elapsed time for a completed run. Execution and queue sum recorded attempts, including parallel work.</p>
      <StepDifferences view={p} {...data} />
    </>}</Show>
    <Show when={picker()} keyed>{side =>
      <RunSearch side={side} current={side === "baseline" ? first() : second()} other={side === "baseline" ? second() : first()}
        link={id => side === "baseline" ? p.compare(id, second()) : p.compare(first(), id)} close={() => choose()} />
    }</Show>
  </div>
}
