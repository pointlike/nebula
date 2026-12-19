import { createMemo, createSignal, For, Show } from "solid-js"
import {
  ArrowRight, ArrowUpRight, Clock3, Cpu, GitCommitHorizontal, Hourglass, MemoryStick, Timer, Workflow,
} from "@lucide/solid"
import { href, short } from "../catalog"
import { dateTime, duration, label, runHref, runPhase, size, type Run } from "../model"
import { number } from "../InsightUI"
import { change, wallTime, type IndexedRun, type Step } from "./runDetails"
import { createRunRequest } from "./runRequest"
import { scope, type View } from "./types"
import "./analysis.css"

export type RunView = { run: IndexedRun; view: View }
const timestamp = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" })
export const started = (at: number) => timestamp.format(at / 1000)

// Reports have the journal status, not the coordinator's current display
// phase. For an active run outside the live feed, look up just that row.
export function createPhase(view: View, run: () => IndexedRun | undefined) {
  const active = createMemo(() => {
    const r = run()
    return r && (r.status === "running" || r.status === "waiting") ? r.id : ""
  })
  const live = createMemo(() => active() && view.runs.find(r => r.id === active()))
  const page = createRunRequest<{ runs: Run[] }>(() =>
    active() && !live() ? `/api/runs?${new URLSearchParams({ id: active(), limit: "1" })}` : "")
  return () => {
    const row = live() || page.data?.runs.find(r => r.id === active())
    return row ? runPhase(row) : run()?.status || ""
  }
}

export function RunMeta(p: RunView & { workspace?: boolean }) {
  const r = p.run
  // Child runs inherit the parent scope, but aren't catalog launches.
  const catalog = r.project && r.pipeline && !/^child-[0-9a-f]{64}$/.test(r.id)
  return <div class="ia-meta">
    <Show when={r.pipeline}>
      <a href={p.view.narrow(r)} title="Pipeline trends"><Workflow />{scope(r)}</a>
    </Show>
    <Show when={r.revision}>
      <Show when={p.view.coordinator && catalog}
        fallback={<span title={r.revision}><GitCommitHorizontal /><code>{short(r.revision)}</code></span>}>
        <a href={`${href(r)}/revisions?revision=${encodeURIComponent(r.revision)}`} title={`Revision ${r.revision}`}>
          <GitCommitHorizontal /><code>{short(r.revision)}</code>
        </a>
      </Show>
    </Show>
    <Show when={r.startedAt}><time title={dateTime(r.startedAt)}><Clock3 />{started(r.startedAt)}</time></Show>
    <Show when={p.workspace}><a class="cmp-workspace" href={runHref(r.id)}>View run<ArrowUpRight /></a></Show>
  </div>
}

const measures = [
  ["durationUs", "Wall time", Clock3, "violet", "Elapsed time for a completed run, including waits and delays"],
  ["executionUs", "Execution", Timer, "blue", "Execution summed across all recorded attempts, including parallel work"],
  ["queueUs", "Queue", Hourglass, "amber", "Time queued across recorded attempts"],
  ["cpuUs", "CPU time", Cpu, "green", "Measured CPU time summed across attempts"],
  ["peakMemoryBytes", "Peak memory", MemoryStick, "violet", "Highest measured memory peak of any attempt"],
] as const
const counters = [
  ["Attempts", "attempts"], ["Retries", "retries"], ["Recoveries", "recoveries"], ["Preemptions", "preemptions"],
] as const

export function RunTotals(p: { run: IndexedRun; baseline?: IndexedRun }) {
  const { run, baseline } = p
  const signals = (r: IndexedRun) => r.signalWaitUs || r.signalsReceived || r.signalsTimedOut
  return <section class="sheet ia-totals" aria-label={baseline ? "Run differences" : "Run totals"}>
    <div class="ia-measures">
      <For each={measures}>{([field, name, Icon, tone, description]) => {
        const format = field === "peakMemoryBytes" ? size : duration
        const read = (r: IndexedRun) => field === "durationUs" ? wallTime(r) : r[field]
        const before = baseline && read(baseline), after = read(run)
        const { delta, sign, relative, tone: color } = change(before, after)
        return <div title={description}>
          <div class="ia-measure-title"><span data-tone={tone}><Icon /></span>{name}</div>
          <Show when={baseline} fallback={<strong>{format(after)}</strong>}>
            <div class="ia-delta" data-tone={color || "neutral"}>
              <strong>{delta == null ? "—" : `${sign}${format(Math.abs(delta))}`}</strong>
              <Show when={relative}><small>{relative}</small></Show>
            </div>
            <span class="ia-values">{format(before)} <ArrowRight /> {format(after)}</span>
          </Show>
        </div>
      }}</For>
    </div>
    <div class="ia-counts">
      <For each={counters}>{([name, key]) =>
        <span>{name} <b><Show when={baseline}>{r => <>{number(r()[key] ?? 0)}<ArrowRight /></>}</Show>{number(run[key] ?? 0)}</b></span>
      }</For>
      <Show when={baseline && (signals(run) || signals(baseline))}>
        <span>Signal wait <b>{duration(baseline?.signalWaitUs ?? 0)}<ArrowRight />{duration(run.signalWaitUs ?? 0)}</b></span>
        <span>Received <b>{baseline?.signalsReceived ?? 0}<ArrowRight />{run.signalsReceived ?? 0}</b></span>
        <span>Timed out <b>{baseline?.signalsTimedOut ?? 0}<ArrowRight />{run.signalsTimedOut ?? 0}</b></span>
      </Show>
      <Show when={!baseline}>
        <span>Throttled <b>{duration(run.throttledUs)}</b></span>
        <span>Read / written <b>{size(run.readBytes)} / {size(run.writtenBytes)}</b></span>
      </Show>
    </div>
  </section>
}

export function createRows<T>(rows: () => T[], limit = 40) {
  const [count, setCount] = createSignal(limit)
  const visible = createMemo(() => rows().slice(0, count()))
  const More = () => <Show when={rows().length > count()}>
    <button class="ia-more link" onClick={() => setCount(n => n + limit)}>
      Show more · {number(count())} of {number(rows().length)}
    </button>
  </Show>
  return { visible, More }
}

export function PathBar(p: RunView) {
  const [active, highlight] = createSignal<number>()
  const { visible, More } = createRows(() => p.run.path, 16)
  const remaining = createMemo(() => p.run.pathTime - visible().reduce((n, step) => n + step.executionUs, 0))
  const title = (s: Step) => `#${s.id} ${s.name} · ${label(s.status)} · ${duration(s.executionUs)}`
  return <div class="ia-path">
    <div class="ia-segments">
      <For each={visible()}>{s =>
        <a href={p.view.analyze(p.run.id, s.id)} title={title(s)} aria-label={title(s)} tabindex={-1}
          style={{ "flex-grow": s.executionUs }} data-active={active() === s.id ? "true" : undefined}
          onPointerEnter={() => highlight(s.id)} onPointerLeave={() => highlight()} />
      }</For>
      <Show when={remaining() > 0}><span title={`Remaining path · ${duration(remaining())}`} style={{ "flex-grow": remaining() }} /></Show>
    </div>
    <ol>
      <For each={visible()}>{s =>
        <li data-active={active() === s.id ? "true" : undefined}><a href={p.view.analyze(p.run.id, s.id)} title={title(s)} aria-label={title(s)}
          onPointerEnter={() => highlight(s.id)} onPointerLeave={() => highlight()}
          onFocus={() => highlight(s.id)} onBlur={() => highlight()}>
          <span>{s.name}</span><b>{duration(s.executionUs)}</b>
        </a></li>
      }</For>
    </ol>
    <More />
  </div>
}
