import { createSignal, For, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { CircleCheck, Clock3, Database, History, Layers3, Timer, X, Zap } from "@lucide/solid"
import { duration, size } from "../model"
import type { Identity } from "../catalog"
import { SignalSummary } from "../InsightUI"
import { intervalLabel } from "./Filters"
import { Charts, OverviewTrend } from "./Charts"
import { OverviewFindings, Evidence } from "./OverviewFeed"
import { change, display, measures } from "./overviewData"
import { Performance } from "./Performance"
import { perspective, perspectives, tableOrder } from "./performance"
import type { Overview, MetricKey, View, Window } from "./types"
import "./overview.css"

const health = [
  ["runs", Layers3], ["success", CircleCheck], ["firstPass", Zap],
  ["duration", Timer], ["queue", Clock3], ["cache", Database],
] as const

type Props = View & {
  report: Overview; metric: MetricKey; zoom: (range: Window) => void; performance: boolean
  showTrend: (href: string, rescope: boolean) => void
  pinned?: number; breakdown?: Overview; children: JSX.Element
}

function Work(p: { report: Overview }) {
  const totals = () => p.report.totals
  return <details class="io-extra">
    <summary>Work across all runs</summary>
    <div class="sheet ix-recovery ix-work">
      <div>Execution<strong>{duration(totals().executionUs)}</strong></div>
      <div>Total queue<strong>{duration(totals().queueUs)}</strong></div>
      <div>CPU time<strong>{duration(totals().cpuUs)}</strong></div>
      <div>Peak memory<strong>{size(totals().peakMemoryBytes)}</strong></div>
      <div>Retries<strong>{totals().retries.toLocaleString()}</strong></div>
      <div>Retry time<strong>{duration(totals().retryTimeUs)}</strong></div>
      <div>Recoveries<strong>{totals().recoveries.toLocaleString()}</strong></div>
      <div>Preemptions<strong>{totals().preemptions.toLocaleString()}</strong></div>
    </div>
    <Show when={totals()} keyed>{stats => <SignalSummary stats={stats} />}</Show>
    <p class="hint">Completed runs started {intervalLabel(p.report)}. Success excludes canceled runs.
      Execution and queue totals include parallel attempts. P95 queue measures queue-only wall time.</p>
  </details>
}

export function Trends(p: Props) {
  const [expanded, expand] = createSignal<boolean>()
  const charts = () => expanded() ?? (p.query.has("leftPlot") || p.query.has("rightPlot"))
  const bucket = () => p.pinned == null ? undefined : p.report.series[p.pinned]
  const current = () => bucket() ?? p.report.totals
  const previous = () => p.pinned == null ? p.report.previous : p.report.previousSeries?.[p.pinned]
  // Empty pins reuse the main report to avoid a second request. Never show
  // full-window evidence as if it belonged to the selected interval.
  const breakdown = () => current().count && p.breakdown?.totals.count ? p.breakdown : undefined
  function metricHref(metric: MetricKey, pipe?: Identity) {
    const perfView = perspective(null, metric)
    return p.href({
      metric, leftPlot: "", rightPlot: "", inspect: "", perfPage: "", perfField: "", perfExtra: "",
      perfView: p.performance ? perfView : "",
      perfSort: p.performance ? tableOrder(null, perspectives[perfView], perfView, metric) : "",
      ...(pipe && { project: pipe.project, pipeline: pipe.pipeline }),
    })
  }
  function focusTrend(metric: MetricKey, pipe?: Identity) {
    p.showTrend(metricHref(metric, pipe), !!pipe)
  }
  function title(key: MetricKey) {
    const s = current()
    const note = key === "runs" ? `${s.failed.toLocaleString()} failed · ${s.canceled.toLocaleString()} canceled`
      : key === "success" ? `${s.passed.toLocaleString()} of ${(s.passed + s.failed).toLocaleString()} passed`
      : key === "duration" ? `Median ${duration(s.p50Us)}` : key === "queue" ? "Queue-only wall time" : ""
    return [p.performance ? "Sort performance" : "View trend", note, previous() && `Previous: ${display(key, previous())}`].filter(Boolean).join(" · ")
  }
  return <Show when={p.report.totals.count} fallback={<section class="sheet ix-empty">
    <History /><h2>No completed runs in this interval</h2>
    <p>Try a longer range or include all pipelines. New runs may take a moment to appear.</p>
    <a class="launch-link" href={p.href({ range: "7d", from: "", to: "", project: "", pipeline: "" })}>Show all runs from the last 7 days</a>
  </section>}>
    <div class="io-health" role="group" aria-label={`Health metrics. Select a metric to ${p.performance ? "sort performance" : "view its trend"}.`}>
      <For each={health}>{([key, Icon]) =>
        <button type="button" aria-pressed={p.metric === key ? "true" : "false"} title={title(key)}
          onClick={() => p.performance ? location.hash = metricHref(key) : focusTrend(key)}>
          <span><Icon />{measures[key].title}</span>
          <strong>{display(key, current())}</strong>
          <Show when={change(key, current(), previous())}>{delta =>
            <span class="io-delta" style={{ color: `var(--${delta().tone})` }}>
              <span class="sr-only">Change from previous period:</span>{delta().text}
            </span>
          }</Show>
        </button>
      }</For>
    </div>
    <Show when={bucket()}>{at =>
      <div class="ix-caption io-pin">
        <span role="status">{intervalLabel(at())} · {at().count.toLocaleString()} {at().count === 1 ? "run" : "runs"}</span>
        <a class="link" href={p.href({ inspect: `bucket:${p.pinned}` })}>Inspect interval</a>
        <button type="button" class="link" onClick={() => p.zoom(at())}>Zoom to interval</button>
        <a class="link" href={p.href({ interval: "" })}>Clear interval <X /></a>
      </div>
    }</Show>
    {p.children}
    <Show when={p.performance} fallback={<>
      <div class="io-layout">
        <Show when={breakdown()} fallback={<div><Show when={p.breakdown}><p class="io-empty">No completed runs in this interval.</p></Show></div>}>
          {data => <OverviewFindings {...p} report={data()} focusTrend={focusTrend} />}
        </Show>
        <div class="io-context">
          <section class="io-trend" tabindex={-1} aria-label={`${measures[p.metric].title} trend`}>
            <OverviewTrend {...p} choose={key => location.hash = metricHref(key)} />
          </section>
          <Show when={breakdown()}>{data => <Evidence {...p} report={data()} />}</Show>
        </div>
      </div>
      <details class="io-extra" open={charts()} onToggle={e => expand(e.currentTarget.open)}>
        <summary>More charts</summary>
        <Show when={charts()}><Charts {...p} /></Show>
      </details>
      <Work report={p.report} />
    </>}>
      <Show when={breakdown()} fallback={<Show when={p.breakdown}><p class="io-empty">No completed runs in this interval.</p></Show>}>
        {data => <Performance {...p} report={data()} />}
      </Show>
    </Show>
  </Show>
}
