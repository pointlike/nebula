import { createSignal, createUniqueId, Show } from "solid-js"
import { ArrowRight, ChevronDown, GitCommitHorizontal, Play, SlidersHorizontal } from "@lucide/solid"
import { canRun, href, key, launch, short, type Pipeline } from "./catalog"
import type { Run } from "./model"

export function RunActions(p: { run: Run; admin: boolean; pipe?: Pipeline }) {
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
  return <div class="run-actions">
    <div class="run-context">
      <a href={href(p.run)} title={key(p.run)}>{key(p.run)}</a>
      <a class="hash" title={`Run revision · ${p.run.revision}`} href={href(p.run) + "/revisions"}>
        <GitCommitHorizontal /> {recorded()}
      </a>
    </div>
    <Show when={p.pipe && canRun(p.pipe, p.admin) && p.pipe}>{pipe =>
      <Show when={p.admin} fallback={
        <a class="primary" href={`${href(p.run)}/run`} title={`Run current revision ${short(pipe().current)}`}><Play /> Run pipeline</a>
      }>
        <div class="run-split">
          <button class="primary" disabled={busy()} title={`Repeat ${recorded()} with the same inputs and settings`}
            onClick={() => repeat(false)}><Play /> {busy() ? "Starting…" : "Run again"}</button>
          <button class="primary run-toggle" popovertarget={options} disabled={busy()} aria-label="More run options" title="More run options"><ChevronDown /></button>
        </div>
        <div id={options} popover="auto" class="run-options">
          <p><strong>Run again</strong> repeats <code>{recorded()}</code> with the same inputs and execution settings.</p>
          <a href={`${href(p.run)}/run?from=${encodeURIComponent(p.run.id)}`}>
            <SlidersHorizontal /><span>Run with changes<span>Edit inputs or settings from <code>{recorded()}</code>.</span></span>
          </a>
          <button disabled={busy()} popovertarget={options} popovertargetaction="hide" onClick={() => repeat(true)}>
            <ArrowRight /><span>Run latest<span>Revalidate the same inputs on the current revision, <code>{short(pipe().current)}</code>.</span></span>
          </button>
        </div>
      </Show>
    }</Show>
    <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
  </div>
}
