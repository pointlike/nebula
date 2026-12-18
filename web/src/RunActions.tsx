import { createSignal, createUniqueId, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { ArrowRight, Ellipsis, Play, SlidersHorizontal, Square } from "@lucide/solid"
import { canRun, href, launch, short, type Pipeline } from "./catalog"
import type { Run } from "./model"

export function RunActions(p: {
  run: Run; admin: boolean; pipe?: Pipeline; primary: JSX.Element; issue?: number; cancel?: () => void; canceling: boolean
}) {
  const [error, fail] = createSignal("")
  const [busy, setBusy] = createSignal(false)
  const options = createUniqueId()
  const recorded = () => short(p.run.revision!)
  async function repeat(latest: boolean) {
    if (busy()) return
    setBusy(true)
    fail("")
    try { await launch(p.run, { from: p.run.id, latest }) }
    catch (e) { fail((e as Error).message); setBusy(false) }
  }
  const runnable = () => p.pipe && canRun(p.pipe, p.admin)
  const primaryRun = () => p.run.status === "passed" || p.run.status === "canceled" || (p.run.status === "failed" && !p.issue)
  const start = () => <Show when={p.admin} fallback={<a class={primaryRun() ? "primary" : ""} href={`${href(p.run)}/run`}><Play /> Run pipeline</a>}>
    <button class={primaryRun() ? "primary" : ""} disabled={busy()} title={`Repeat ${recorded()} with the same inputs and settings`}
      onClick={() => repeat(false)}><Play /> {busy() ? "Starting…" : "Run again"}</button>
  </Show>
  return <div class="run-actions">
    <Show when={runnable() && primaryRun()} fallback={p.primary}>{start()}</Show>
    <Show when={p.cancel || (runnable() && (p.admin || !primaryRun()))}>
      <button class="run-toggle" popovertarget={options} disabled={busy()} aria-label="More run options" title="More run options"><Ellipsis /></button>
      <div id={options} popover="auto" class="run-options">
        <Show when={p.cancel}>
          <button class="stop-run" disabled={p.canceling} popovertarget={options} popovertargetaction="hide" onClick={() => p.cancel?.()}>
            <Square />{p.canceling ? "Canceling…" : "Cancel run"}
          </button>
        </Show>
        <Show when={runnable() && !primaryRun()}>{start()}</Show>
        <Show when={runnable() && p.admin}>
          <p><strong>Run again</strong> repeats <code>{recorded()}</code> with the same inputs and execution settings.</p>
          <a href={`${href(p.run)}/run?from=${encodeURIComponent(p.run.id)}`}>
            <SlidersHorizontal /><span>Run with changes<span>Edit inputs or settings from <code>{recorded()}</code>.</span></span>
          </a>
          <button disabled={busy()} popovertarget={options} popovertargetaction="hide" onClick={() => repeat(true)}>
            <ArrowRight /><span>Run latest<span>Revalidate the same inputs on the current revision, <code>{short(p.pipe!.current)}</code>.</span></span>
          </button>
        </Show>
      </div>
    </Show>
    <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
  </div>
}
