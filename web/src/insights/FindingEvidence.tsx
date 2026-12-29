import { createMemo, For, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { ArrowUpRight } from "@lucide/solid"
import { duration, Status } from "../model"
import type { Finding, Overview, View } from "./types"
import { findingTitles, performanceItem, stepId } from "./performance"

const percent = (n: number) => `${+n.toFixed(1)}%`
const stamp = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" })
const measure = (f: Finding, n: number) => f.kind === "memory" ? percent(n)
  : f.kind === "retries" || f.kind === "failures" ? n.toLocaleString() : duration(n)

function summary(f: Finding) {
  const now = f.recent.value
  if (f.kind === "failures") return `${now} of the last ${f.recent.samples.length} runs failed`
  if (f.kind === "memory") return `${f.name || "Step"}: median peak reached ${percent(now)} of requested memory`
  if (!f.previous) return `${findingTitles[f.kind].measure}: ${measure(f, now)}`
  const before = f.previous.value
  if (f.kind === "retries") return `Retries increased from ${before} to ${now}`
  const amount = before ? percent(100 * Math.abs(now - before) / before) : duration(now)
  return `${findingTitles[f.kind].measure} ${now < before ? "down" : "up"} ${amount} · ${duration(before)} → ${duration(now)}`
}
function distribution(view: View, f: Finding) {
  const groups = f.previous ? [f.previous, f.recent] : [f.recent]
  const max = Math.max(1, ...groups.flatMap(g => g.samples.map(s => s.value)))
  return <div class="perf-distribution">
    <h3>{findingTitles[f.kind].measure}</h3>
    <For each={groups}>{g => <div>
      <div class="perf-pair">
        <span>{f.kind === "failures" ? "Last 10 non-canceled runs" : g === f.recent ? "Last 5 passes" : "Previous 5 passes"}</span>
        <strong>{measure(f, g.value)}</strong>
      </div>
      <div class="perf-samples" data-previous={g === f.previous ? "" : undefined}>
        <For each={[...g.samples].reverse()}>{s =>
          <a href={view.analyze(s.id)} title={`${s.id} · ${stamp.format(s.startedAt / 1000)} · ${s.status}`}
            aria-label={`Analyze ${s.id}, ${stamp.format(s.startedAt / 1000)}, ${f.kind === "failures" ? s.status : measure(f, s.value)}`}>
            <Show when={f.kind !== "failures"} fallback={<Status value={s.status} />}>
              <i style={{ height: `${Math.max(1, 28 * s.value / max)}px` }} />{measure(f, s.value)}
            </Show>
          </a>
        }</For>
      </div>
    </div>}</For>
    <p>Oldest first within each group. Select a run to analyze it.</p>
  </div>
}

function reason(f: Finding) {
  if (f.kind === "failures") return "Two failures in ten runs trigger a finding. Canceled runs are excluded."
  if (!f.previous) return
  const delta = f.recent.value - f.previous.value
  switch (f.kind) {
    case "duration":
    case "improvement": return `The median ${delta < 0 ? "fell" : "rose"} by ${duration(Math.abs(delta))} in the last five passes compared with the previous five. The threshold is at least 30% and 100 ms.`
    case "queue": return `Median time queued across all attempts rose by ${duration(delta)} compared with the previous five successful runs.`
    case "memory": return `Median peak usage rose by ${+delta.toFixed(1)} percentage points compared with the previous five successful runs.`
    case "retries": {
      const retried = (g: Finding["recent"]) => g.samples.filter(s => s.value > 0).length
      return `${retried(f.recent)} of the last 5 successful runs needed retries, compared with ${retried(f.previous)} of the previous 5.`
    }
  }
}

export function FindingEvidence(p: { view: View & { report: Overview }; finding: Finding; children: JSX.Element }) {
  const { view, finding: f } = p
  const candidate = f.recent.example
  const baseline = f.previous?.example || ""
  return <>
    <strong class="perf-headline">{summary(f)}</strong>
    <p>{reason(f)}</p>
    {p.children}
    <Show when={baseline} fallback={<p class="perf-examples">
      Compare <a href={view.analyze(candidate)}>{candidate}</a> with the previous successful run, when available.
    </p>}>
      <p class="perf-examples">
        {f.kind === "retries" ? "Most retries in each group" : "Runs at each median"}:{" "}
        <a href={view.analyze(baseline)}>{baseline}</a> → <a href={view.analyze(candidate)}>{candidate}</a>
      </p>
    </Show>
    {distribution(view, f)}
    <h3>{f.kind === "failures" ? "Failed steps" : "Largest step changes"}</h3>
    <p>{f.kind === "failures" ? "Number of runs with a failure at each step." :
      `${f.kind === "duration" || f.kind === "improvement" ? "Median execution" : findingTitles[f.kind].measure} for steps measured in all ten runs.`}</p>
    <For each={f.changes} fallback={<p>No matching steps with a change.</p>}>{c => {
      const delta = c.now - c.before
      const title = `Analyze ${c.name} in ${c.id}`
      // Findings cover the entire range; a changed step can be outside the top rows.
      const inspect = stepId(f, c.name)
      const available = createMemo(() => performanceItem(view.report, inspect))
      return <div class="perf-step">
        <a href={available() ? view.href({ inspect }) : view.analyze(c.id, c.invocation)}
          title={available() ? "Inspect step performance" : title}>{c.name}</a>
        <Show when={f.previous}>
          <span>{measure(f, c.before)} → {measure(f, c.now)}</span>
        </Show>
        <strong>{f.kind === "failures" ? `${c.now} ${c.now === 1 ? "run" : "runs"}` :
          (delta > 0 ? "+" : "−") + (f.kind === "memory" ? `${+Math.abs(delta).toFixed(1)} pp` : measure(f, Math.abs(delta)))}</strong>
        <Show when={available()}>
          <a href={view.analyze(c.id, c.invocation)} aria-label={title} title={title}><ArrowUpRight /></a>
        </Show>
      </div>
    }}</For>
  </>
}
