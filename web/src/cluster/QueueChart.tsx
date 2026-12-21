import { createMemo, createSignal, For, Show } from "solid-js"
import { ChevronDown, Timer } from "@lucide/solid"
import { dateTime, duration, label } from "../model"
import { queueHref, type Queue, type Snapshot } from "./types"
import { estimate } from "./capacity"

const series = ["running", "queued"] as const
const minutes = new Intl.DateTimeFormat("en-GB", { hour: "2-digit", minute: "2-digit" })
const seconds = new Intl.DateTimeFormat("en-GB", { hour: "2-digit", minute: "2-digit", second: "2-digit" })

function ActivityPlot(p: { history: Snapshot["history"] }) {
  const [cursor, inspect] = createSignal<number>()
  const last = () => p.history.length - 1
  const start = () => p.history[0]?.at ?? 0
  const span = () => (p.history[last()]?.at ?? 0) - start()
  const stamp = (at: number) => (span() >= 4 * 60e6 ? minutes : seconds).format(at / 1000)
  const tick = createMemo(() => Math.max(1, Math.ceil(p.history.reduce((max, point) =>
    Math.max(max, point.running, point.queued), 0) / 4)))
  const x = (at: number) => span() ? 100 * (at - start()) / span() : 50
  const y = (n: number) => 100 - 25 * n / tick()

  // Keep the inspected time as new samples arrive and the window slides.
  const index = createMemo(() => {
    const at = cursor()
    if (at == null) return last()
    let lo = 0, hi = last()
    while (lo < hi) {
      const mid = (lo + hi) >> 1
      if (at > (p.history[mid].at + p.history[mid + 1].at) / 2) lo = mid + 1
      else hi = mid
    }
    return lo
  })
  const sample = () => p.history[index()]
  function move(e: PointerEvent & { currentTarget: HTMLDivElement }) {
    const box = e.currentTarget.getBoundingClientRect()
    inspect(start() + span() * (e.clientX - box.left) / box.width)
  }
  function navigate(e: KeyboardEvent) {
    switch (e.key) {
      case "ArrowLeft": case "ArrowDown": inspect(p.history[Math.max(0, index() - 1)].at); break
      case "ArrowRight": case "ArrowUp": inspect(p.history[Math.min(last(), index() + 1)].at); break
      case "Home": inspect(start()); break
      case "End": inspect(p.history[last()].at); break
      case "Escape":
        if (cursor() == null) return
        inspect(undefined)
        break
      default: return
    }
    e.preventDefault()
  }
  return <Show when={sample()} fallback={<p class="q-empty">No activity recorded yet.</p>}>{point =>
    <div class="q-graph">
      <div class="q-scale" aria-hidden="true"><For each={[4, 3, 2, 1, 0]}>{n => <span>{n * tick()}</span>}</For></div>
      <div class="q-plot" role="slider" tabindex={0} aria-label="Step activity over time"
        aria-description="Use the left and right arrow keys to inspect each sample."
        aria-valuemin={0} aria-valuemax={last()} aria-valuenow={index()}
        aria-valuetext={`${dateTime(point().at)}, ${point().running} running, ${point().queued} queued`}
        onKeyDown={navigate} onFocus={() => inspect(cursor() ?? point().at)} onBlur={() => inspect(undefined)}
        onPointerMove={move} onPointerDown={move} onPointerLeave={e => { if (e.pointerType === "mouse") inspect(undefined) }}>
        <div class="q-grid" aria-hidden="true"><i /><i /><i /><i /><i /></div>
        <Show when={span() > 0}>
          <svg aria-hidden="true" viewBox="0 0 100 100" preserveAspectRatio="none">
            <For each={series}>{key => {
              const line = createMemo(() => p.history.map((s, index) =>
                index ? `H${x(s.at)}V${y(s[key])}` : `M0 ${y(s[key])}`).join(""))
              return <g class={`q-${key}`}>
                <Show when={key === "running"}>
                  <path d={`${line()}V100H0Z`} fill="currentColor" opacity=".1" />
                </Show>
                <path d={line()} stroke="currentColor" stroke-width="1.8" fill="none"
                  vector-effect="non-scaling-stroke" stroke-linejoin="round" />
              </g>
            }}</For>
          </svg>
        </Show>
        <div class="q-times" aria-hidden="true">
          <For each={span() < 1e6 ? [0] : span() < 4e6 ? [0, 4] : [0, 1, 2, 3, 4]}>
            {n => <span>{stamp(start() + span() * n / 4)}</span>}
          </For>
        </div>
        <div class="q-cursor" aria-hidden="true" style={{ "--x": `${x(point().at)}%` }}
          data-equal={point().running === point().queued ? "" : undefined}>
          <For each={series}>{key => <i class={`q-${key}`} style={{ top: `${y(point()[key])}%` }} />}</For>
          <Show when={cursor() != null}>
            <div class="q-guide" />
            <div class="q-tip" data-left={x(point().at) > 50 ? "" : undefined}>
              <strong>{seconds.format(point().at / 1000)}</strong>
              <For each={series}>{key => <span><i class={`q-${key}`} />{label(key)} <b>{point()[key]}</b></span>}</For>
            </div>
          </Show>
        </div>
      </div>
    </div>
  }</Show>
}

export function QueueActivity(p: { history: Snapshot["history"] }) {
  const [minutes, setMinutes] = createSignal(30)
  const points = createMemo(() => {
    const cutoff = (p.history.at(-1)?.at ?? 0) - minutes() * 60e6
    return p.history.filter(s => s.at >= cutoff)
  })
  const observed = () => (points().at(-1)?.at ?? 0) - (points()[0]?.at ?? 0)
  return <section class="q-chart" aria-label="All queues">
    <div class="q-bar">
      <h2>Step activity</h2>
      <span>{observed() ? `${duration(observed(), true)} observed` : "Collecting samples…"}</span>
      <div class="q-legend">
        <For each={series}>{key => <span><i class={`q-${key}`} />{label(key)}</span>}</For>
        <label class="cx-filter">Last {minutes()} minutes<ChevronDown />
          <select aria-label="Activity window" value={minutes()} onChange={e => setMinutes(Number(e.currentTarget.value))}>
            <For each={[5, 15, 30]}>{n => <option value={n}>Last {n} minutes</option>}</For>
          </select>
        </label>
      </div>
    </div>
    <ActivityPlot history={points()} />
  </section>
}

export function QueueChart(p: { queue: Queue; history: Snapshot["history"]; capacity?: Snapshot["capacity"] }) {
  const span = () => (p.history.at(-1)?.at ?? 0) - (p.history[0]?.at ?? 0)
  return <section class="sheet q-chart">
    <div class="q-bar">
      <h2>Step activity</h2>
      <Show when={span() > 0}><span>Last {duration(span(), true)}</span></Show>
      <div class="q-legend">
        <For each={series}>{key =>
          <a href={queueHref(p.queue.name, key)} title={`View steps ${key} now`}><i class={`q-${key}`} />{label(key)}
            <strong>{key === "queued" ? p.queue.waiting : p.queue.running}</strong>
          </a>
        }</For>
      </div>
    </div>
    <ActivityPlot history={p.history} />
    <Show when={!p.queue.paused && (p.queue.waiting || p.queue.running)}>
      <div class="q-outlook">
        <Timer aria-hidden="true" />
        <div>
          <Show when={p.queue.waiting}>
            <span>Next start <strong>{estimate(p.capacity?.nextStartUs) || "unknown"}</strong></span>
          </Show>
          <span>Queue clears <strong>{estimate(p.capacity?.drainUs) || "unknown"}</strong></span>
          <p>Estimates assume no new work. Steps without timing data keep their slots.</p>
        </div>
      </div>
    </Show>
  </section>
}
