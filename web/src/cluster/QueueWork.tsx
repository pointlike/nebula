import { createMemo, For, Show } from "solid-js"
import { ArrowRight, ArrowUp, ChevronRight } from "@lucide/solid"
import { dateTime, duration, label, measured, runHref, size } from "../model"
import { RunBadge, runLabel } from "../RunPhase"
import { agentHref, executing, queueHref, workHref, type Live, type Queue, type View, type Work } from "./types"
import { Badge } from "./ui"
import { runSteps } from "./queueData"
import { listSearch, localPage, Pager, SearchBox } from "./QueueList"
import { Priority } from "./QueueInspector"
import { estimate } from "./capacity"

export type QueueView = View & { name: string; tab: string; selected: string; offset: number; memory: Map<string, unknown> }
type Detail = QueueView & { queue: Queue }

function StepRow(p: { work: Work; now: number; href: string; selected: boolean; startUs?: number }) {
  const w = () => p.work
  const ready = () => w().state === "queued"
  const since = () => executing(w()) ? w().since : w().queuedAt
  return <div class="cx-row">
    <a class="q-step" href={p.href} aria-current={p.selected ? "true" : undefined}
      title={`Inspect ${w().step} · #${w().invocation} · Attempt ${w().attempt} · ${w().pipeline || w().handler}`}>
      <strong>{w().step}</strong><span>#{w().invocation}{w().pipeline && ` · ${w().pipeline}`}</span>
    </a>
    <a class="q-run" href={runHref(w().run, w().invocation)} title={`Open run ${w().run}`}><code>{w().run}</code></a>
    <Show when={w().agent} fallback={<span class="q-reason">
      {label(w().reason || "Awaiting placement")}
      <Show when={estimate(p.startUs)}>{wait => <span class="q-usage">Est. start in {wait()}</span>}</Show>
    </span>}>{agent =>
      <div class="q-assignment">
        <Show when={w().state !== "running"}><span>{label(w().state)} · </span></Show>
        <a class="q-agent" href={agentHref(agent())} title={agent()}>{agent()}</a>
        <Show when={w().sample}>{sample => {
          const u = () => sample().usage
          return <span class="q-usage" title={`Live usage at ${dateTime(sample().at)}`}>
            CPU time {duration(measured(u().cpuUs, u().cpuSource))} · Memory {size(measured(u().memoryBytes, u().memorySource))}
          </span>
        }}</Show>
      </div>
    }</Show>
    <span class="q-priority" title={`Run priority: ${label(w().priority)}`}>
      <Show when={ready() && w().priority !== w().effectivePriority}><ArrowUp /></Show>
      {label(ready() ? w().effectivePriority : w().priority)}
    </span>
    <span class="q-time" title={`${executing(w()) ? "Assigned" : "Queued"} at ${dateTime(since())}`}>
      {duration(p.now - since(), true)}
    </span>
    <ChevronRight />
  </div>
}

export function Steps(p: Detail & { kind: "ready" | "running" | "assigned"; items: Work[] }) {
  const overview = () => !p.tab
  const queued = () => p.kind !== "running"
  const server = () => !overview() && p.kind === "ready"
  const partial = () => server() && (p.offset > 0 || p.data.total > p.items.length)
  const key = createMemo(() => `${queueHref(p.name, p.tab)}:${p.kind}`)
  const field = listSearch(p.memory, key)
  const rows = createMemo(() => {
    if (overview()) return p.items.slice(0, 5)
    if (!field.term()) return p.items
    return p.items.filter(w => field.matches(
      `${w.step} #${w.invocation} ${w.handler} ${w.pipeline} ${w.run} ${w.agent || w.reason || ""} ${w.state} ${w.priority} ${w.effectivePriority}`
    ))
  })
  const page = localPage(rows, field)
  const href = (w: Work) => workHref(w, p.tab, p.offset)
  const count = () => server() ? p.data.total : p.items.length
  function move(offset: number) {
    if (server()) location.hash = queueHref(p.name, "queued", offset)
    else page.move(offset)
  }
  function title() {
    if (!queued()) return "Running steps"
    if (overview()) return "Oldest waiting steps"
    if (p.kind === "assigned") return "Assigned · awaiting start"
    return p.queue.waiting > count() ? "Ready steps" : "Queued steps"
  }
  return <section class="sheet cx-table q-steps q-paged">
    <div class="q-bar">
      <h2>{title()}<Show when={!overview()}><small aria-live="polite">
        {field.term() ? `${rows().length} ${partial() ? "on page" : "matching"}` : count()}
      </small></Show></h2>
      <Show when={overview()} fallback={
        <SearchBox field={field} placeholder={partial() ? "Search this page" : "Search steps"}
          first={page.items().length ? href(page.items()[0]) : undefined} />
      }>
        <Show when={p.items.length}>
          <a class="link" href={queueHref(p.name, queued() ? "queued" : "running")}>
            View all ({queued() ? p.queue.waiting : p.queue.running}) <ArrowRight />
          </a>
        </Show>
      </Show>
    </div>
    <Show when={partial()}>
      <p class="q-notice">Oldest first. Search applies to this page of ready steps.</p>
    </Show>
    <Show when={page.items().length} fallback={<div class="q-empty" role="status">
      <Show when={p.items.length} fallback={
        p.offset && server() ? "This page has emptied." : queued() ? "No steps waiting." : "No running steps."
      }>
        No matching steps. <button class="link" onClick={() => field.search("")}>Clear search</button>
      </Show>
    </div>}>
      <div class="cx-head">
        <span>Step</span><span>Run</span><span>{p.kind === "ready" ? "Why queued?" : "Agent"}</span>
        <span>{p.kind === "ready" ? "Effective priority" : "Priority"}</span><span>{queued() ? "Waiting" : "Assigned"}</span>
      </div>
      <For each={page.items()} keyed={w => w.id}>{w =>
        <StepRow work={w()} now={p.now} href={href(w())} selected={p.selected === w().id}
          startUs={p.stale || p.queue.paused ? undefined : w().startUs} />
      }</For>
    </Show>
    <Show when={!overview()}>
      <Pager subject={server() ? "ready steps" : "steps"} total={server() ? count() : rows().length}
        start={server() ? p.offset : page.start()} move={move} />
    </Show>
  </section>
}

function RunActions(p: { view: View; run: string; preemptible?: boolean }) {
  const disabled = () => p.view.busy || p.view.stale ? "true" : undefined
  function confirm(preempt: boolean) {
    if (disabled()) return
    const id = p.run
    if (preempt) {
      p.view.confirm(`Preempt run ${id}?`, "Interrupt one restartable attempt. It will be scheduled again and may repeat work.",
        "Preempt run", () => p.view.control("preempt", id))
    } else {
      p.view.confirm(`Cancel run ${id}?`, "Stop the entire run, including any running and queued steps.",
        "Cancel run", () => p.view.control("cancel", id))
    }
  }
  return <div class="q-actions">
    <Show when={p.preemptible}>
      <button aria-disabled={disabled()} aria-label={`Preempt run ${p.run}`} onClick={() => confirm(true)}>Preempt</button>
    </Show>
    <button aria-disabled={disabled()} aria-label={`Cancel run ${p.run}`} onClick={() => confirm(false)}>Cancel</button>
  </div>
}

export function Runs(p: Detail & { runs: Live[]; active: Work[] }) {
  const field = listSearch(p.memory, () => queueHref(p.name, "runs"))
  // Admission-blocked runs can have no work at all. The authoritative list
  // comes from the coordinator, independent of the scheduler's activeRuns.
  const rows = createMemo(() => field.term() ? p.runs.filter(r =>
    field.matches(`${r.pipeline} ${r.id} ${r.group || ""} ${r.priority} ${runLabel(r)}`)) : p.runs)
  const page = localPage(rows, field)
  const work = createMemo(() => runSteps(p.active, p.data.waiting))
  return <section class="sheet cx-table q-runs q-paged">
    <div class="q-bar">
      <h2>Live runs <small aria-live="polite">{rows().length}</small></h2>
      <span>{p.queue.activeRuns} active (holding agent slots)</span>
      <SearchBox field={field} placeholder="Search runs" first={page.items().length ? runHref(page.items()[0].id) : undefined} />
    </div>
    <Show when={p.data.total > p.data.waiting.length}>
      <p class="q-notice">Up to three steps per run. Ready steps come from the oldest {p.data.waiting.length} of {p.data.total}.</p>
    </Show>
    <Show when={page.items().length} fallback={<div class="q-empty" role="status">
      <Show when={p.runs.length} fallback="No live runs.">
        No matching runs. <button class="link" onClick={() => field.search("")}>Clear search</button>
      </Show>
    </div>}>
      <div class="cx-head"><span>Pipeline / Run</span><span>Phase</span><span>Priority</span><span>Steps</span><span>Actions</span></div>
      <For each={page.items()} keyed={r => r.id}>{r => {
        const group = () => work().get(r().id)
        const steps = () => group()?.steps
        return <div class="cx-row">
          <div class="q-run-info">
            <Show when={r().pipeline}><strong title={r().pipeline}>{r().pipeline}</strong></Show>
            <a class="q-run" href={runHref(r().id)} title={`Open run ${r().id}`}><code>{r().id}</code></a>
            <Show when={r().group}>{name => <span title={name()}>Group: {name()}</span>}</Show>
          </div>
          <RunBadge run={r()} />
          <Priority view={p} run={r().id} priority={r().priority} />
          <div class="q-run-steps">
            <For each={steps()} keyed={s => s.id}>{w =>
              <a href={workHref(w(), p.tab)} aria-current={p.selected === w().id ? "true" : undefined}
                title={`Inspect ${w().step} · #${w().invocation} · Attempt ${w().attempt}`}>
                <Badge tone={executing(w()) ? "blue" : "amber"}>{label(w().state)}</Badge>
                <span>{w().step}</span><ChevronRight />
              </a>
            }</For>
            <Show when={Math.max(group()?.count || 0, (r().executing || 0) + (r().queued || 0)) > (steps()?.length || 0)}>
              <a class="link" href={runHref(r().id)}>View all steps <ArrowRight /></a>
            </Show>
          </div>
          <RunActions view={p} run={r().id} preemptible={group()?.preemptible} />
        </div>
      }}</For>
    </Show>
    <Pager subject="runs" total={rows().length} start={page.start()} move={page.move} />
  </section>
}
