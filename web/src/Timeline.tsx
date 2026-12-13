import { For, Show } from "solid-js"
import { duration, elapsed, Selection, Status, stepNote, stepStatus, stepTitle } from "./model"

export function Timeline(p: Selection) {
  const start = () => p.run.startedAt || 0
  const live = () => p.run.status === "running" || p.run.status === "waiting"
  const length = () => Math.max(1, (p.run.endedAt || p.now) - start())
  const offset = (at?: number) => `${100 * ((at || start()) - start()) / length()}%`
  return <div class="scroll timeline">
    <Show when={start() && p.nodes.length} fallback={<div class="blank">No step timings were recorded.</div>}>
      <div class="time-grid">
        <div class="axis"><span>Step</span>
          <div><For each={[0, .25, .5, .75, 1]}>{part => <span>{duration(Math.round(part * length()))}</span>}</For></div>
          <span>Duration</span>
        </div>
        <For each={p.nodes}>{node => {
          const wait = () => node.kind === "signal" || node.kind === "child"
          const end = () => node.endedAt || p.run.endedAt || (live() ? p.now : undefined)
          const queueEnd = () => node.startedAt || (live() && (node.status === "dispatched" || node.status === "ready") ? p.now : undefined)
          return <button aria-pressed={p.selected === node.id ? "true" : "false"} onClick={() => p.select(node.id)} title={stepTitle(node, p.run)}>
            <span><Status value={stepStatus(node, p.run)} /><strong>{node.name}
              <Show when={stepNote(node, p.run)}>{note => <span>{note()}</span>}</Show>
            </strong></span>
            <div class="track">
              <For each={!wait() && node.history?.filter(a => a.startedAt && a.endedAt && a.number < (node.attempts || 0))}>{attempt =>
                <i class={`bar ${attempt.status}`} title={`Attempt ${attempt.number} · ${elapsed(attempt, p.now)}`} style={{
                  left: offset(attempt.startedAt), right: `calc(100% - ${offset(attempt.endedAt)})`,
                }} />
              }</For>
              <Show when={!wait() && node.queuedAt && queueEnd()}>{until =>
                <i class="queue" title={`Queued ${duration(node.queueUs ?? (until() - node.queuedAt!))}`} style={{
                  left: offset(node.queuedAt), right: `calc(100% - ${offset(until())})`,
                }} />
              }</Show>
              <Show when={node.startedAt && end()}>
                <i class={`bar ${wait() ? node.kind : node.status}`} title={wait() ? undefined : `${node.name} · ${elapsed(node, p.now)}`} style={{
                  left: offset(node.startedAt), right: `calc(100% - ${offset(end())})`,
                }} />
              </Show>
            </div>
            <span>{elapsed(node, p.now, wait() ? p.run.endedAt : undefined)}</span>
          </button>
        }}</For>
        <div class="key"><i class="queue" />Queued<i class="bar" />Execution
          <Show when={p.nodes.some(node => node.kind === "signal")}><i class="bar signal" />Signal wait</Show>
          <Show when={p.nodes.some(node => node.kind === "child")}><i class="bar child" />Child run wait</Show>
        </div>
      </div>
    </Show>
  </div>
}
