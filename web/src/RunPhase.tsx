import { createMemo, Show } from "solid-js"
import { ArrowRight, Clock3, Radio, Timer } from "@lucide/solid"
import { dateTime, deadline, duration, elapsed, label, runPhase, Status, time, type Detail, type RunState } from "./model"
import type { Destination } from "./Navigation"

// Only show known, run-safe explanations. Never echo scheduler diagnostics.
const reasons = new Map<string, [string, ("Agents" | "Queues")?]>([
  ["queue_paused", ["Queue paused", "Queues"]],
  ["queue_limit", ["Queue run limit", "Queues"]],
  ["run_limit", ["Run parallelism limit", "Queues"]],
  ["concurrency", ["Concurrency limit", "Queues"]],
  ["run_group", ["Run group limit", "Queues"]],
  ["no_agent", ["No matching agent", "Agents"]],
  ["draining", ["Agents draining", "Agents"]],
  ["resources", ["Insufficient resources", "Agents"]],
  ["capacity", ["Agent capacity", "Agents"]],
  ["dispatching", ["Dispatching", "Queues"]],
  ["starting", ["Starting up"]],
  ["orchestration", ["Orchestration"]],
  ["signal", ["Signal"]],
  ["sleep", ["Sleep timer"]],
  ["retry", ["Retry delay"]],
  ["child", ["Child run"]],
])

function activity(run: RunState) {
  if (runPhase(run) === "running" && run.executing) {
    return `${run.executing} executing` + (run.queued ? ` · ${run.queued} queued` : "")
  }
  const reason = run.reason && reasons.get(run.reason)
  if (reason) return reason[0]
  if (run.queued) return `${run.queued} queued ${run.queued === 1 ? "step" : "steps"}`
}

export function runNote(run: RunState) {
  const at = runPhase(run) === "waiting" && run.reason !== "run_group" && deadline(run.wakeAt)
  if (!at) return activity(run)
  if (run.reason === "sleep") return `Sleep until ${time(at)}`
  if (run.reason === "retry") return `Retry at ${time(at)}`
  if (run.reason === "signal") return `Signal due ${time(at)}`
  const note = activity(run)
  return note ? `${note} · ${time(at)}` : `Due ${time(at)}`
}

export function runLabel(run: RunState) {
  const note = runNote(run)
  return label(runPhase(run)) + (note ? ` · ${note}` : "")
}

export function RunBadge(p: { run: RunState }) {
  return <span class="run-badge">
    <Status value={runPhase(p.run)} badge />
    <Show when={runNote(p.run)}>{note => <span>{note()}</span>}</Show>
  </span>
}

export function activityTarget(run: RunState, pages: Destination[]) {
  const name = reasons.get(run.reason || "")?.[1] ?? (run.queued ? "Queues" : undefined)
  return name && pages.find(page => page.name === name)
}

export function RunActivity(p: { run: RunState; pages: Destination[]; signals?: number; now: number }) {
  // A signal can be satisfied while admission is still blocked. Its old
  // deadline and signal count then describe the previous turn.
  const gated = () => p.run.reason === "run_group"
  const at = () => gated() ? undefined : deadline(p.run.wakeAt)
  const overdue = createMemo(() => {
    const wake = at()
    return wake && wake <= p.now
  })
  const since = () => !at() && p.run.phaseSince
  const signal = () => p.run.reason === "signal"
  const pending = () => p.signals && p.signals > 1 ? `Waiting for ${p.signals} signals` : "Waiting for signal"
  const note = createMemo(() => signal() ? pending() : activity(p.run))
  const target = createMemo(() => runPhase(p.run) !== "queued" && activityTarget(p.run, p.pages))
  return <>
    <Show when={note() || since() || target()}>
      <span class="run-activity" role="status">
        <Show when={signal()}><Radio /></Show>
        <Show when={note()}>{text => <strong>{text()}</strong>}</Show>
        <Show when={p.run.reason && !p.run.executing && p.run.queued}>{n =>
          <span>{n()} queued {n() === 1 ? "step" : "steps"}</span>
        }</Show>
        <Show when={since()}>{start => <time title={dateTime(start())}>since {time(start())}</time>}</Show>
        <Show when={target()}>{page =>
          <a class="link" href={"#" + page().path}>{page().name}<ArrowRight /></a>
        }</Show>
      </span>
    </Show>
    <Show when={p.signals && !signal() && !gated()}><span><Radio />{pending()}</span></Show>
    <Show when={at()}>{wake =>
      <span><Clock3 />{overdue() ? "Due since" : "Next deadline"} {dateTime(wake())}</span>
    }</Show>
  </>
}

export function RunTiming(p: { detail: Detail; now: number }) {
  // The anchor, counters and totals describe one detail snapshot. Parallel
  // attempts advance wall time once, with execution taking precedence.
  const executing = () => (p.detail.executing ?? 0) > 0
  function total(us: number | undefined, ticking: boolean) {
    if (us == null) return
    const at = p.detail.timingAt
    return duration(us + (ticking && at != null ? Math.max(0, p.now - at) : 0), ticking)
  }
  return <>
    <Show when={p.detail.startedAt}>
      <span><Timer />Elapsed <strong>{elapsed(p.detail, p.now)}</strong></span>
    </Show>
    <Show when={total(p.detail.queueUs, !executing() && (p.detail.queued ?? 0) > 0)}>{value =>
      <span title="Time with attempts queued and none executing">Queue <strong>{value()}</strong></span>
    }</Show>
    <Show when={total(p.detail.executionUs, executing())}>{value =>
      <span title="Time with at least one attempt executing">Execution <strong>{value()}</strong></span>
    }</Show>
  </>
}
