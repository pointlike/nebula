import { createEffect, createMemo, createSignal, For, onSettled, Show, untrack } from "solid-js"
import { ChevronDown, ListTree, Pause, Play, StepBack, StepForward } from "@lucide/solid"
import { duration } from "./model"
import { number } from "./InsightUI"
import type { Draft, Point, Result, TraceEvent } from "./simulation"

// Seek to the last match, including simultaneous events. Explicit event steps
// override the time cursor, so even zero-duration transitions can be inspected.
function lastAt(n: number, before: (i: number) => boolean) {
  let lo = 0, hi = n
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (before(mid)) lo = mid + 1
    else hi = mid
  }
  return lo - 1
}

function clock(us: number) {
  const part = (scale: number) => String(Math.floor(us / scale) % 60).padStart(2, "0")
  const sub = String(us % 1e6).padStart(6, "0").replace(/0{1,3}$/, "")
  return `${Math.floor(us / 3600e6)}:${part(60e6)}:${part(1e6)}.${sub}`
}

// Include planned faults even if the bounded trace ended before their onset.
function offset(s: string) {
  const units: Record<string, number> = { ns: 0.001, us: 1, µs: 1, μs: 1, ms: 1000, s: 1e6, m: 60e6, h: 3600e6 }
  let us = 0
  for (const [, value, unit] of s.matchAll(/([\d.]+)([a-zµμ]+)/g)) us += Number(value) * units[unit]
  return Math.round(us)
}

function graph(points: Point[], start: number, end: number) {
  const max = points.reduce((m,p) => Math.max(m,p.running,p.queued), 1)
  const x = (us: number) => Math.round((us - start) / (end - start) * 1000)
  function path(key: "queued" | "running") {
    let line = "M0 120", prev = 0
    for (const p of points) {
      if (p.atUs > end) break
      if (p[key] === prev) continue
      prev = p[key]
      line += `H${Math.max(0, x(p.atUs))}V${Math.round(120 * (1 - prev / max))}`
    }
    return line + "H1000"
  }
  return { max, running: path("running"), queued: path("queued") }
}

function describe(e: TraceEvent) {
  return [e.run && `Run #${e.run}`, e.pipeline, e.step, e.invocation && `#${e.invocation}`, e.agent, e.detail].filter(Boolean).join(" · ")
}

function agentOptions(trace: TraceEvent[]) {
  const agents = new Set<string>()
  for (const e of trace) {
    if (e.agent) agents.add(e.agent)
    if (agents.size === 100) break
  }
  return [...agents]
}

export function Playback(p: { result: Result; durationUs: number; faults: Draft["faults"] }) {
  const trace = p.result.trace || [], series = p.result.series || []
  const cutoff = trace.at(-1)?.atUs ?? -1
  // Plot the settled state, not the queue between two simultaneous grants.
  // The event inspector retains every transition. Sampled totals cover the
  // rest of the window after the trace cap.
  const points: Point[] = [
    ...trace.filter((e, i) => e.atUs !== trace[i + 1]?.atUs),
    ...series.filter(s => s.atUs > cutoff),
  ]
  const faults = p.faults.map(f => ({ ...f, us: offset(f.at) })).filter(f => f.us < p.durationUs).sort((a,b) => a.us - b.us)
  // A fault starting at zero can be hours away from a short build burst.
  // Fit to work, and zoom back out when seeking an earlier control event.
  const first = trace.find(e => e.run)?.atUs ?? 0
  let last = first
  for (const e of trace) if (e.run) last = e.atUs
  const canFit = last > first && last - first < p.durationUs * 0.9
  const initiallyFit = canFit && !p.result.truncated
  const [fit, setFit] = createSignal(initiallyFit)
  const start = () => fit() ? first : 0
  const end = () => fit() ? last : p.durationUs
  const span = () => end() - start()
  const chart = createMemo(() => graph(points, start(), end()))
  const [cursor, setCursor] = createSignal<{ us: number; index?: number }>({ us: initiallyFit ? first : 0 })
  const [playing, play] = createSignal(false)
  const [speed, setSpeed] = createSignal(0)
  const [inspect, setInspect] = createSignal(false)
  const [run, setRun] = createSignal("")
  const [agent, setAgent] = createSignal("")
  const matches = createMemo(() => {
    const id = run() ? Number(run()) : undefined, worker = agent()
    const indices: number[] = []
    trace.forEach((e,i) => {
      if ((id === undefined || e.run === id) && (!worker || e.agent === worker)) indices.push(i)
    })
    return indices
  })
  const at = () => cursor().us
  const index = createMemo(() => cursor().index ?? lastAt(trace.length, i => trace[i].atUs <= at()))
  const position = createMemo(() => lastAt(matches().length, i => matches()[i] <= index()))
  const firstVisible = createMemo(() => Math.max(0, Math.min(matches().length - 7, position() - 3)))
  const current = createMemo(() => at() > cutoff ? points[lastAt(points.length, i => points[i].atUs <= at())] : trace[index()])
  const previous = () => position() - Number(matches()[position()] === index() && trace[index()]?.atUs === at())
  function seek(us: number, index?: number) {
    play(false)
    if (us < start() || us > end()) setFit(false)
    setCursor({ us, index })
  }
  function jump(index: number) {
    if (trace[index]) seek(trace[index].atUs, index)
  }
  function filter(run: string, agent: string) {
    setRun(run)
    setAgent(agent)
    onSettled(() => jump(matches()[0]))
  }
  function jumpFault(i: number) {
    const f = faults[i]
    if (!f) return
    setRun("")
    setAgent("")
    setInspect(true)
    const idx = trace.findIndex(e => e.atUs === f.us && e.type === "fault" &&
      (e.detail === `${f.type} ${f.target}` || e.detail === f.type && e.agent === f.target))
    seek(f.us, idx < 0 ? undefined : idx)
  }
  createEffect(() => playing() && { scale: speed() || span() / 20e6, initial: untrack(at) }, playback => {
    if (!playback) return
    const { initial, scale } = playback
    const started = performance.now()
    const timer = setInterval(() => {
      const next = Math.min(end(), initial + Math.round((performance.now() - started) * scale * 1000))
      setCursor({ us: next })
      if (next === end()) play(false)
    }, 40)
    return () => clearInterval(timer)
  })
  return <section class="sheet trend sim-playback" aria-label="Simulation playback">
    <div class="trend-title">
      <h3>Playback</h3>
      <time>Virtual time <strong>{clock(at())}</strong></time>
    </div>
    <Show when={points.length} fallback={<p>No timeline samples.</p>}>
      <div class="trend-key">
        <span><i class="sim-running" />Running <strong>{number(current()?.running || 0)}</strong></span>
        <span><i class="sim-queued" />Queued <strong>{number(current()?.queued || 0)}</strong></span>
        <Show when={faults.length}><span><i style={{ background: "var(--red)" }} />Fault start</span></Show>
        <Show when={canFit}><label><input type="checkbox" checked={fit()} onChange={e => {
          const fit = e.currentTarget.checked
          setFit(fit)
          play(false)
          if (fit) setCursor({ us: Math.max(first, Math.min(last, at())) })
        }} />Fit to runs</label></Show>
      </div>
      <div class="trend-grid">
        <div class="y-axis"><span>{number(chart().max)}</span><span>0</span></div>
        <div class="plot">
          <svg viewBox="0 0 1000 120" preserveAspectRatio="none" fill="none" aria-hidden="true">
            <path d="M0 0H1000 M0 30H1000 M0 60H1000 M0 90H1000 M0 120H1000" stroke="var(--edge)" vector-effect="non-scaling-stroke" />
            <path d={chart().running} stroke="var(--accent)" vector-effect="non-scaling-stroke" />
            <path d={chart().queued} stroke="var(--blue)" stroke-dasharray="6 3" vector-effect="non-scaling-stroke" />
            <path d={faults.filter(f => f.us >= start() && f.us <= end()).map(f => `M${(f.us - start()) * 1000 / span()} 0v120`).join("")}
              stroke="var(--red)" stroke-dasharray="4 4" vector-effect="non-scaling-stroke" />
          </svg>
          <div class="crosshair" style={{ left: `${100 * (at() - start()) / span()}%` }} />
          <input type="range" min={start()} max={end()} value={at()} aria-label="Virtual time"
            title="Drag to seek. Use the left and right arrow keys to step through events."
            aria-valuetext={`${clock(at())}, ${current()?.running || 0} running, ${current()?.queued || 0} queued`}
            onKeyDown={e => {
              if (!matches().length || (e.key !== "ArrowLeft" && e.key !== "ArrowRight")) return
              e.preventDefault()
              const next = e.key === "ArrowLeft" ? previous() : position() + 1
              if (next < 0) seek(start())
              else if (next >= matches().length) seek(end())
              else jump(matches()[next])
            }}
            onInput={e => seek(e.currentTarget.valueAsNumber)} />
        </div>
        <div class="x-axis">
          <span>{clock(start())}</span>
          <span class="sim-seek">Drag to seek<Show when={matches().length}> · Use arrow keys to step through events</Show></span>
          <span>{clock(end())}</span>
        </div>
      </div>
      <div class="sim-transport">
        <button class="icon" aria-label="Previous event" title="Previous event" disabled={previous() < 0} onClick={() => jump(matches()[previous()])}><StepBack /></button>
        <button class="primary" onClick={() => {
          if (at() === end()) seek(start())
          play(!playing())
        }}><Show when={playing()} fallback={<><Play />Play</>}><Pause />Pause</Show></button>
        <button class="icon" aria-label="Next event" title="Next event" disabled={position() + 1 >= matches().length}
          onClick={() => jump(matches()[position() + 1])}><StepForward /></button>
        <select aria-label="Playback speed" value={speed()} onChange={e => setSpeed(+e.currentTarget.value)}>
          <option value="0">Fit in 20s</option>
          <For each={[1, 10, 100, 1000, 10000, 100000]}>{n => <option value={n}>{number(n)}×</option>}</For>
        </select>
        <Show when={faults.length}>
          <select aria-label="Jump to fault" onChange={e => {
            if (e.currentTarget.value) jumpFault(+e.currentTarget.value)
            e.currentTarget.value = ""
          }}>
            <option value="">Jump to fault…</option>
            <For each={faults}>{(f,i) => <option value={i()}>{f.at} · {f.type} {f.target}</option>}</For>
          </select>
        </Show>
        <Show when={trace.length}>
          <button class="sim-trace-toggle" aria-expanded={inspect() ? "true" : "false"} onClick={() => {
            if (inspect()) { setRun(""); setAgent("") }
            setInspect(!inspect())
          }}><ListTree />{inspect() ? "Hide trace" : "Inspect trace"} <small>{number(trace.length)}</small><ChevronDown /></button>
        </Show>
      </div>
      <Show when={p.result.truncated}><p>Trace truncated at {duration(cutoff)}. Later values use sampled totals.</p></Show>
      <Show when={!trace.length}><p>Only sampled totals are available for this window.</p></Show>
      <Show when={inspect() && trace.length}>
        <div class="sim-transport sim-filters" role="group" aria-label="Filter trace">
          <label class="search"><input aria-label="Inspect run number" type="number" min="1" placeholder="Run number"
            value={run()} onChange={e => filter(e.currentTarget.value, "")} /></label>
          <span>or</span>
          <label class="search"><input aria-label="Inspect agent" type="search" placeholder="Agent ID" list="sim-agents" value={agent()}
            onChange={e => filter("", e.currentTarget.value)} /></label>
          <datalist id="sim-agents"><For each={agentOptions(trace)}>{id => <option value={id} />}</For></datalist>
          <Show when={run() || agent()}><button class="link" onClick={() => filter("", "")}>Clear filter</button></Show>
        </div>
        <p class="hint"><Show when={matches().length}>
          <strong>{position() < 0 ? "Before first event" : `Event ${number(position() + 1)} of ${number(matches().length)}`}</strong> ·{" "}
        </Show>Run numbers are local to this simulation.</p>
        <div class="sim-events">
          <For each={matches().slice(firstVisible(), firstVisible() + 7)} fallback={<p role="status">No matching events in the trace.</p>}>{i => {
            const e = trace[i]
            return <button aria-current={matches()[position()] === i ? "step" : undefined} onClick={() => jump(i)}>
              <code>{clock(e.atUs)}</code><strong>{e.type}</strong><span>{describe(e)}</span>
            </button>
          }}</For>
        </div>
      </Show>
    </Show>
  </section>
}
