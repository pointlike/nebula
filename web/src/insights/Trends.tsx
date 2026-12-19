import { For, Show } from "solid-js"
import { ArrowDownRight, ArrowUpRight, CircleCheck, Cpu, History, Layers3, Timer } from "@lucide/solid"
import { duration, size } from "../model"
import { SignalSummary } from "../InsightUI"
import { Metric } from "../cluster/ui"
import { intervalLabel } from "./Filters"
import { RunList } from "./Details"
import { Charts } from "./Charts"
import { Performance } from "./Performance"
import { rate, type Overview, type MetricKey, type Stats, type View, type Window } from "./types"

const measures = {
  runs: { icon: Layers3, title: "Total runs", tone: "violet", read: (s: Stats) => s.count },
  success: { icon: CircleCheck, title: "Success rate", tone: "green", read: rate },
  duration: { icon: Timer, title: "P95 duration", tone: "amber", read: (s: Stats) => s.p95Us },
  execution: { icon: Cpu, title: "Execution time", tone: "blue", read: (s: Stats) => s.executionUs },
} as const

function Delta(p: { metric: MetricKey; current: number | undefined; prior?: number }) {
  const delta = () => {
    if (p.current == null || p.prior == null || !p.prior && p.metric !== "success") return
    const change = p.current - p.prior
    return +(p.metric === "success" ? change : change / p.prior * 100).toFixed(1)
  }
  const tone = (n: number) => p.metric === "runs" || !n ? "neutral" : (p.metric === "success") === (n > 0) ? "green" : "red"
  return <Show when={delta() != null} fallback="No comparison">
    <span class="ix-delta" data-tone={tone(delta()!)}>
      <Show when={delta()} fallback="Unchanged">{n => <>
        <Show when={n() > 0} fallback={<ArrowDownRight />}><ArrowUpRight /></Show>
        {Math.abs(n())}{p.metric === "success" ? " pp" : "%"}
      </>}</Show>
    </span>
    <span class="ix-prior"> vs prior</span>
  </Show>
}

export function Trends(p: View & { report: Overview; metric: MetricKey; zoom: (range: Window) => void }) {
  const totals = () => p.report.totals
  const percent = () => rate(totals())
  const notes = () => ({
    runs: `${totals().failed} failed · ${totals().canceled} canceled`,
    success: `${totals().passed.toLocaleString()} passed`,
    duration: `Median ${duration(totals().p50Us)}`,
    execution: `${duration(totals().queueUs)} total queue`,
  })
  return <Show when={totals().count} fallback={<section class="sheet ix-empty">
    <History /><h2>No completed runs in this interval</h2>
    <p>Try a longer range or include all pipelines. New runs may take a moment to appear.</p>
    <a class="launch-link" href="#@insights">Show the last 7 days</a>
  </section>}>
    <div class="cx-metrics">
      <For each={Object.keys(measures) as MetricKey[]}>{name => {
        const measure = measures[name]
        const value = () => measure.read(totals())
        const text = () => name === "runs" ? totals().count.toLocaleString() :
          name === "success" ? percent() == null ? "—" : `${+percent()!.toFixed(1)}%` : duration(value())
        return <Metric icon={measure.icon} label={measure.title} tone={measure.tone} value={text()}
          active={p.metric === name}
          note={<Show when={p.report.previous?.count ? p.report.previous : undefined} fallback={notes()[name]}>{prior =>
            <Delta metric={name} current={value()} prior={measure.read(prior())} />
          }</Show>}
          onClick={() => location.hash = p.href({ metric: name, inspect: "", perfView: "", perfSort: "", perfPage: "" })} />
      }}</For>
    </div>
    <Charts {...p} />
    <Performance {...p} />
    <h2>Work across all runs</h2>
    <div class="sheet ix-recovery ix-work">
      <div>CPU time<strong>{duration(totals().cpuUs)}</strong></div>
      <div>Peak memory<strong>{size(totals().peakMemoryBytes)}</strong></div>
      <div>Retries<strong>{totals().retries}</strong></div>
      <div>Recoveries<strong>{totals().recoveries}</strong></div>
      <div>Preemptions<strong>{totals().preemptions}</strong></div>
    </div>
    <Show when={totals()} keyed>{stats => <SignalSummary stats={stats} />}</Show>
    <RunList {...p} total={totals().count} rows={p.report.recent} recent />
    <p class="hint ix-legend">Completed runs started {intervalLabel(p.report)}. Success excludes canceled runs.
      Execution and queue totals include parallel attempts.</p>
  </Show>
}
