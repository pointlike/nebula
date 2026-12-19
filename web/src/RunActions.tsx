import { createUniqueId, onCleanup, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { ArrowRight, ChevronDown, CircleX, Ellipsis, ListChecks, Play, RotateCw, SlidersHorizontal, Square } from "@lucide/solid"
import { href, launch, launchRerun, short, type Pipeline } from "./catalog"
import { createAction, type Run } from "./model"
import type { RerunDraft } from "./rerun"

export function RunActions(p: {
  run: Run; admin: boolean; pipe?: Pipeline; primary: JSX.Element; issue?: number; cancel?: () => void; canceling: boolean
  rerun?: (draft: RerunDraft) => void; editing: boolean; steps?: number
}) {
  const action = createAction()
  const lifetime = new AbortController()
  onCleanup(() => lifetime.abort())
  const options = createUniqueId()
  const recorded = () => short(p.run.revision!)
  const primaryRun = () => p.run.status === "passed" || p.run.status === "canceled" || (p.run.status === "failed" && !p.issue)
  const start = () => <a class={primaryRun() ? "primary" : ""} href={`${href(p.run)}/run`}><Play /> Run pipeline</a>
  return <div class="run-actions">
    <Show when={p.pipe && !p.admin && primaryRun()} fallback={p.primary}>{start()}</Show>
    <Show when={p.cancel || (p.pipe && (p.admin || !primaryRun()))}>
      <button class={p.rerun ? `rerun-toggle ${primaryRun() ? "primary" : "run-details"}` : "run-toggle"}
        popovertarget={options} disabled={action.busy() || p.editing} aria-label={p.rerun ? undefined : "More run options"}
        title="More run options" onClick={action.clearError}>
        <Show when={p.rerun} fallback={<Ellipsis />}><RotateCw />{action.busy() ? "Starting…" : "Rerun"}<ChevronDown /></Show>
      </button>
      <div id={options} popover="auto" class="run-options">
        <Show when={p.cancel}>
          <button class="stop-run" disabled={p.canceling} popovertarget={options} popovertargetaction="hide" onClick={() => p.cancel?.()}>
            <Square />{p.canceling ? "Canceling…" : "Cancel run"}
          </button>
        </Show>
        <Show when={p.pipe && !p.admin && !primaryRun()}>{start()}</Show>
        <Show when={p.rerun}>
          <button popovertarget={options} popovertargetaction="hide"
            onClick={() => action.run(() => launchRerun({ source: p.run.id, mode: "all" }, lifetime.signal))}>
            <RotateCw /><span>Rerun all<span>Start a new attempt on <code>{recorded()}</code> with the same inputs and settings.</span></span>
          </button>
          <button disabled={!p.issue} popovertarget={options} popovertargetaction="hide"
            onClick={() => p.rerun?.({ mode: "failed" })}>
            <CircleX /><span>Rerun failed<span>{p.issue ? "Preview failed steps and their dependents." : "No failed steps."}</span></span>
          </button>
          <button disabled={!p.steps} popovertarget={options} popovertargetaction="hide"
            onClick={() => p.rerun?.({ mode: "selected" })}>
            <ListChecks /><span>Rerun selected<span>Choose steps and preview the impact.</span></span>
          </button>
        </Show>
        <Show when={p.pipe && p.admin}>
          <Show when={p.rerun}><hr /></Show>
          <a href={`${href(p.run)}/run?from=${encodeURIComponent(p.run.id)}`}>
            <SlidersHorizontal /><span>Run with changes<span>Edit inputs or settings from <code>{recorded()}</code>.</span></span>
          </a>
          <button popovertarget={options} popovertargetaction="hide"
            onClick={() => action.run(() => launch(p.run, { from: p.run.id, latest: true }))}>
            <ArrowRight /><span>Run latest<span>Revalidate the same inputs on the current revision, <code>{short(p.pipe!.current)}</code>.</span></span>
          </button>
        </Show>
      </div>
    </Show>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
  </div>
}
