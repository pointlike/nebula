import { For, Show } from "solid-js"
import type { RemovalImpact } from "./fleet"
import { duration } from "./model"
import type { Metrics } from "./simulation"
import "./extensions.css"

const metrics: [string, (m: Metrics) => number | string][] = [
  ["Completed runs", m => m.completed],
  ["Unfinished runs", m => m.unfinished],
  ["Unplaceable attempts", m => m.blocked],
  ["Queued attempts", m => m.backlog],
  ["Runs per hour", m => m.throughput == null ? "—" : +m.throughput.toFixed(2)],
  ["P95 duration", m => m.completed ? duration(m.p95Us) : "—"],
]

export function Impact(p: { result: RemovalImpact; subject: "bundle" | "handler" | "binding" }) {
  const { since, removed, pipelines, stalled, baseline, projected, warnings } = p.result
  function summary() {
    if (!baseline || !projected) return "No replay comparison available. Removal impact is unknown."
    if (!removed?.length) return p.subject === "binding"
      ? "No agents lost this binding. The projection repeats the baseline."
      : "No providers removed. The projection repeats the baseline."
    if (stalled?.length) {
      return `${stalled.length} ${stalled.length === 1 ? "pipeline" : "pipelines"} had completions in the baseline but none in the projection.`
    }
    return baseline.completed ? "No newly stalled pipelines in this replay." : "No baseline completions to compare."
  }
  return <div class="fleet-preview">
    <div role="status">
      <strong>Removal impact · {since}</strong>
      <p classList={{ "fleet-issue": !!stalled?.length }}>{summary()}</p>
    </div>
    <Show when={stalled?.length}><p class="fleet-notes fleet-issue"><strong>Newly stalled pipelines</strong>{"\n"}{stalled!.join(", ")}</p></Show>
    <p class="fleet-notes">
      <strong>Historical pipelines using this {p.subject}</strong>{"\n"}
      {pipelines?.length ? pipelines.join(", ") : "No usage reported in this window."}
    </p>
    <Show when={removed?.length}>
      <details>
        <summary>{p.subject === "binding" ? "Agents losing this binding" : "Providers removed"} in simulation ({removed!.length})</summary>
        <p>{removed!.join(", ")}</p>
      </details>
    </Show>
    <Show when={baseline || projected}>
      <table class="extension-metrics" aria-label="Fleet replay comparison">
        <thead><tr><th>Fleet metric</th><th>Baseline</th><th>Projected</th></tr></thead>
        <tbody><For each={metrics}>{([name, value]) => <tr>
          <th scope="row">{name}</th>
          <td>{baseline ? value(baseline) : "—"}</td><td>{projected ? value(projected) : "—"}</td>
        </tr>}</For></tbody>
      </table>
    </Show>
    <Show when={warnings?.length}><p class="fleet-notes"><strong>Warnings</strong>{"\n"}{warnings!.join("\n")}</p></Show>
  </div>
}
