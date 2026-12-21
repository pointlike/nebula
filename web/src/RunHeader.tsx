import { createMemo, Match, Show, Switch } from "solid-js"
import { ArrowRight, ChevronDown, ClockAlert, CornerDownRight, Play, Radio, Timer } from "@lucide/solid"
import type { Pipeline } from "./catalog"
import { elapsed, label, runPhase, Status } from "./model"
import { HeaderPhase } from "./PageHeader"
import type { PropertyScope } from "./PropertyPanel"
import { RunActions } from "./RunActions"
import type { RunPropertiesProps } from "./RunProperties"
import { RunViews, type RunViewsState } from "./RunViews"
import type { RerunDraft } from "./rerun"
import { activityTarget, runNote } from "./RunPhase"

type Props = RunPropertiesProps & {
  properties: PropertyScope | undefined; toggleProperties: () => void; toggleRun: () => void
  launchable?: Pipeline
  cancel: () => void; canceling: boolean; resume: () => void; resuming: boolean
  rerun?: (draft: RerunDraft) => void; editing: boolean
  error: string; refresh: () => void; views: RunViewsState
}

export function RunHeader(p: Props) {
  const expanded = () => p.properties === "run"
  // Opening Properties shares the rerun slot. Keep an unsubmitted draft intact.
  const unavailable = () => p.editing || !p.detail.status
  // Use one detail snapshot for timing, phase and signals after initial load.
  const state = () => p.detail.status ? p.detail : p.run
  const phase = () => runPhase(state())
  const heading = () => {
    const name = p.run.pipeline || p.run.name
    const path = [p.run.project, name !== p.run.id && name].filter(Boolean).join(" / ")
    return path ? `${path} #${p.run.id}` : `Run ${p.run.id}`
  }
  const totals = () => p.detail.totals
  const warning = createMemo(() => {
    if (!p.live) return
    const f = p.detail.forecast
    if (f?.atRisk) return f.slow ? "Slow · deadline at risk" : "Deadline at risk"
    if (f?.slow) return "Slow · over P90"
  })
  const waiting = () => phase() === "waiting" && state().reason === "signal"
  const logs = () => !p.coordinator || p.detail.canReadLogs
  const target = createMemo(() => phase() === "queued" && activityTarget(state(), p.pages))
  const jump = createMemo(() => {
    if (p.editing) return
    const selected = p.views.value === "Developer" ? p.views.selected : undefined
    const active = totals()?.active
    if (active && active !== selected && p.live && !waiting()) {
      return { id: active, name: phase() === "running" ? "Running step" : "Active step", failed: false }
    }
    if (p.issue && p.issue !== selected) {
      const failed = phase() === "failed"
      return { id: p.issue, name: failed ? "Failed step" : `Inspect #${p.issue}`, failed }
    }
  })
  const note = createMemo(() => {
    if (p.run.canceling) return "Cancel requested"
    if (p.detail.rerun?.only) return "Isolated diagnostic"
    switch (phase()) {
      case "interrupted": return "No recent heartbeat"
      case "passed": return p.issue ? "Handled failure" : undefined
      case "queued": return runNote(state()) || (totals()?.passed ? "Waiting for the next step" : "Waiting to start")
      case "waiting": return waiting() && p.activeStep ? `Awaiting “${p.activeStep.name}”` : runNote(state()) || "Execution paused"
    }
  })
  const failure = createMemo(() => {
    if (phase() !== "failed") return
    const f = p.failed?.failure
    if (f?.exitCode != null) return `Exit code ${f.exitCode}`
    return f && label(f.kind)
  })
  // A run can fail before it creates a step, or without any readable output.
  const showFailure = () => phase() === "failed" && !jump() && (!p.issue || !logs() || !p.run.logCursor) &&
    (p.detail.error || failure())
  const action = () => <Switch>
    <Match when={p.coordinator && p.detail.canResume && p.run.status === "interrupted" && p.detail.status === "interrupted" && totals()?.canResume}>
      <button class="primary" disabled={p.resuming} onClick={p.resume} title="Resume">
        <Play /><span>{p.resuming ? "Resuming…" : "Resume"}</span>
      </button>
    </Match>
    <Match when={waiting() && totals()?.active}>{id =>
      <button class="primary" title="Review signal" onClick={() => p.inspect(id(), false)}><Radio /><span>Review signal</span></button>
    }</Match>
    <Match when={target()}>{page =>
      <a class="primary" href={"#" + page().path} title={`View ${page().name.toLowerCase()}`}>
        <ArrowRight /><span>View {page().name.toLowerCase()}</span>
      </a>
    }</Match>
  </Switch>
  return <section class="summary">
    <h1 class="sr-only">{heading()}</h1>
    <HeaderPhase>
      <button class="run-status" type="button" title="Run properties" aria-label={`${label(phase())} · Run properties`} disabled={unavailable()}
        aria-expanded={expanded() ? "true" : "false"} onClick={p.toggleRun}>
        <Status value={phase()} badge /><ChevronDown />
      </button>
    </HeaderPhase>
    <div class="run-summary">
      <RunViews views={p.views} logs={!!logs()} artifacts={!p.coordinator || !!p.detail.canReadArtifacts} />
      <Show when={note()}>{text => <strong class="run-note" title={text()}>{text()}</strong>}</Show>
      <Show when={warning()}>{text =>
        <button class="run-warning" title={text()} aria-label={text()} disabled={unavailable()}
          aria-expanded={expanded() ? "true" : "false"} onClick={p.toggleRun}>
          <ClockAlert /><span>{text()}</span>
        </button>
      }</Show>
      <Show when={jump()}>{step =>
        <button class="run-jump" title={step().name} aria-label={step().name} data-failed={step().failed}
          onClick={() => p.inspect(step().id, step().failed)}>
          <CornerDownRight /><span>{step().name}</span>
        </button>
      }</Show>
      <Show when={showFailure()}>{message =>
        <button class="run-failure" title={message()} aria-label={p.issue ? "Failure details" : message()}
          disabled={unavailable()} aria-expanded={expanded() ? "true" : "false"} onClick={p.toggleRun}>
          <span>{p.issue ? "Failure details" : message()}</span><ChevronDown />
        </button>
      }</Show>
      <Show when={p.live && totals()?.steps}>{steps =>
        <span class="run-progress" title={`${totals()!.passed} of ${steps()} steps passed`}>
          {totals()!.passed}/{steps()} steps<span class="sr-only"> passed</span>
        </span>
      }</Show>
      <Show when={state().startedAt}>
        <span class="run-duration" title="Elapsed time" data-live={p.live}>
          <Timer /><span class="sr-only">Elapsed </span>{elapsed(state(), state().endedAt || p.now)}
        </span>
      </Show>
    </div>
    <RunActions run={p.run} admin={p.admin} pipe={p.launchable} rerun={p.rerun} editing={p.editing} steps={totals()?.steps}
      expanded={!!p.properties} toggleProperties={unavailable() ? undefined : p.toggleProperties}
      cancel={(!p.coordinator || p.detail.canCancel) && (p.run.status === "waiting" || (p.run.status === "running" && p.run.heartbeat)) ? p.cancel : undefined}
      canceling={p.canceling || !!p.run.canceling} primary={action()} issue={p.issue} />
    <Show when={p.error}><div class="error" role="alert">{p.error} <button class="link" onClick={p.refresh}>Refresh</button></div></Show>
  </section>
}
