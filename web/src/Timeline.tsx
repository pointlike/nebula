import { createEffect, createMemo, createSignal, For, onSettled, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { ArrowRight, Clock3, Search, X } from "@lucide/solid"
import { duration, elapsed, label, Selection, Status, Step, stepNote, stepStatus, stepTitle } from "./model"
import { timelineState } from "./timing"
import { StepEstimate } from "./RunEstimate"

type Rows = Selection & { focus: number }

function followSelection(p: Rows, view: () => HTMLElement) {
  createEffect(() => [p.selected, p.focus, p.nodes] as const, ([id]) => {
    if (!id) return
    const list = view()
    const row = list.querySelector<HTMLElement>('[aria-pressed="true"]')
    if (!row) return
    // Keep the selected row visible without moving the surrounding page on
    // a short screen. Account for the table's sticky column headings.
    const bounds = list.getBoundingClientRect(), item = row.getBoundingClientRect()
    const top = bounds.top + (list.querySelector<HTMLElement>(".axis")?.offsetHeight ?? 0)
    if (item.top < top) list.scrollTop += item.top - top
    else if (item.bottom > bounds.bottom) list.scrollTop += item.bottom - bounds.bottom
  })
}

function timing(node: Step, p: Rows) {
  if (!node.startedAt) return "—"
  const wait = node.kind === "signal" || node.kind === "child"
  return elapsed(node, node.endedAt || p.run.endedAt || p.now, wait ? p.run.endedAt : undefined)
}

function Name(p: { node: Step; run: Rows["run"]; timeline?: boolean; children?: JSX.Element }) {
  const kindOnly = () => !p.timeline && (p.node.kind === "signal" || p.node.kind === "child")
  const note = () => {
    // Keep the kind on narrow screens where Steps hides its Kind column.
    if (kindOnly()) return label(p.node.kind)
    const text = stepNote(p.node, p.run)
    if (p.timeline || (text && text !== label(stepStatus(p.node, p.run)))) return text
  }
  return <span class="row-name">
    <Show when={p.timeline}><Status value={stepStatus(p.node, p.run)} /></Show>
    <span>
      <strong>{p.node.name}</strong>
      <Show when={note()}>{text => <span class="row-note" data-compact={kindOnly()}>{text()}</span>}</Show>
      {p.children}
    </span>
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
    left: `min(100% - 2px, ${from - start()} * 100% / var(--span))`,
    width: `calc(${Math.max(0, to - from)} * 100% / var(--span))`,
  })
  return <div class="scroll timeline" ref={view}>
    <Show when={start() && p.nodes.length} fallback={<div class="blank">No step timings were recorded.</div>}>
      <div class="time-grid" style={{ "--span": length() }}>
        <div class="axis"><span>Step</span>
          <div class="ticks"><For each={[0, .25, .5, .75, 1]}>{part => <span>{duration(Math.round(part * length()))}</span>}</For></div>
          <span class="row-agent">Agent</span><span role="img" aria-label="Duration" title="Duration"><Clock3 /></span>
        </div>
        <For each={p.nodes}>{node => {
          const end = () => node.endedAt || p.run.endedAt || (live() ? p.now : undefined)
          const queueEnd = () => {
            if (!node.queuedAt) return
            if (node.startedAt) return node.startedAt > node.queuedAt ? node.startedAt : undefined
            if (live() && (node.status === "dispatched" || node.status === "ready")) return p.now
          }
          return <button class="execution-row" data-state={stepStatus(node, p.run)} aria-pressed={p.selected === node.id ? "true" : "false"}
            onClick={() => p.select(node.id)} title={stepTitle(node, p.run)}>
            <Name node={node} run={p.run} timeline />
            <span class="track">
              <For each={node.history?.filter(a => a.startedAt && a.endedAt && a.number < (node.attempts || 0))}>{attempt => <>
                <Show when={attempt.queuedAt && attempt.queuedAt < attempt.startedAt!}>
                  <i class="queue" title={`Attempt ${attempt.number} · Queued ${duration(attempt.startedAt! - attempt.queuedAt!)}`}
                    style={interval(attempt.queuedAt!, attempt.startedAt!)} />
                </Show>
                <i class={`bar ${attempt.status}`} title={`Attempt ${attempt.number} · ${elapsed(attempt, attempt.endedAt!)}`}
                  style={interval(attempt.startedAt!, attempt.endedAt!)} />
              </>}</For>
              <Show when={queueEnd()}>{until =>
                <i class="queue" title={`Queued ${duration(node.queueUs ?? (until() - node.queuedAt!))}`} style={interval(node.queuedAt!, until())} />
              }</Show>
              <Show when={node.startedAt && end()}>{until =>
                <i class={`bar ${timelineState(node)}`} title={`${node.name} · ${timing(node, p)}`} style={interval(node.startedAt!, until())} />
              }</Show>
            </span>
            <span class="row-agent" title={node.agent}>{node.agent}</span><span>{timing(node, p)}</span>
          </button>
        }}</For>
        <div class="time-key">
          <span><i class="queue" />Queued</span>
          <span><i class="bar passed" />Execution</span>
          <Show when={p.nodes.some(node => node.status === "running")}><span><i class="bar running" />Running</span></Show>
          <span><i class="bar failed" />Failed</span>
          <Show when={p.nodes.some(node => node.kind === "signal")}><span><i class="bar signal" />Signal wait</span></Show>
          <Show when={p.nodes.some(node => node.kind === "child")}><span><i class="bar child" />Child run wait</span></Show>
          <Show when={p.nodes.some(node => node.kind === "timer")}><span><i class="bar timer" />Sleep</span></Show>
        </div>
      </div>
    </Show>
  </div>
}

export function Steps(p: Rows & {
  live: boolean; search: string; setSearch: (q: string) => void; next?: number; paged: boolean; compact: boolean; loading: boolean
  close?: () => void
}) {
  let view!: HTMLDivElement
  let filter!: HTMLInputElement, toggle!: HTMLButtonElement
  const [filtering, setFiltering] = createSignal(false)
  const searching = () => filtering() || !!p.search
  function toggleFilter() {
    const open = !searching()
    if (!open) p.setSearch("")
    setFiltering(open)
    onSettled(() => (open ? filter : toggle).focus({ preventScroll: true }))
  }
  // The chooser is modal, so page-level shortcuts are deliberately inactive.
  // Move focus inside it; Enter or Space commits the choice.
  function move(e: KeyboardEvent) {
    if (!p.compact || !(e.target instanceof HTMLButtonElement) || e.altKey || e.ctrlKey || e.metaKey || e.isComposing) return
    const key = e.key.toLowerCase()
    let target: Element | null
    if (key === "arrowdown" || p.close && key === "j") target = e.target.nextElementSibling
    else if (key === "arrowup" || p.close && key === "k") target = e.target.previousElementSibling
    else if (key === "home") target = e.target.parentElement!.firstElementChild
    else if (key === "end") target = e.target.parentElement!.lastElementChild
    else return
    e.preventDefault()
    if (target instanceof HTMLButtonElement) target.focus()
  }
  followSelection(p, () => view)
  const count = () => p.nodes.length + (p.paged ? " on page" : p.compact ? "" : p.nodes.length === 1 ? " step" : " steps")
  return <section class="step-list" aria-label="Steps" data-compact={p.compact}>
    <div class="step-filter">
      <Show when={p.compact}>
        <div class="developer-list-title">
          <h2>Steps <span role="status">{count()}</span></h2>
          <button ref={toggle} class="icon" title="Filter steps" aria-label="Filter steps" aria-expanded={searching() ? "true" : "false"}
            onClick={toggleFilter}><Search /></button>
          <Show when={p.close}><button class="icon" aria-label="Close step chooser" onClick={p.close}><X /></button></Show>
        </div>
      </Show>
      <label class="search" hidden={p.compact && !searching()}><Show when={!p.compact}><Search /></Show>
        <input ref={filter} type="search" aria-label="Search steps" placeholder={p.compact ? "Filter steps…" : "Step, status, agent or #"}
          title="Search by step, status, agent or invocation #" value={p.search}
          onInput={e => { setFiltering(true); p.setSearch(e.currentTarget.value) }}
          onKeyDown={e => {
            if (e.isComposing) return
            if (e.key === "Escape") {
              e.preventDefault()
              if (p.compact) toggleFilter()
              else p.setSearch("")
            }
            if (p.compact && e.key === "ArrowDown") {
              e.preventDefault()
              view.querySelector("button")?.focus()
            }
            if (e.key === "Enter") {
              const first = p.nodes[0]?.id || p.next
              if (first) p.select(first)
            }
          }} />
      </label>
      <Show when={!p.compact}><span role="status">{count()}</span></Show>
      <Show when={p.next}>{n =>
        <button class="link" onClick={() => p.select(n())} title="Find the next name or ID on another page">Next match #{n()}<ArrowRight /></button>
      }</Show>
    </div>
    <div class="scroll" ref={view} onKeyDown={move}>
      <div class={p.compact ? "developer-list" : "step-grid"}>
        <Show when={!p.compact}>
          <div class="axis">
            <span>#</span><span>Step</span><span>Status</span><span class="row-kind">Kind</span>
            <span class="row-agent">Agent</span><span class="row-attempts">Attempts</span><span>Duration</span>
          </div>
        </Show>
        <For each={p.nodes} fallback={
          <p class="missing">{p.loading ? "Loading steps…" : p.search.trim() ? "No matching steps on this page." : "No steps recorded."}</p>
        }>{node => {
          const status = () => !node.reusedFrom && node.cache?.status === "hit" ? "cached" : stepStatus(node, p.run)
          return <button class={p.compact ? undefined : "execution-row"} data-state={stepStatus(node, p.run)}
            aria-pressed={p.selected === node.id ? "true" : "false"} title={`#${node.id} · ${stepTitle(node, p.run)}`}
            onClick={() => p.select(node.id)}>
            <Show when={!p.compact} fallback={<>
              <Status value={status()} /><span>{node.name}</span><time>{timing(node, p)}</time>
            </>}>
              <span>{node.id}</span>
              <Name node={node} run={p.run}>
                <Show when={p.live && (node.progress || p.run.forecast?.steps?.[node.id])}>
                  <StepEstimate run={p.run} node={node} now={p.now} />
                </Show>
              </Name>
              <Status value={status()} badge />
              <span class="row-kind">{label(node.kind)}</span>
              <span class="row-agent">{node.agent || "—"}</span>
              <span class="row-attempts">{node.attempts || "—"}</span>
              <span>{timing(node, p)}</span>
            </Show>
          </button>
        }}</For>
      </div>
    </div>
    <Show when={p.compact && !p.close}>
      <div class="developer-keys"><kbd>J</kbd><kbd>K</kbd> Switch step</div>
    </Show>
  </section>
}
