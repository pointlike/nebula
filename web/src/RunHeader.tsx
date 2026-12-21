import { createMemo, createSignal, Match, Show, Switch } from "solid-js"
import {
  ArrowRight, ChartSpline, Clock3, CornerLeftUp, GitCommitHorizontal, History, Play, Radio, ScanSearch, SquareTerminal, Timer, Zap,
} from "@lucide/solid"
import { href, short, type Pipeline } from "./catalog"
import { analysisHref } from "./insightRoutes"
import { dateTime, elapsed, label, recoveryCount, runHref, runPhase, RunSource, RunStart, Status, type Detail, type Run, type Step } from "./model"
import type { Destination } from "./Navigation"
import { RunActions } from "./RunActions"
import { RunConfiguration } from "./LaunchConfiguration"
import { RunAttempts } from "./RunAttempts"
import type { RerunDraft } from "./rerun"
import { activityTarget, RunActivity, RunTiming } from "./RunPhase"
import { ForecastBasis, ForecastLine } from "./RunEstimate"

type Props = {
  run: Run; detail: Detail; now: number; live: boolean; pages: Destination[]; coordinator?: boolean; admin: boolean
  pipeline?: Pipeline; launchable?: Pipeline; parent?: { id: string; name?: string; invocation?: number }
  recovery?: Step; issue?: number; failed?: Step; activeStep?: Step; canSignal: boolean
  inspect: (id: number, logs: boolean) => void; logs: () => void
  cancel: () => void; canceling: boolean; resume: () => void; resuming: boolean
  rerun?: (draft: RerunDraft) => void; editing: boolean
  error: string; refresh: () => void
}

export function RunHeader(p: Props) {
  const [expanded, expand] = createSignal(false)
  // Use one detail snapshot for timing, phase and signals after initial load.
  const state = () => p.detail.status ? p.detail : p.run
  const phase = () => runPhase(state())
  const heading = () => {
    const name = p.run.pipeline || p.run.name
    const path = [p.run.project, name !== p.run.id && name].filter(Boolean).join(" / ")
    return path ? `${path} #${p.run.id}` : `Run ${p.run.id}`
  }
  const totals = () => p.detail.totals
  const waiting = () => phase() === "waiting" && state().reason === "signal"
  const logs = () => !p.coordinator || p.detail.canReadLogs
  const target = createMemo(() => phase() === "queued" && activityTarget(state(), p.pages))
  const summary = createMemo(() => {
    if (p.run.canceling) return "Cancel requested"
    switch (phase()) {
      case "failed": {
        if (!p.issue) return p.run.version ? "Pipeline failed" : "Launch failed"
        return `${p.failed?.name || `Step #${p.issue}`} failed`
      }
      case "interrupted": return "No recent heartbeat"
      case "passed": return p.issue ? "Completed with a handled failure" : undefined
      case "queued": return totals()?.passed ? "Waiting for the next step" : "Waiting to start"
      case "waiting": return waiting() && p.activeStep ? `Awaiting “${p.activeStep.name}”` : "Execution paused"
    }
  })
  const failure = createMemo(() => {
    if (phase() !== "failed") return
    const f = p.failed?.failure
    if (f?.exitCode != null) return `Exit code ${f.exitCode}`
    return f ? label(f.kind) : p.detail.error
  })
  const inspectLabel = () => phase() === "failed" ? "Inspect failure" : "Inspect issue"
  const action = () => <Switch>
    <Match when={p.coordinator && p.detail.canResume && p.run.status === "interrupted" && p.detail.status === "interrupted" && totals()?.canResume}>
      <button class="primary" disabled={p.resuming} onClick={p.resume} title="Resume">
        <Play /><span>{p.resuming ? "Resuming…" : "Resume"}</span>
      </button>
    </Match>
    <Match when={p.issue && (phase() === "failed" || phase() === "interrupted")}>
      <button class="primary" title={inspectLabel()} onClick={() => p.inspect(p.issue!, phase() === "failed")}>
        <ScanSearch /><span>{inspectLabel()}</span>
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
    <Match when={phase() === "running" && logs()}>
      <button class="primary" title="View logs" onClick={p.logs}><SquareTerminal /><span>View logs</span></button>
    </Match>
  </Switch>
  return <section class="summary">
    <h1 class="sr-only">{heading()}</h1>
    <div class="run-summary run-reason">
      <Status value={phase()} badge />
      <Show when={summary()}>{text => <strong title={text()}>{text()}</strong>}</Show>
      <Show when={failure()}>{message => <span class="run-message" title={p.detail.error}>{message()}</span>}</Show>
      <Show when={phase() === "interrupted" && totals()?.unknown}>{n =>
        <span>{n()} {n() === 1 ? "step with an unknown outcome" : "steps with unknown outcomes"}</span>
      }</Show>
      <Show when={state().reason || state().executing || state().queued || state().wakeAt} fallback={
        <Show when={totals()}>{t =>
          <span>{t().passed} of {t().steps} {t().steps === 1 ? "step" : "steps"} passed</span>
        }</Show>
      }>
        <RunActivity run={state()} pages={p.pages} signals={totals()?.waiting} now={p.now} />
      </Show>
      <Show when={p.issue && phase() !== "failed"}><button class="link" onClick={() => p.inspect(p.issue!, false)}>Inspect #{p.issue}</button></Show>
      <Show when={p.run.version && p.detail.status}>
        <RunAttempts run={p.run} rerun={p.detail.rerun} />
      </Show>
      <Show when={expanded()} fallback={
        <Show when={p.detail.startedAt}>
          <span title="Elapsed time"><Timer /><span class="sr-only">Elapsed </span>{elapsed(p.detail, p.now)}</span>
        </Show>
      }>
        <RunTiming detail={p.detail} now={p.now} />
      </Show>
      <Show when={p.run.startedAt}><span><Clock3 /><RunStart at={p.run.startedAt} now={p.now} /></span></Show>
      <Show when={p.run.source}><span><RunSource source={p.run.source} /></span></Show>
      <Show when={p.run.revision}>{revision =>
        <a title={revision()} href={p.pipeline ? href(p.pipeline) + "/revisions" : undefined}><GitCommitHorizontal /><code>{short(revision())}</code></a>
      }</Show>
      <Show when={p.live}><ForecastLine run={p.detail} now={p.now} /></Show>
    </div>
    <RunActions run={p.run} admin={p.admin} pipe={p.launchable} rerun={p.rerun} editing={p.editing} steps={totals()?.steps}
      expanded={expanded()} toggleDetails={() => expand(!expanded())}
      cancel={(!p.coordinator || p.detail.canCancel) && (p.run.status === "waiting" || (p.run.status === "running" && p.run.heartbeat)) ? p.cancel : undefined}
      canceling={p.canceling || !!p.run.canceling} primary={action()} issue={p.issue} />
    <Show when={p.error}><div class="error" role="alert">{p.error} <button class="link" onClick={p.refresh}>Refresh</button></div></Show>
    <Show when={expanded()}>
      <div class="run-meta">
        <Show when={p.run.project}><span>Project <strong>{p.run.project}</strong></span></Show>
        <span>Run ID <code>{p.run.id}</code></span>
        <Show when={p.live && p.detail.forecast}>{f => <ForecastBasis estimate={f()} reason={f().reason} />}</Show>
        <Show when={p.run.startedAt}>{at => <span>Started <strong>{dateTime(at())}</strong></span>}</Show>
        <Show when={p.parent}>{parent =>
          <a class="link" href={runHref(parent().id, parent().invocation)} title={parent().id}>
            <CornerLeftUp />Parent run {parent().name || parent().id}
          </a>
        }</Show>
        <Show when={totals()?.cached}>{n => <span><Zap />{n()} cached</span>}</Show>
        <Show when={totals()?.recoveries}>{n =>
          <Show when={p.recovery} fallback={<span><History />{recoveryCount(n())} scheduled</span>}>{step =>
            <button class="link" onClick={() => p.inspect(step().id, false)}><History />{recoveryCount(n())} scheduled</button>
          }</Show>
        }</Show>
        <Show when={!p.coordinator || p.admin}><a class="link" href={analysisHref(p.run.id)}><ChartSpline />Run analysis</a></Show>
        <Show when={p.coordinator && p.detail.status}>
          <Show when={p.detail.actor}><span>Actor <strong>{p.detail.actor}</strong></span></Show>
          <Show when={p.detail.origin}>{origin =>
            <Show when={origin().startsWith("trigger:") && p.pages.some(page => page.path === "@triggers")}
              fallback={<span>Origin <strong>{origin()}</strong></span>}>
              <a class="link" href={"#@triggers/activity?inspect=delivery:" + encodeURIComponent(origin().slice(8))}>
                Delivery {origin().slice(8)}
              </a>
            </Show>
          }</Show>
          <Show when={p.detail.runAs}><span>Run as <strong>{p.detail.runAs}</strong></span></Show>
          <a class="link" href="#@access">Access: {["view", logs() && "logs", p.detail.canReadPreviews && "previews", p.detail.canReadArtifacts && "artifacts",
            p.detail.canCancel && "cancel", p.detail.canResume && "resume", p.canSignal && "signal"].filter(Boolean).join(", ")}</a>
        </Show>
        <Show when={p.detail.error}><p>{p.detail.error}</p></Show>
      </div>
      <Show when={p.coordinator && p.admin && p.detail.status}><RunConfiguration id={p.run.id} /></Show>
    </Show>
  </section>
}
