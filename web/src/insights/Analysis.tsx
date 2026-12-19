import { createMemo, createSignal, For, Show } from "solid-js"
import {
  ArrowUpRight, ChartSpline, GitCompare, Layers3, Route, Search, SquareTerminal, Timer,
} from "@lucide/solid"
import { duration, label, runHref, size, Status } from "../model"
import { number, SignalSummary } from "../InsightUI"
import { AppMetrics, type Observation, StructuredLogs } from "../AppTelemetry"
import { Tabs } from "../Tabs"
import { indexRun, measurement, type Analysis, type ComparisonMetric, type Step } from "./runDetails"
import { createPrevious, createRunRequest, Refresh, RequestStatus } from "./runRequest"
import { createPhase, createRows, PathBar, RunMeta, RunTotals, type RunView } from "./RunUI"
import { RunSearch } from "./RunSearch"
import type { View } from "./types"

const perspectives = ["Timing", "Queue", "Retries", "Resources"] as const
type Perspective = typeof perspectives[number]
type Column = { name: string; value: (s: Step) => string | number; meter?: ComparisonMetric }
const execution: Column = { name: "Execution", value: s => duration(measurement(s, "executionUs")), meter: "executionUs" }
const queue: Column = { name: "Queue", value: s => duration(measurement(s, "queueUs")), meter: "queueUs" }
const attempts: Column = { name: "Attempts", value: s => s.attempts }
const agent = { name: "Agent", value: (s: Step) => s.agent || "—" }
const columns: Record<Perspective, Column[]> = {
  Timing: [execution, queue, attempts, agent],
  Queue: [queue, {
    name: "Queue share", value: s => s.attempts && s.queueUs + s.executionUs
      ? `${+(100 * s.queueUs / (s.queueUs + s.executionUs)).toFixed(1)}%` : "—",
  }, attempts, agent],
  Retries: [attempts, { name: "Retries", value: s => s.retries }, { name: "Recoveries", value: s => s.recoveries ?? 0 },
    { name: "Preemptions", value: s => s.preemptions }],
  Resources: [
    { name: "CPU time", value: s => duration(s.cpuUs), meter: "cpuUs" },
    { name: "Peak memory", value: s => size(s.peakMemoryBytes), meter: "peakMemoryBytes" },
    { name: "Read", value: s => size(s.readBytes) }, { name: "Written", value: s => size(s.writtenBytes) },
    { name: "Throttled", value: s => duration(s.throttledUs) },
  ],
}
const perspectiveNote: Record<Perspective, string> = {
  Timing: "Longest execution first. Execution and queue include all recorded attempts, even when they overlap.",
  Queue: "Longest queue first. Queue share is the fraction of queue plus execution time spent waiting.",
  Retries: "Most retries first. Recoveries repeat an attempt after an unknown outcome. Preemptions interrupt work to free capacity.",
  Resources: "Highest CPU time first. Peak memory is the largest attempt peak. A dash means no measurement.",
}

function StepTable(p: RunView) {
  const { steps, critical } = p.run
  const statuses = [...new Set(steps.map(s => s.status))]
  const mode = createMemo(() => perspectives.find(m => m === p.view.query.get("stepView")) || "Timing")
  const filter = createMemo(() => {
    const s = p.view.query.get("stepStatus")
    return s && (s === "path" || statuses.includes(s)) ? s : ""
  })
  const selected = createMemo(() => p.view.query.get("inspect"))
  const rows = createMemo(() => {
    const status = filter(), view = mode()
    const rank = (s: Step) => {
      switch (view) {
        case "Resources": return s.cpuUs ?? -1
        case "Retries": return s.attempts ? s.retries : -1
        case "Queue": return measurement(s, "queueUs") ?? -1
        default: return measurement(s, "executionUs") ?? -1
      }
    }
    return steps.filter(s => !status || (status === "path" ? critical.has(s.id) : status === s.status))
      .sort((a, b) => rank(b) - rank(a))
  })
  const fields = createMemo(() => columns[mode()].map(c => {
    const key = c.meter
    const max = key ? steps.reduce((n, s) => Math.max(n, s[key] || 0), 0) : 0
    return { ...c, max }
  }))
  const { visible, More } = createRows(rows)
  return <>
    <div class="ia-tools">
      <h2><Layers3 />Steps <small>{number(rows().length)} of {number(steps.length)}</small></h2>
      <div class="ia-switch" role="group" aria-label="Step statistics">
        <For each={perspectives}>{m => <button aria-pressed={mode() === m ? "true" : "false"}
          onClick={() => location.replace(p.view.href({ stepView: m }))}>{m}</button>}</For>
      </div>
      <select aria-label="Filter run steps" value={filter()} onChange={e => location.replace(p.view.href({ stepStatus: e.currentTarget.value }))}>
        <option value="">All steps</option><option value="path">Critical path</option>
        <For each={statuses}>{s => <option value={s}>{label(s)}</option>}</For>
      </select>
    </div>
    <p class="hint ia-note">{perspectiveNote[mode()]}</p>
    <div class="sheet ia-table">
      <table aria-label="Run steps">
        <thead><tr><th>Step</th><For each={fields()}>{col => <th>{col.name}</th>}</For></tr></thead>
        <tbody>
          <For each={visible()}>{s => <tr data-selected={selected() === `invocation:${s.id}` ? "true" : undefined}>
            <th scope="row">
              <a href={p.view.analyze(p.run.id, s.id)}><Status value={s.status} /><span>{s.name}</span></a>
              <div>#{s.id} · {label(s.status)} <Show when={critical.has(s.id)}><span><Route />Critical path</span></Show></div>
            </th>
            <For each={fields()}>{col => {
              const value = col.meter && measurement(s, col.meter)
              return <td data-label={col.name}>
                {col.value(s)}
                <Show when={col.max && value != null}>
                  <span class="cx-meter" data-tone={col.meter === "queueUs" ? "amber" : "violet"}>
                    <i style={{ width: `${100 * (value ?? 0) / col.max}%` }} />
                  </span>
                </Show>
              </td>
            }}</For>
          </tr>}</For>
        </tbody>
      </table>
      <More />
      <Show when={!rows().length}><p class="missing">No steps match this filter.</p></Show>
    </div>
  </>
}

function Performance(p: RunView) {
  const { run } = p
  const slowest: Step[] = []
  let trouble: Step | undefined, blocked = 0, failures = 0
  for (const step of run.steps) {
    if (step.status === "failed") {
      if (!failures) trouble = step
      failures++
    } else if (step.status === "canceled") trouble ??= step
    else if (step.status === "blocked") blocked++
    if (step.timed && (slowest.length < 3 || step.executionUs > slowest[2].executionUs)) {
      slowest.push(step)
      slowest.sort((a, b) => b.executionUs - a.executionUs)
      if (slowest.length > 3) slowest.pop()
    }
  }
  return <Show when={run.steps.length} fallback={<p class="missing">No worker steps recorded.</p>}>
    <Show when={trouble} keyed>{s =>
      <a class="ia-trouble" data-tone={s.status === "failed" ? "red" : "neutral"} href={p.view.analyze(run.id, s.id)}>
        <Status value={s.status} />{failures > 1 ? `First of ${number(failures)} failed steps` : `${label(s.status)} step`} #{s.id}
        <strong>{s.name}</strong>
        <Show when={blocked}> · {number(blocked)} blocked</Show><ArrowUpRight />
      </a>
    }</Show>
    <div class="ia-highlights">
      <section class="sheet">
        <h2><Route />Critical path <Show when={run.path.length}><small>{duration(run.pathTime)}</small></Show></h2>
        <Show when={run.path.length} fallback={<p class="hint">No timed dependency chain recorded.</p>}>
          <p class="hint">Longest chain by execution time, excluding queue and backoff.</p>
          <PathBar {...p} />
        </Show>
      </section>
      <section class="sheet">
        <h2><Timer />Slowest steps</h2>
        <For each={slowest} fallback={<p class="hint">No measured executions.</p>}>{s =>
          <a class="ia-slow" href={p.view.analyze(run.id, s.id)}><Status value={s.status} />
            <span>{s.name}</span><strong>{duration(s.executionUs)}</strong><ArrowUpRight />
          </a>
        }</For>
      </section>
    </div>
    <StepTable {...p} />
  </Show>
}

function RunTabs(p: RunView) {
  const metrics: Observation[] = [], logs: Observation[] = []
  for (const item of p.run.observations || []) (item.kind === "log" ? logs : metrics).push(item)
  const tab = createMemo(() => {
    const value = p.view.query.get("tab")
    return value === "metrics" || value === "logs" ? value : "performance"
  })
  return <Tabs.Root class="ia-tabs" value={tab()}
    onValueChange={e => location.replace(p.view.href({ tab: e.value === "performance" ? "" : e.value }))}>
    <Tabs.List aria-label="Run analysis">
      <Tabs.Trigger value="performance"><Route />Performance</Tabs.Trigger>
      <Tabs.Trigger value="metrics"><ChartSpline />App metrics <small>{number(metrics.length)}</small></Tabs.Trigger>
      <Tabs.Trigger value="logs"><SquareTerminal />Structured logs <small>{number(logs.length)}</small></Tabs.Trigger>
    </Tabs.List>
    <Tabs.Content value="performance"><Performance {...p} /></Tabs.Content>
    <Tabs.Content value="metrics" class="insights"><AppMetrics entries={metrics} view={p.view} /></Tabs.Content>
    <Tabs.Content value="logs" class="insights"><StructuredLogs entries={logs} view={p.view} /></Tabs.Content>
  </Tabs.Root>
}

export function RunAnalysis(p: View & { refreshDetail: () => void }) {
  const [picker, choose] = createSignal(false)
  const id = createMemo(() => p.query.get("id") || "")
  const report = createRunRequest<Analysis>(() => id() && `/api/insights/run?${new URLSearchParams({ id: id() })}`)
  const previous = createPrevious(id)
  const run = createMemo(() => report.data && indexRun(report.data))
  const phase = createPhase(p, run)
  return <div class="ia-run">
    <div class="ia-heading">
      <div>
        <div class="ia-identity">
          <Show when={run()}><Status value={phase()} badge /></Show>
          <strong>{id() || "Choose a run to analyze"}</strong>
          <Show when={id()}>
            <button class="icon" aria-label="Choose run" aria-haspopup="dialog" title="Choose run" onClick={() => choose(true)}><Search /></button>
          </Show>
        </div>
        <Show when={run()} keyed>{r => <RunMeta view={p} run={r} />}</Show>
      </div>
      <div class="ia-actions">
        <Show when={id()} fallback={<button class="launch-link" onClick={() => choose(true)}><Search />Find a run</button>}>
          <a class="launch-link" href={runHref(id())}>View run<ArrowUpRight /></a>
          <Show when={previous.data?.id}>{first =>
            <a class="launch-link" title={`Baseline: ${first()}`} href={p.compare(first(), id())}><GitCompare />Compare with previous success</a>
          }</Show>
          <Refresh request={report} also={() => { previous.refresh(); p.refreshDetail() }} />
        </Show>
      </div>
    </div>
    <RequestStatus request={report} loading="Loading run analysis…" />
    <Show when={run()} keyed>{r => <>
      <RunTotals run={r} />
      <p class="hint ia-definitions">Wall time is elapsed time for a completed run. Execution and queue sum recorded attempts, including parallel work. A dash means unavailable.</p>
      <SignalSummary stats={r} />
      <RequestStatus request={previous} loading="Looking for a previous success…" />
      <Show when={previous.data && !previous.data.id}>
        <p class="hint">No earlier successful run for this pipeline. <a class="link" href={p.compare("", r.id)}>Choose a baseline</a></p>
      </Show>
      <RunTabs view={p} run={r} />
    </>}</Show>
    <Show when={picker()}><RunSearch current={id()} link={next => p.analyze(next)} close={() => choose(false)} /></Show>
  </div>
}
