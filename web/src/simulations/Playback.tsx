import { createEffect, createMemo, createSignal, createUniqueId, For, onSettled, Show, untrack } from "solid-js"
import {
  Activity, ChevronDown, ChevronLeft, ChevronRight, ChevronsLeft, ChevronsRight, CircleCheck, ListTree,
  Mountain, Pause, Play, Search, StepBack, StepForward, Zap, ZoomIn, ZoomOut,
} from "@lucide/solid"
import type { Draft, SimulationReport, TraceEvent } from "../simulation"
import { duration } from "../timing"
import { count } from "./analysis"
import {
  busy, chart, eventIndex, eventLimit, eventWindow, filterLanes, indexAt, position, stamp, timeline, viewport,
  type EventFilter, type Lane, type View,
} from "./playback"
import "./playback.css"

type Props = {
  report: SimulationReport
  draft: Draft
  inspect: (kind: "agent" | "step", name: string) => void
}

type Pointer = PointerEvent & { currentTarget: HTMLDivElement }
const pageSize = 4

function Events(p: { trace: TraceEvent[]; at: number; selected?: number; jump: (i: number) => void }) {
  const { by, match } = eventIndex(p.trace)
  const [filter, setFilter] = createSignal<EventFilter>({})
  const ids = createMemo(() => match(filter()))
  const cursor = createMemo(() => eventWindow(p.trace, ids(), p.at, p.selected))
  const start = createMemo(() => cursor().start)
  const rows = createMemo(() => ids().slice(start(), start() + eventLimit))
  const current = createMemo(() => cursor().current)
  let list!: HTMLDivElement

  function apply(key: keyof EventFilter, value: string) {
    setFilter({ ...filter(), [key]: value })
    onSettled(() => {
      if (value && ids().length) p.jump(ids()[0])
    })
  }
  function nameFilter(key: "agent" | "step", label: string) {
    const id = createUniqueId()
    const options = createMemo(() => {
      const q = filter()[key]?.toLowerCase() || ""
      const names: string[] = []
      for (const name of by[key].keys()) {
        if (name.toLowerCase().includes(q)) names.push(name)
        if (names.length === 30) break
      }
      return names
    })
    return <>
      <input type="search" aria-label={`Filter events by ${key}`} list={id} placeholder={label}
        value={filter()[key] ?? ""} onInput={e => apply(key, e.currentTarget.value)} />
      <datalist id={id}><For each={options()}>{name => <option value={name} />}</For></datalist>
    </>
  }
  function navigate(e: KeyboardEvent, i: number) {
    const index = e.key === "Home" ? 0 : e.key === "End" ? ids().length - 1
      : e.key === "ArrowUp" ? i - 1 : e.key === "ArrowDown" ? i + 1 : undefined
    if (index == null) return
    e.preventDefault()
    if (ids()[index] == null) return
    p.jump(ids()[index])
    onSettled(() => list.querySelector<HTMLButtonElement>("[aria-current]")?.focus())
  }

  return <div class="sp-events">
    <div class="sp-filters" role="group" aria-label="Filter trace events">
      <input type="number" min="1" aria-label="Filter events by run number" placeholder="Run #"
        value={filter().run ?? ""} onInput={e => apply("run", e.currentTarget.value)} />
      {nameFilter("agent", "Agent ID")}
      {nameFilter("step", "Step name")}
      <select aria-label="Filter events by type" value={filter().type ?? ""} onChange={e => apply("type", e.currentTarget.value)}>
        <option value="">All events</option>
        <For each={[...by.type.keys()]}>{type => <option value={type}>{type}</option>}</For>
      </select>
      <button disabled={!Object.values(filter()).some(Boolean)} onClick={() => setFilter({})}>Clear filters</button>
    </div>
    <Show when={rows().length} fallback={<div class="sp-note" role="status">No matching events. Use exact agent IDs and step names.</div>}>
      <div class="sp-pages">
        <span>Counts at each event can differ from the settled chart.</span>
        <div>
          {count(start() + 1)}–{count(start() + rows().length)} of {count(ids().length)}
          <button aria-label="First event" disabled={current() === ids()[0]} onClick={() => p.jump(ids()[0])}><ChevronsLeft /></button>
          <button aria-label="Previous event" disabled={cursor().previous == null} onClick={() => p.jump(cursor().previous!)}><ChevronLeft /></button>
          <button aria-label="Next event" disabled={cursor().next == null} onClick={() => p.jump(cursor().next!)}><ChevronRight /></button>
          <button aria-label="Last event" disabled={current() === ids().at(-1)} onClick={() => p.jump(ids().at(-1)!)}><ChevronsRight /></button>
        </div>
      </div>
      <div class="sp-list" ref={list} role="group" aria-label="Trace events" aria-description="Up and down step through events. Home and End go to the first and last matches.">
        <For each={rows()}>{(id, i) => {
          const e = p.trace[id]
          const description = [e.run && `Run #${e.run}`, e.pipeline, e.step, e.invocation && `#${e.invocation}`, e.agent, e.detail].filter(Boolean).join(" · ")
          return <button aria-current={current() === id ? "step" : undefined} onClick={() => p.jump(id)}
            onKeyDown={event => navigate(event, start() + i())}>
            <code>{stamp(e.atUs)}</code>
            <strong>{e.type}</strong>
            <span title={description}>{description}</span>
            <span>{count(e.running)} running · {count(e.queued)} queued</span>
          </button>
        }}</For>
      </div>
    </Show>
  </div>
}

function Graph(p: { graph: ReturnType<typeof chart> }) {
  const id = createUniqueId()
  return <>
    <For each={p.graph.ticks}>{v =>
      <div class="sp-grid" style={{ top: `${p.graph.y(v)}%` }}><span>{count(v)}</span></div>
    }</For>
    <svg class="sp-chart" viewBox="0 0 100 100" preserveAspectRatio="none">
      <For each={p.graph.layers}>{layer => {
        const gradient = id + layer.key
        return <g class={`sp-${layer.key}`}>
          <defs><linearGradient id={gradient} x1="0" x2="0" y1="0" y2="1">
            <stop offset="0%" stop-color="currentColor" stop-opacity=".2" />
            <stop offset="100%" stop-color="currentColor" stop-opacity=".02" />
          </linearGradient></defs>
          <path d={layer.area} fill={`url(#${gradient})`} />
          <path d={layer.range} fill="currentColor" opacity=".14" />
          <path d={layer.stroke} fill="none" stroke="currentColor" stroke-linejoin="round" vector-effect="non-scaling-stroke" />
          <path d={layer.samples} fill="none" stroke="currentColor" stroke-dasharray="4 3" vector-effect="non-scaling-stroke" />
        </g>
      }}</For>
    </svg>
  </>
}

export function Playback(p: Props) {
  // The host keys this panel by executed report, not by live editor changes.
  const data = timeline(p.report, p.draft)
  const { trace, points, peak, cutoff, faults, recovery, work } = data
  const total = p.report.durationUs
  const initial = work && !p.report.candidate.truncated ? work : { start: 0, end: total }
  const [at, move] = createSignal(Math.max(initial.start, Math.min(initial.end, peak?.atUs ?? 0)))
  const [view, setView] = createSignal<View>(initial)
  const [playing, play] = createSignal(false)
  const [speed, setSpeed] = createSignal(0)
  const [exact, setExact] = createSignal(false)
  const traceId = createUniqueId()
  const [expanded, expand] = createSignal(false)
  const [selected, select] = createSignal<number>()
  const [search, setSearch] = createSignal("")
  const [page, setPage] = createSignal(0)
  const [hover, preview] = createSignal<{ us: number; lane?: Lane }>()
  const span = () => view().end - view().start
  const time = createMemo(() => stamp(at(), playing() ? span() : undefined))
  const x = (us: number) => `${position(view(), us)}%`
  const current = createMemo(() => data.read(at()))
  const graph = createMemo(() => chart(points, view(), cutoff, exact(), data.max))
  const fleet = createMemo(() => filterLanes(data.lanes, search()))
  const lanes = createMemo(() => fleet().slice(page(), page() + pageSize))
  const bands = createMemo(() => faults.filter(f => f.until > view().start && f.start <= view().end)
    .map(f => ({ ...f, style: { left: x(f.start), right: `${100 - position(view(), f.end)}%` } })))
  const ticks = createMemo(() => {
    if (!span()) return [0]
    const n = span() < 6 ? 1 : 6
    return Array.from({ length: n + 1 }, (_, i) => Math.round(view().start + span() * i / n))
  })
  const tip = createMemo(() => {
    const h = hover()
    if (!h) return
    const { us, lane } = h
    return {
      us, lane, point: data.read(us), activity: lane && data.activity(lane, us),
      faults: faults.filter(f => f.start <= us && us < f.until),
    }
  })

  function seek(us: number, event?: number) {
    play(false)
    preview()
    select(event)
    if (us < view().start || us > view().end) setView(viewport(total, span(), us))
    move(us)
  }
  function jumpFault(fault: typeof faults[number]) {
    const { start, type, target, scope } = fault
    const event = trace.findIndex(e => e.atUs === start && e.type === "fault" &&
      (scope === "agent" ? e.agent === target && e.detail === type : e.detail === `${type} ${target}`))
    if (scope === "agent" || scope === "pool") {
      const lane = data.lanes.findIndex(l => data.targets(l)(fault))
      if (lane >= 0) {
        setSearch("")
        setPage(lane - lane % pageSize)
      }
    }
    seek(start, event < 0 ? undefined : event)
  }
  function fitWork(range: View) {
    seek(Math.max(range.start, Math.min(range.end, at())))
    setView(range)
  }
  function zoom(width: number) {
    play(false)
    preview()
    setView(viewport(total, width, at()))
  }
  function step(direction: number) {
    const i = indexAt(points, at())
    const prev = i - Number(points[i]?.atUs === at())
    const us = direction < 0 ? points[prev]?.atUs ?? 0 : points[i + 1]?.atUs ?? total
    seek(Math.max(view().start, Math.min(view().end, us)))
  }
  function toggle() {
    if (!span()) return
    select()
    preview()
    if (at() === view().end) move(view().start)
    play(!playing())
  }
  function navigate(e: KeyboardEvent) {
    if (e.altKey || e.ctrlKey || e.metaKey) return
    switch (e.key) {
      case "ArrowLeft": case "ArrowDown": step(-1); break
      case "ArrowRight": case "ArrowUp": step(1); break
      case "Home": seek(view().start); break
      case "End": seek(view().end); break
      case " ": if (!e.repeat) toggle(); break
      case "Escape": preview(); break
      default: return
    }
    e.preventDefault()
  }

  createEffect(() => playing() && {
    from: untrack(at), end: view().end, rate: speed() || span() / 30e6,
  }, state => {
    if (!state) return
    const started = performance.now()
    const timer = setInterval(() => {
      const us = Math.min(state.end, state.from + Math.round((performance.now() - started) * state.rate * 1000))
      move(us)
      if (us === state.end) play(false)
    }, 40)
    return () => clearInterval(timer)
  })

  let drag: { id: number; x: number; step?: string } | undefined
  function hit(e: Pointer) {
    const rect = e.currentTarget.getBoundingClientRect()
    const fraction = Math.max(0, Math.min(1, (e.clientX - rect.left) / (rect.width || 1)))
    const row = (e.target as Element).closest<HTMLElement>("[data-sp-row]")
    return { us: view().start + Math.round(span() * fraction), lane: row ? lanes()[Number(row.dataset.spRow)] : undefined }
  }
  function down(e: Pointer) {
    if (e.button || !e.isPrimary) return
    const { us, lane } = hit(e)
    drag = { id: e.pointerId, x: e.clientX, step: lane && data.activity(lane, us)?.command?.step }
    e.currentTarget.setPointerCapture(e.pointerId)
    seek(us)
  }
  function track(e: Pointer) {
    if (!e.isPrimary) return
    if (!drag) preview(hit(e))
    else if (drag.id === e.pointerId) {
      if (Math.abs(e.clientX - drag.x) > 4) drag.step = undefined
      seek(hit(e).us)
    }
  }
  function up(e: Pointer) {
    if (drag?.id !== e.pointerId) return
    const step = drag.step
    drag = undefined
    if (step) p.inspect("step", step)
  }

  const scaleHint = "Time-weighted averages with the minimum–maximum range shaded. Cursor counts use settled readings."
  const peakLabel = peak?.queued ? "queue" : "running"
  return <section class="sp-panel" aria-label="Execution playback">
    <div class="sp-head">
      <h2><Activity />Execution playback</h2>
      <Show when={points.length || trace.length}>
        <div class="sp-key">
          <span><i class="sp-running" />Running <b>{current() ? count(current()!.running) : "—"}</b></span>
          <span><i class="sp-queued" />Queued <b>{current() ? count(current()!.queued) : "—"}</b></span>
          <span class="sp-completed"><CircleCheck />Completed <b>{current() ? count(current()!.completed) : "—"}</b></span>
          <Show when={faults.length}>
            <span class="sp-key-fault"><i class="sp-hatch" /><span title={faults.length === 1 ? faults[0].label : undefined}>{faults.length === 1 ? faults[0].label : "Faults"}</span></span>
          </Show>
        </div>
        <div class="sp-zoom">
          <Show when={graph().interval}>
            <label class="sp-select" title={scaleHint}>
              {exact() ? "Exact" : `${duration(graph().interval)} avg`}<ChevronDown />
              <select aria-label="Chart detail" value={exact() ? "exact" : "average"} onChange={e => setExact(e.currentTarget.value === "exact")}>
                <option value="average">{duration(graph().interval)} average and range</option>
                <option value="exact">Exact steps</option>
              </select>
            </label>
          </Show>
          <button title="Zoom out" aria-label="Zoom out" disabled={span() >= total} onClick={() => zoom(span() * 2)}><ZoomOut /></button>
          <button title="Fit full simulation" aria-label="Fit full simulation" disabled={span() >= total} onClick={() => zoom(total)}>{work ? "Full" : "Fit"}</button>
          <Show when={work}>{range =>
            <button title={`Fit recorded runs · ${stamp(range().start)}–${stamp(range().end)}`}
              disabled={view().start === range().start && view().end === range().end} onClick={() => fitWork(range())}>
              {p.report.candidate.truncated ? "Fit trace" : "Fit work"}
            </button>
          }</Show>
          <button title="Zoom in at cursor" aria-label="Zoom in" disabled={span() <= 6} onClick={() => zoom(Math.max(6, span() / 2))}><ZoomIn /></button>
        </div>
      </Show>
    </div>
    <Show when={points.length || trace.length} fallback={<div class="sp-note">No timeline readings in this report.</div>}>
      <Show when={data.lanes.length > pageSize}>
        <div class="sp-pages">
          <label class="search">
            <Search /><input type="search" aria-label="Filter agent lanes by ID or pool" placeholder="Agent or pool"
              value={search()} onInput={e => { setSearch(e.currentTarget.value); setPage(0) }} />
          </label>
          <div>
            <span role="status">{fleet().length
              ? `Agents ${count(page() + 1)}–${count(page() + lanes().length)} of ${count(fleet().length)}`
              : "No matching agents"}</span>
            <button aria-label="Previous agents" disabled={!page()} onClick={() => setPage(page() - pageSize)}><ChevronLeft /></button>
            <button aria-label="Next agents" disabled={page() + pageSize >= fleet().length} onClick={() => setPage(page() + pageSize)}><ChevronRight /></button>
          </div>
        </div>
      </Show>
      <div class="sp-scene">
        <div class="sp-names">
          <For each={lanes()}>{lane => {
            const active = createMemo(() => data.activity(lane, at()))
            const targets = faults.filter(data.targets(lane))
            const inactive = () => at() >= cutoff ? "No trace" : targets.find(f => f.start <= at() && at() < f.until)?.type ?? "Idle"
            return <div>
              <button aria-label={`Inspect agent ${lane.id}`} title={`Inspect agent ${lane.id}`} onClick={() => p.inspect("agent", lane.id)}>{lane.id}</button>
              <Show when={active()?.command?.step} fallback={<span>{inactive()}</span>}>{name =>
                <button class="sp-step" aria-label={`Inspect step ${name()} on ${lane.id}`} title={`Inspect step ${name()} on ${lane.id}`} onClick={() => p.inspect("step", name())}>
                  <span>{name()}</span>{active()!.count > 1 ? `+${active()!.count - 1}` : <ChevronRight />}
                </button>
              }</Show>
            </div>
          }}</For>
        </div>
        <div class="sp-deck" role="slider" tabindex={0} aria-label="Simulation time" data-precise={span() < 10e6 ? "" : undefined}
          aria-description="Drag to seek. Arrow keys step through timestamps, Home and End go to the edges. Space plays or pauses."
          aria-valuemin={view().start} aria-valuemax={view().end} aria-valuenow={at()}
          aria-valuetext={`${time()}, ${current() ? `${current()!.running} running, ${current()!.queued} queued, ${current()!.completed} completed` : "no reading"}${at() >= cutoff && current() ? `, sample at ${stamp(current()!.atUs)}` : ""}`}
          onKeyDown={navigate} onPointerDown={down} onPointerMove={track} onPointerUp={up}
          onPointerLeave={() => preview()} onPointerCancel={() => { drag = undefined; preview() }}
          onLostPointerCapture={() => { drag = undefined }}>
          <div class="sp-plot" aria-hidden="true">
            <For each={bands()}>{f => <div class="sp-band sp-hatch" style={f.style} />}</For>
            <Graph graph={graph()} />
          </div>
          <For each={lanes()}>{(lane, i) => {
            const path = createMemo(() => busy(lane, view(), cutoff))
            return <div class="sp-lane" data-sp-row={i()} aria-hidden="true">
              <div>
                <For each={bands().filter(data.targets(lane))}>
                  {f => <div class="sp-band sp-hatch" style={f.style} />}
                </For>
                <svg viewBox="0 0 100 1" preserveAspectRatio="none">
                  <path d={path()} fill="currentColor" stroke="currentColor" stroke-width="1" vector-effect="non-scaling-stroke" />
                </svg>
                <Show when={cutoff < view().end}><div class="sp-missing" style={{ left: x(cutoff) }} /></Show>
              </div>
            </div>
          }}</For>
          <div class="sp-headline" aria-hidden="true" style={{ "--sp-x": x(at()) }}>
            <strong style={{ "--sp-edge": `calc(${time().length / 2}ch + 7px)` }}>{time()}</strong>
            <div class="sp-needle">
              <Show when={current()}>{c => <>
                <i class="sp-running" style={{ top: `${graph().y(c().running)}%` }} />
                <i class="sp-queued" style={{ top: `${graph().y(c().queued)}%` }} />
              </>}</Show>
            </div>
          </div>
          <div class="sp-times" aria-hidden="true">
            <For each={ticks()}>{us => <span style={{ left: x(us) }}>{stamp(us, span())}</span>}</For>
          </div>
          <Show when={tip()}>{t =>
            <div class="sp-hover" aria-hidden="true" style={{ "--sp-x": x(t().us) }}>
              <div class="sp-tip" data-left={position(view(), t().us) > 50 ? "" : undefined}>
                <strong>{stamp(t().us, span())}</strong>
                <Show when={t().point} fallback={<span>No reading</span>}>{point => <>
                  <span><i class="sp-running" />Running <b>{count(point().running)}</b></span>
                  <span><i class="sp-queued" />Queued <b>{count(point().queued)}</b></span>
                  <span class="sp-completed"><CircleCheck />Completed <b>{count(point().completed)}</b></span>
                  <Show when={t().us >= cutoff}>Sample at {stamp(point().atUs)}</Show>
                </>}</Show>
                <Show when={t().faults[0]}>{f => <span class="sp-fault"><Zap />{f().label}{t().faults.length > 1 && ` +${t().faults.length - 1}`}</span>}</Show>
                <Show when={t().lane && t().us < cutoff}>
                  <span>{t().lane?.id} · {t().activity?.count || 0} running</span>
                  <Show when={t().activity?.command}>{c => <span>Run #{c().run} · {c().step}</span>}</Show>
                </Show>
                <div>{t().activity?.command ? "Click to inspect step" : "Drag to seek"}</div>
              </div>
            </div>
          }</Show>
        </div>
      </div>
      <Show when={Number.isFinite(cutoff)}>
        <div class="sp-note">{trace.length ? `Trace truncated at ${stamp(cutoff)}. ` : "No detailed trace. "}
          Dashed lines show the last sampled counts. Agent activity is unavailable for that period.
          <Show when={p.report.candidate.maxBacklog > (peak?.queued ?? 0)}>
            {" "}The peak backlog of {count(p.report.candidate.maxBacklog)} falls between readings.
          </Show>
        </div>
      </Show>
      <div class="sp-controls">
        <div class="sp-transport">
          <button title="Previous timestamp" aria-label="Previous timestamp" disabled={at() <= view().start} onClick={() => step(-1)}><StepBack /></button>
          <button class="sp-play" aria-label={playing() ? "Pause" : "Play"} title={playing() ? "Pause" : "Play"} disabled={!span()} onClick={toggle}>
            <Show when={playing()} fallback={<Play />}><Pause /></Show>
          </button>
          <button title="Next timestamp" aria-label="Next timestamp" disabled={at() >= view().end} onClick={() => step(1)}><StepForward /></button>
          <label class="sp-select" title="Playback speed">
            {speed() ? `${speed()}×` : "Auto"}<ChevronDown />
            <select aria-label="Playback speed" value={speed()} onChange={e => setSpeed(+e.currentTarget.value)}>
              <option value={0}>Auto · fit in 30s</option>
              <For each={[1, 5, 10, 30, 60, 120, 600, 3600, 10000, 100000]}>{n => <option value={n}>{n}×</option>}</For>
            </select>
          </label>
          <span class="sp-clock"><strong>{time()}</strong> / {stamp(total)}</span>
        </div>
        <div class="sp-jumps">
          <Show when={peak || faults.length}><span>Jump to</span></Show>
          <Show when={faults.length === 1}>
            <button aria-label={`Jump to fault: ${faults[0].label}`} title={`${faults[0].label} · ${stamp(faults[0].start)}–${stamp(faults[0].end)}`}
              onClick={() => jumpFault(faults[0])}><Zap />Fault</button>
          </Show>
          <Show when={faults.length > 1}>
            <label class="sp-select"><Zap />Fault<ChevronDown />
              <select aria-label="Jump to fault" onChange={e => { jumpFault(faults[+e.currentTarget.value]); e.currentTarget.value = "" }}>
                <option value="" disabled selected>Jump to fault</option>
                <For each={faults}>{(f, i) => <option value={i()}>{stamp(f.start)} · {f.label}</option>}</For>
              </select>
            </label>
          </Show>
          <Show when={peak}>
            <button aria-label={`Jump to ${peakLabel} peak`} title={`Highest recorded ${peakLabel} count · ${stamp(peak.atUs)}`}
              onClick={() => seek(peak.atUs)}><Mountain />Peak</button>
          </Show>
          <Show when={recovery != null}>
            <button aria-label="Jump to recovery" title={`Queue recovered · ${stamp(recovery!)}`} onClick={() => seek(recovery!)}>
              <CircleCheck />Recovery
            </button>
          </Show>
        </div>
        <Show when={trace.length}>
          <button class="sp-trace" aria-expanded={expanded() ? "true" : "false"} aria-controls={traceId}
            onClick={() => { play(false); expand(!expanded()) }}>
            <ListTree />Trace <small>{count(trace.length)}</small><ChevronDown />
          </button>
        </Show>
      </div>
      <div id={traceId} hidden={!expanded()}>
        <Show when={expanded()}>
          <Events trace={trace} at={at()} selected={selected()} jump={i => seek(trace[i].atUs, i)} />
        </Show>
      </div>
    </Show>
  </section>
}
