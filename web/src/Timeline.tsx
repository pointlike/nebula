import { createEffect, createMemo, For, Show } from "solid-js"
import { ArrowRight, Search } from "@lucide/solid"
import { duration, elapsed, label, Selection, Status, Step, stepNote, stepStatus, stepTitle } from "./model"

type Rows = Selection & { focus: number }

function followSelection(p: Rows, view: () => HTMLElement) {
  createEffect(() => [p.selected, p.focus, p.nodes] as const, ([id]) => {
    if (!id) return
    const row = view().querySelector<HTMLElement>('[aria-pressed="true"]')
    row?.scrollIntoView({ block: "nearest", inline: "nearest" })
  })
}

function timing(node: Step, p: Rows) {
  if (!node.startedAt) return "—"
  const wait = node.kind === "signal" || node.kind === "child"
  return elapsed(node, node.endedAt || p.run.endedAt || p.now, wait ? p.run.endedAt : undefined)
}

function Name(p: { node: Step; run: Rows["run"] }) {
  return <span class="row-name">
    <Status value={stepStatus(p.node, p.run)} /><strong>{p.node.name}
      <Show when={stepNote(p.node, p.run)}>{note => <span>{note()}</span>}</Show>
    </strong>
  </span>
}

export function Timeline(p: Rows) {
  let view!: HTMLDivElement
  followSelection(p, () => view)
  const start = () => p.run.startedAt || 0
  const live = () => p.run.status === "running" || p.run.status === "waiting"
  const length = createMemo(() => Math.max(1, (p.run.endedAt || p.now) - start()))
  // Only the denominator and open intervals change as the clock advances.
  const interval = (from: number, to: number) => ({
    left: `calc(${from - start()} * 100% / var(--span))`,
    width: `calc(${Math.max(0, to - from)} * 100% / var(--span))`,
  })
  return <div class="scroll timeline" ref={view}>
    <Show when={start() && p.nodes.length} fallback={<div class="blank">No step timings were recorded.</div>}>
      <div class="time-grid" style={{ "--span": length() }}>
        <div class="axis"><span>Step</span>
          <div><For each={[0, .25, .5, .75, 1]}>{part => <span>{duration(Math.round(part * length()))}</span>}</For></div>
          <span class="row-agent">Agent</span><span>Duration</span>
        </div>
        <For each={p.nodes}>{node => {
          const wait = () => node.kind === "signal" || node.kind === "child"
          const end = () => node.endedAt || p.run.endedAt || (live() ? p.now : undefined)
          const queueEnd = () => node.startedAt || (live() && (node.status === "dispatched" || node.status === "ready") ? p.now : undefined)
          return <button class="execution-row" data-state={stepStatus(node, p.run)} aria-pressed={p.selected === node.id ? "true" : "false"}
            onClick={() => p.select(node.id)} title={stepTitle(node, p.run)}>
            <Name node={node} run={p.run} />
            <span class="track">
              <For each={!wait() && node.history?.filter(a => a.startedAt && a.endedAt && a.number < (node.attempts || 0))}>{attempt => <>
                <Show when={attempt.queuedAt && attempt.queuedAt < attempt.startedAt!}>
                  <i class="queue" title={`Attempt ${attempt.number} · Queued ${duration(attempt.startedAt! - attempt.queuedAt!)}`}
                    style={interval(attempt.queuedAt!, attempt.startedAt!)} />
                </Show>
                <i class={`bar ${attempt.status}`} title={`Attempt ${attempt.number} · ${elapsed(attempt, attempt.endedAt!)}`}
                  style={interval(attempt.startedAt!, attempt.endedAt!)} />
              </>}</For>
              <Show when={!wait() && node.queuedAt && queueEnd()}>{until =>
                <i class="queue" title={`Queued ${duration(node.queueUs ?? (until() - node.queuedAt!))}`} style={interval(node.queuedAt!, until())} />
              }</Show>
              <Show when={node.startedAt && end()}>{until =>
                <i class={`bar ${wait() ? node.kind : node.status}`} title={`${node.name} · ${timing(node, p)}`} style={interval(node.startedAt!, until())} />
              }</Show>
            </span>
            <span class="row-agent">{node.agent || "—"}</span><span>{timing(node, p)}</span>
          </button>
        }}</For>
        <div class="time-key"><i class="queue" />Queued<i class="bar" />Execution<i class="bar failed" />Failed
          <Show when={p.nodes.some(node => node.kind === "signal")}><i class="bar signal" />Signal wait</Show>
          <Show when={p.nodes.some(node => node.kind === "child")}><i class="bar child" />Child run wait</Show>
        </div>
      </div>
    </Show>
  </div>
}

export function Steps(p: Rows & { search: string; setSearch: (q: string) => void; next?: number; paged: boolean }) {
  let view!: HTMLDivElement
  followSelection(p, () => view)
  return <div class="step-list">
    <div class="step-filter">
      <label class="search"><Search />
        <input type="search" aria-label="Search steps" placeholder="Step, status, agent or #" value={p.search}
          onInput={e => p.setSearch(e.currentTarget.value)}
          onKeyDown={e => {
            if (e.key === "Escape") p.setSearch("")
            if (e.key === "Enter") {
              const first = p.nodes[0]?.id || p.next
              if (first) p.select(first)
            }
          }} />
      </label>
      <span role="status">{p.nodes.length}{p.paged ? " on page" : p.nodes.length === 1 ? " step" : " steps"}</span>
      <Show when={p.next}>{n =>
        <button class="link" onClick={() => p.select(n())} title="Find the next name or ID on another page">Next match #{n()}<ArrowRight /></button>
      }</Show>
    </div>
    <div class="scroll" ref={view}>
      <div class="step-grid">
        <div class="axis">
          <span>#</span><span>Step</span><span>Status</span><span class="row-kind">Kind</span>
          <span class="row-agent">Agent</span><span class="row-attempts">Attempts</span><span>Duration</span>
        </div>
        <For each={p.nodes} fallback={<p class="missing">{p.search.trim() ? "No matching steps on this page." : "No steps recorded."}</p>}>{node =>
          <button class="execution-row" data-state={stepStatus(node, p.run)} aria-pressed={p.selected === node.id ? "true" : "false"}
            onClick={() => p.select(node.id)} title={stepTitle(node, p.run)}>
            <span>{node.id}</span>
            <Name node={node} run={p.run} />
            <span>{node.cache?.status === "hit" ? "Cached" : label(stepStatus(node, p.run))}</span>
            <span class="row-kind">{label(node.kind)}</span>
            <span class="row-agent">{node.agent || "—"}</span>
            <span class="row-attempts">{node.attempts || "—"}</span>
            <span>{timing(node, p)}</span>
          </button>
        }</For>
      </div>
    </div>
  </div>
}
