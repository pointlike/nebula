import { createMemo, Show } from "solid-js"
import { ClockAlert, Timer } from "@lucide/solid"
import type { Estimate, WorkProgress } from "./forecast"
import { dateTime, deadline, duration, label, time, type Detail, type Step } from "./model"
import { estimateFor, finishTarget, forecastClock, startTarget, throughput, timeLeft, workPercent } from "./runForecast"
import "./runForecast.css"

const sources = new Map([
  ["history", "Historical durations"], ["stage", "Current stage"], ["progress", "Reported throughput"],
  ["timer", "Sleep timer"], ["retry", "Retry delay"], ["child", "Child run"], ["queue", "Queue delay"],
])
const reasons = new Map([
  ["partial", "Only known work is included"], ["signal", "Finish depends on a signal"],
  ["child", "Child finish unknown"], ["blocked", "Waiting for admission"],
  ["queue", "Queue start unknown"], ["insufficient_history", "Not enough history to estimate"],
])

export function ForecastBasis(p: { estimate: Estimate; reason?: string }) {
  const e = () => p.estimate
  return <div class="forecast-basis">
    <strong>Forecast</strong>
    <Show when={sources.get(e().source ?? "")}>{source => <span>{source()}</span>}</Show>
    <Show when={e().confidence}>{c => <span>{label(c())} confidence</span>}</Show>
    <Show when={reasons.get(p.reason ?? "")}>{reason => <span>{reason()}</span>}</Show>
    <span>{e().samples} {e().samples === 1 ? "sample" : "samples"}</span>
    <Show when={e().samples > 0}><span>{e().revisionMatch ? "Same revision" : "Pipeline history"}</span></Show>
    <Show when={e().typicalUs}>{us => <span>Median <strong>{duration(us())}</strong></span>}</Show>
    <Show when={e().p90Us}>{us => <span>P90 <strong>{duration(us())}</strong></span>}</Show>
    <Show when={e().p95Us}>{us => <span>P95 <strong>{duration(us())}</strong></span>}</Show>
  </div>
}

function Work(p: { work: WorkProgress; startedAt?: number; step: boolean }) {
  const amount = () => `${p.work.completed.toLocaleString()} of ${p.work.total.toLocaleString()} ${p.work.unit || "units"}`
  return <Show when={workPercent(p.work)}>{percent =>
    <span class="work-progress" title={`Reported ${dateTime(p.work.at)}`}>
      <progress aria-label={p.step ? "Step progress" : "Run progress"} aria-valuetext={`${amount()} (${percent()})`}
        max={p.work.total} value={p.work.completed} />
      <strong>{percent()}</strong>
      <span>{amount()}</span>
      <Show when={throughput(p.work, p.startedAt)}>{rate => <span>{rate()} avg</span>}</Show>
    </span>
  }</Show>
}

type Props = { run: Detail; node?: Step; now: number }

export function ForecastLine(p: Props) {
  const prediction = () => p.run.forecast
  const estimate = () => estimateFor(p.run, p.node)
  const work = () => p.node ? p.node.progress : p.run.progress
  const started = () => p.node && (p.node.kind !== "pipeline" || p.node.parent) ? p.node.startedAt : p.run.startedAt
  const start = createMemo(() => startTarget(p.run, p.node))
  const finish = createMemo(() => finishTarget(p.run, p.node))
  const due = () => !p.node && deadline(prediction()?.deadline)
  const partial = () => !p.node && prediction()?.reason === "partial"
  return <div class="forecast-line">
    <Show when={start()}>{at =>
      <Show when={at() > p.now}><span>{!p.node && p.run.executing ? "Next step est. start" : "Est. start"} <strong>{forecastClock(at(), prediction()!.at)}</strong></span></Show>
    }</Show>
    <Show when={finish()}>{end => <>
      <strong class="forecast-left"><Timer />{timeLeft(end() - p.now)}</strong>
      <Show when={end() > p.now}>
        <span>{partial() ? "Known work until" : "Est. finish"} <strong>{forecastClock(end(), prediction()!.at)}</strong></span>
        <Show when={!p.node && estimate()?.confidence === "low"}><span>Low confidence</span></Show>
      </Show>
    </>}</Show>
    <Show when={estimate()?.slow}><strong class="forecast-warning">Slow · over P90</strong></Show>
    <Show when={due()}>{at => <span title={`Execution deadline: ${dateTime(at())}`}>Deadline <strong>{time(at())}</strong></span>}</Show>
    <Show when={!p.node && prediction()?.atRisk}>
      <strong class="forecast-warning" title="Expected work may exceed this execution deadline"><ClockAlert />At risk</strong>
    </Show>
    <Show when={work()}>{measurement => <Work work={measurement()} startedAt={started()} step={!!p.node} />}</Show>
    <Show when={p.node && estimate()}>{e => <ForecastBasis estimate={e()} />}</Show>
  </div>
}

// Keep the table's clock subscriptions local to rows with a point estimate.
export function StepEstimate(p: Props & { node: Step }) {
  const finish = createMemo(() => finishTarget(p.run, p.node))
  return <span class="row-forecast">
    <Show when={p.node.kind === "timer" && p.node.status === "waiting" && deadline(p.node.deadline)}>{at =>
      <span title={dateTime(at())}>Due {time(at())}</span>
    }</Show>
    <Show when={finish()}>{end => <span>{timeLeft(end() - p.now)}</span>}</Show>
    <Show when={workPercent(p.node.progress)}>{value => <span>{value()}</span>}</Show>
    <Show when={estimateFor(p.run, p.node)?.slow}><span class="forecast-warning">Slow</span></Show>
  </span>
}
