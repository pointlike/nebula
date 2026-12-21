import { createUniqueId, onCleanup, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { ArrowRight, ChevronDown, CircleX, Ellipsis, ListChecks, PanelRight, Play, RotateCw, SlidersHorizontal, Square } from "@lucide/solid"
import { href, launch, launchRerun, short, type Pipeline } from "./catalog"
import { createAction, type Run } from "./model"
import { HeaderActions } from "./PageHeader"
import type { RerunDraft } from "./rerun"

export function RunActions(p: {
  run: Run; admin: boolean; pipe?: Pipeline; primary: JSX.Element; issue?: number; cancel?: () => void; canceling: boolean
  expanded: boolean; toggleProperties?: () => void
  rerun?: (draft: RerunDraft) => void; editing: boolean; steps?: number
}) {
  const action = createAction()
  const lifetime = new AbortController()
  onCleanup(() => lifetime.abort())
  const options = createUniqueId()
  const recorded = () => short(p.run.revision!)
  const primaryRun = () => p.run.status === "passed" || p.run.status === "canceled" || p.run.status === "failed"
  const hasOptions = () => p.pipe && (p.admin || !primaryRun())
  const start = () => <a class={primaryRun() ? "primary" : ""} href={`${href(p.run)}/run`} title="Run pipeline">
    <Play /><span>Run pipeline</span>
  </a>
  return <>
    <HeaderActions>
      <div class="run-actions">
        <button class="run-details" type="button" aria-label="Properties" title={p.expanded ? "Close properties" : "Open properties"}
          aria-expanded={p.expanded ? "true" : "false"} disabled={!p.toggleProperties} onClick={() => p.toggleProperties?.()}>
          <PanelRight /><span>Properties</span>
        </button>
        <Show when={hasOptions()}>
          <button class={p.rerun ? "rerun-toggle primary" : "run-toggle"}
            popovertarget={options} disabled={action.busy() || p.editing} aria-label={p.rerun ? undefined : "More run options"}
            title="More run options" onClick={action.clearError}>
            <Show when={p.rerun} fallback={<Ellipsis />}>
              <RotateCw /><span>{action.busy() ? "Starting…" : "Rerun"}</span><ChevronDown />
            </Show>
          </button>
        </Show>
        <Show when={p.cancel}>
          <button class="run-cancel" title="Cancel run" aria-label={p.canceling ? "Canceling…" : "Cancel run"} disabled={p.canceling} onClick={() => p.cancel?.()}>
            <Square /><span>{p.canceling ? "Canceling…" : "Cancel"}</span>
          </button>
        </Show>
        <Show when={p.pipe && !p.admin && primaryRun()} fallback={p.primary}>{start()}</Show>
      </div>
    </HeaderActions>
    <Show when={hasOptions()}>
      <div id={options} popover="auto" class="run-options">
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
  </>
}
