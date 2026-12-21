import { createMemo, For, Show } from "solid-js"
import { short } from "./catalog"
import { dateTime, elapsed, label, runHref, runPhase, RunSource, RunStart, Status, type Run } from "./model"
import { runActivity, type RunLabel } from "./runActivity"
import { compactID } from "./runHistory"

function runName(run: Run) {
  return run.pipeline || run.name || run.id
}

export function runTitle(run: Run) {
  const name = runName(run)
  const path = run.project ? `${run.project} / ${name}` : name
  return name === run.id ? path : `${path} · ${run.id}`
}

export function PipelineName(p: { run: Run; scoped: boolean }) {
  const name = () => runName(p.run)
  return <span class="runs-path">
    <Show when={!p.scoped && p.run.project}><span>{p.run.project}</span><i>/</i></Show>
    <strong>{name() === p.run.id ? compactID(p.run.id) : name()}</strong>
    <Show when={name() !== p.run.id}><code>#{compactID(p.run.id)}</code></Show>
  </span>
}

function RunRow(p: { run: Run; info?: RunLabel; held?: boolean; recent?: boolean; scoped: boolean; now: number }) {
  const path = createMemo(() => runTitle(p.run))
  // Keep the hint for a held row or an unchanged run awaiting fresh metadata.
  // The row is keyed by ID; a new version can be waiting on a different signal.
  const hint = createMemo<{ info: RunLabel; version: number } | undefined>(prev => {
    const info = p.info
    if (info) return { info, version: p.run.version }
    if (p.held && prev?.version === p.run.version) return prev
  })
  const activity = createMemo(() => runActivity(p.run, hint()?.info))
  const source = () => hint()?.info.source ?? p.run.source
  const started = createMemo(() => p.run.startedAt && dateTime(p.run.startedAt))
  const title = () => {
    const via = source()
    return [path(), activity(), via && label(via), p.run.revision, started()].filter(Boolean).join(" · ")
  }
  return <tr data-phase={runPhase(p.run)}>
    <td>
      <a class="runs-row" href={runHref(p.run.id)} aria-label={`Inspect ${path()}`} title={title()}>
        <PipelineName run={p.run} scoped={p.scoped} />
      </a>
    </td>
    <td class="runs-status"><Status value={runPhase(p.run)} badge /></td>
    <td class="runs-activity">{activity()}</td>
    <td class="runs-via"><span class="runs-source"><RunSource source={source()} /></span></td>
    <Show when={!p.recent}><td class="runs-revision"><code>{p.run.revision ? short(p.run.revision) : "—"}</code></td></Show>
    <td class="runs-start"><RunStart at={p.run.startedAt} now={p.now} /></td>
    <td class="runs-elapsed">{elapsed(p.run, p.run.endedAt || p.now)}</td>
  </tr>
}

export function RunTable(p: {
  runs?: Run[]; labels?: Record<string, RunLabel>; scoped: boolean; now: number
  recent?: boolean; updating?: boolean; held?: boolean
}) {
  return <table class={p.recent ? "run-table home-table" : "run-table runs-history"} aria-label={p.recent ? "Recent runs" : "Run history"}
    aria-busy={p.updating ? "true" : undefined}>
    <thead><tr>
      <th>Pipeline</th><th class="runs-status">Status</th><th class="runs-activity">Activity</th>
      <th class="runs-via">Trigger</th>
      <Show when={!p.recent}><th class="runs-revision">Revision</th></Show>
      <th class="runs-start">Started</th><th class="runs-elapsed">Elapsed</th>
    </tr></thead>
    <tbody>
      <For each={p.runs} keyed={run => run.id}>{run =>
        <RunRow run={run()} info={p.labels?.[run().id]} held={p.held} recent={p.recent} scoped={p.scoped} now={p.now} />
      }</For>
    </tbody>
  </table>
}
