import { createEffect, createMemo, onCleanup, Show } from "solid-js"
import { Timer, TriangleAlert } from "@lucide/solid"
import { api, type Pipeline } from "./catalog"
import type { Estimate } from "./forecast"
import { duration, label, request } from "./model"
import { createQuery } from "./query"

type Report = Estimate & {
  startDelayUs?: number; suggestedTimeoutUs?: number
  tested?: number; eligible?: number; medianErrorUs?: number
  previousUs?: number; currentUs?: number
}

export function PipelineForecast(p: { pipe: Pipeline; revision: string; timeoutMs?: number; passed?: number }) {
  const url = () => `${api(p.pipe)}/forecast?revision=${encodeURIComponent(p.revision)}`
  let controller: AbortController | undefined
  const query = createQuery(url, async key => {
    controller?.abort()
    controller = new AbortController()
    return { key, report: await request<Report>(key, { signal: controller.signal }) }
  })
  // Coalesce completions across the profile cache lifetime. An idle overview
  // and a launch form never need a separate polling loop.
  let refresh: number | undefined
  createEffect(() => p.passed, (count, previous) => {
    if (previous === undefined || count === previous || refresh !== undefined) return
    refresh = window.setTimeout(() => {
      refresh = undefined
      void query.refetch()
    }, 16_000)
  })
  onCleanup(() => { controller?.abort(); window.clearTimeout(refresh) })
  // Never reuse another revision's advice while loading the selected one.
  const report = createMemo(() => {
    if (query.error || query.data?.key !== url()) return
    const r = query.data.report
    return r.remainingUs ? r : undefined
  })
  const launch = () => p.timeoutMs !== undefined
  const risk = () => !!p.timeoutMs && !!report()?.suggestedTimeoutUs && p.timeoutMs * 1000 < (report()?.p90Us || 0)
  const change = () => {
    const r = report()
    if (r?.currentUs && r.previousUs) return Math.round((r.currentUs / r.previousUs - 1) * 100)
    return 0
  }
  return <Show when={report()}>{r =>
    <aside class="pipeline-forecast" aria-label="Duration forecast">
      <Timer class="pf-clock" />
      <div>
        <strong>Typically {duration(r().typicalUs)}</strong>
        <span> · {label(r().confidence || "low")} confidence</span>
        <p>{r().samples} successful {r().samples === 1 ? "run" : "runs"} {r().revisionMatch ? "on this revision" : "across the pipeline"}
          <Show when={r().samples >= 5}> · P90 {duration(r().p90Us)}</Show>
          <Show when={(r().startDelayUs || 0) >= 1e6}> · First step after {duration(r().startDelayUs)} (median)</Show>
        </p>
        <Show when={risk()}>
          <p class="pf-warning" role="status"><TriangleAlert />Selected timeout is below the historical P90.</p>
        </Show>
        <Show when={r().suggestedTimeoutUs}>{us =>
          <p>Suggested timeout: {Math.ceil(us() / 1e6)}s</p>
        }</Show>
      </div>
      <Show when={!launch() && !!r().tested || Math.abs(change()) >= 10}>
        <div class="pf-comparison">
          <Show when={!launch() && !!r().tested}>
            <strong>Median error {duration(r().medianErrorUs ?? 0)}</strong>
            <p>Historical estimates available for {r().tested} of {r().eligible} runs</p>
          </Show>
          <Show when={Math.abs(change()) >= 10}>
            <p class={change() >= 20 ? "pf-warning" : undefined}>Median duration {Math.abs(change())}% {change() > 0 ? "longer" : "shorter"} than the previous revision ({duration(r().previousUs)}).</p>
          </Show>
        </div>
      </Show>
    </aside>
  }</Show>
}
