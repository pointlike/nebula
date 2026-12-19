import { createMemo, createSignal, For, onSettled, Show } from "solid-js"
import { ChevronDown, ChevronRight, Focus, Layers, LocateFixed, Maximize, Minus, Plus, Workflow, Zap } from "@lucide/solid"
import { deadline, duration, elapsed, label, queuedSince, scheduleKind, stepNote, stepStatus, stepTitle, time, Selection, Status, Step } from "./model"
import { layout } from "./graphLayout"

function groupSummary(steps: Step[], run: Selection["run"]) {
  const states = steps.map(s => {
    const state = stepStatus(s, run)
    return state === "ready" || state === "dispatched" ? "queued" : state
  })
  const status = ["failed", "unknown", "running", "queued", "waiting"].find(s => states.includes(s))
    ?? states.find(s => s !== "passed" && s !== "reused") ?? (states.includes("reused") ? "reused" : "passed")
  const count = states.filter(s => s === status).length
  const total = count === steps.length ? String(count) : `${count} of ${steps.length}`
  const caption = `${total} ${label(status).toLowerCase()}`
  let timing: string | undefined
  if (status !== "reused" && count === steps.length && steps.every(s => s.startedAt && s.endedAt)) {
    const span = Math.max(...steps.map(s => s.endedAt!)) - Math.min(...steps.map(s => s.startedAt!))
    timing = duration(span)
  }
  return { status, caption, timing, target: steps[states.indexOf(status)] }
}

type Viewport = { x: number; y: number; zoom?: number }

export function Graph(p: Selection & { focus: number; loading: boolean; follow: boolean; toggleFollow: () => void }) {
  let canvas!: HTMLDivElement
  const [bounds, setBounds] = createSignal({ w: 0, h: 0 })
  const vertical = createMemo(() => bounds().w < 545)
  const compact = createMemo(() => bounds().w < 805 || bounds().h < 410)
  const [toggled, toggle] = createSignal(new Set<number>())
  const [hovered, highlight] = createSignal<number>()
  function fold(id: number) {
    highlight()
    const next = new Set(toggled())
    if (!next.delete(id)) next.add(id)
    toggle(next)
    // Keep the control and its members in view without pinning a different step.
    onSettled(() => { setView(reveal(view(), id)) })
  }
  const dag = createMemo(() => layout(p.nodes, vertical(), compact(), toggled()))
  const connected = createMemo(() => {
    const graph = dag(), id = hovered()
    return graph.adjacent.get(id && graph.positions.has(id) ? id : p.selected ?? 0)
  })
  const fitScale = () => Math.min(1, Math.max(1, bounds().w - 38) / dag().width,
    Math.max(1, bounds().h - 88) / dag().height)
  const autoScale = () => {
    const expanded = !vertical() && dag().groups.some(g => toggled().has(g.id))
    return Math.max(expanded ? .95 : .82, fitScale())
  }
  const center = (id: number, z: number, includeGroup = false) => {
    const graph = dag(), card = graph.positions.get(id)
    if (!card) return
    const frame = includeGroup && card.frame
    const box = frame && frame.height * z <= bounds().h - 84 && frame.width * z <= bounds().w - 20 ? frame : card
    return {
      x: (graph.width / 2 - box.x - box.width / 2) * z,
      y: (graph.height / 2 - box.y - box.height / 2) * z,
      width: box.width * z, height: box.height * z,
    }
  }

  // At overview zoom a long chain can fit but not be read. Focus brings
  // a step back to reading size and only pans axes that would clip it.
  function reveal(position: Viewport, id?: number, force = false): Viewport {
    const { w, h } = bounds(), graph = dag()
    if (!id || !w || !h) return position
    const zoom = position.zoom && position.zoom < .6 ? undefined : position.zoom
    const z = zoom ?? autoScale(), target = center(id, z, !force)
    if (!target) return position
    const dx = (w - target.width) / 2, dy = (h - target.height) / 2
    const clippedX = Math.abs(position.x - target.x) > dx - 10
    const clippedY = position.y - target.y < 24 - dy || position.y - target.y > dy - 48
    const pan = (offset: number, center: number, clipped: boolean, limit: number) => {
      if (limit <= 0) return 0
      if (force) return center
      return clipped ? Math.min(limit, Math.max(-limit, center)) : offset
    }
    const x = pan(position.x, target.x, clippedX, (graph.width * z - w) / 2 + 24)
    const y = pan(position.y, target.y, clippedY, (graph.height * z - h) / 2 + 52)
    return { x, y, zoom }
  }
  // Manual pan/zoom overrides the derived viewport until the selected
  // invocation, topology or available space changes.
  const [view, setView] = createSignal<Viewport>(previous => {
    void p.focus
    return reveal(previous ?? { x: 0, y: 0 }, p.selected)
  })
  const scale = createMemo(() => view().zoom ?? autoScale())
  function note(node: Step) {
    const at = deadline(node.deadline)
    if (at && node.status === "waiting" && (node.kind === "step" || node.kind === "timer")) {
      return `${node.kind === "timer" ? "Due" : scheduleKind(node.history?.at(-1) ?? node)} ${time(at)}`
    }
    const detail = stepNote(node, p.run)
    if (detail) return detail
    if (node.kind === "join" || node.kind === "pipeline") return label(node.kind)
    if (node.cache?.status === "hit") return "Cached"
  }
  function fit() {
    setView({ x: 0, y: 0, zoom: fitScale() })
  }
  function magnify(ratio: number, x?: number, y?: number) {
    const z = Math.max(Math.min(.25, fitScale()), Math.min(2, scale() * ratio))
    if (x === undefined || y === undefined) {
      const target = center(p.selected || 0, scale())
      x = target && Math.abs(view().x - target.x) < bounds().w / 2 ? view().x - target.x : 0
      y = target && Math.abs(view().y - target.y) < bounds().h / 2 ? view().y - target.y : 0
    }
    const delta = z / scale()
    setView({ x: x + (view().x - x) * delta, y: y + (view().y - y) * delta, zoom: z })
  }
  onSettled(() => {
    const observer = new ResizeObserver(([entry]) => {
      const { width: w, height: h } = entry.contentRect
      if (w && h) setBounds({ w, h })
    })
    observer.observe(canvas)
    return () => observer.disconnect()
  })
  let drag: { x: number; y: number } | undefined
  return <div class={vertical() ? "canvas vertical" : "canvas"} ref={canvas} role="region" aria-label="Execution graph"
    onWheel={e => {
      e.preventDefault()
      const rect = canvas.getBoundingClientRect()
      magnify(Math.exp(-e.deltaY * .002), e.clientX - rect.x - rect.width / 2, e.clientY - rect.y - rect.height / 2 + 16)
    }}
    onPointerDown={e => {
      if (e.button || !e.isPrimary || (e.target as Element).closest("button")) return
      canvas.setPointerCapture(e.pointerId)
      drag = { x: e.clientX - view().x, y: e.clientY - view().y }
    }}
    onPointerMove={e => drag && setView({ zoom: view().zoom, x: e.clientX - drag.x, y: e.clientY - drag.y })}
    onLostPointerCapture={() => drag = undefined}>
    <Show when={p.nodes.length} fallback={<div class="blank">{p.loading ? "Loading steps…" : "No steps recorded"}</div>}>
      <div class="plane" style={{
        transform: `translate(${view().x - dag().width * scale() / 2}px,${view().y - dag().height * scale() / 2 - 16}px) scale(${scale()})`,
      }}>
        <svg width={dag().width} height={dag().height} aria-hidden="true">
          <g transform={vertical() ? "matrix(0 1 1 0 0 0)" : undefined}>
            <path d={dag().paths.data} />
            <path class="control" d={dag().paths.control} />
            <g class="connected">
              <path d={connected()?.data} />
              <path class="control" d={connected()?.control} />
            </g>
          </g>
        </svg>
        <For each={dag().groups}>{group =>
          <div class="parallel-group"
            style={{ left: `${group.x}px`, top: `${group.y}px`, width: `${group.width}px`, height: `${group.height}px` }}>
            <button aria-expanded="true" title={`Collapse ${group.label}`} onClick={() => fold(group.id)}
              onFocus={e => { if (e.currentTarget.matches(":focus-visible")) setView(reveal(view(), group.id, true)) }}>
              <Workflow /><strong>{group.label}</strong><ChevronDown />
            </button>
          </div>
        }</For>
        <For each={dag().cards} keyed={card => card.node.id}>{card => {
          const members = () => card().members
          const group = createMemo(() => {
            const steps = members()
            return steps && groupSummary(steps, p.run)
          })
          const node = () => members()?.find(n => n.id === p.selected) ?? group()?.target ?? card().node
          const status = () => group()?.status ?? stepStatus(node(), p.run)
          const name = () => card().label ?? node().name
          const caption = createMemo(() => group()?.caption ?? note(node()))
          const timing = createMemo(() => {
            if (caption()) return group()?.timing
            const step = node()
            const queued = queuedSince(step, p.run)
            if (queued) return duration(p.now - queued, true)
            if (!step.startedAt) return
            const value = elapsed(step, step.endedAt || p.now)
            if (value !== "—") return value
          })
          const title = () => members()?.map(n => `#${n.id} ${stepTitle(n, p.run)}`).join("\n") ?? stepTitle(node(), p.run)
          const description = () => {
            const batch = group()
            const step = `#${node().id} ${stepTitle(node(), p.run)}`
            return batch ? `${name()}, ${batch.caption}${batch.timing ? ` · ${batch.timing}` : ""}. Inspect ${step}` : step
          }
          const focus = (e: FocusEvent & { currentTarget: HTMLButtonElement }) => {
            if (e.currentTarget.matches(":focus-visible")) {
              highlight()
              setView(reveal(view(), node().id))
            }
          }
          return <div class="node-box" data-state={status()} data-selected={p.selected === node().id}
            onPointerEnter={e => { if (e.pointerType === "mouse") highlight(node().id) }} onPointerLeave={() => highlight()}
            style={{ left: `${card().x}px`, top: `${card().y}px`, width: `${card().width}px`, height: `${card().height}px` }}>
            <button class="node" aria-pressed={p.selected === node().id ? "true" : "false"} title={title()}
              aria-label={description()}
              onFocus={focus} onClick={() => p.select(node().id)}>
              <span class="node-title"><Status value={status()} /><strong>{name()}</strong></span>
              <span class="node-meta">
                <Show when={!group() && !node().reusedFrom && node().cache?.status === "hit"}><Zap /></Show>
                <span>{caption() ?? label(status())}</span>
                <Show when={timing()}>{value => <><span>·</span><span>{value()}</span></>}</Show>
              </span>
            </button>
            <Show when={members()}>
              <button class="parallel" aria-expanded="false" title={`Expand ${name()}`} onFocus={focus}
                onClick={() => fold(card().node.id)}><Layers /><ChevronRight /></button>
            </Show>
          </div>
        }}</For>
      </div>
      <div class="zoom">
        <button title="Zoom out" onClick={() => magnify(.8)}><Minus /></button>
        <button title="Actual size" onClick={() => magnify(1 / scale())}>{Math.round(scale() * 100)}%</button>
        <button title="Zoom in" disabled={scale() >= 2} onClick={() => magnify(1.25)}><Plus /></button>
        <button title="Fit graph" onClick={fit}><Maximize /></button>
        <button title="Center selected step" disabled={!p.selected} onClick={() => setView(reveal(view(), p.selected, true))}><Focus /></button>
      </div>
      <Show when={p.run.status === "running" || p.run.status === "waiting"} fallback={
        <div class="legend"><i />Data<i class="dashed" />Control</div>
      }>
        <button class="graph-follow" aria-pressed={p.follow ? "true" : "false"} onClick={p.toggleFollow}><LocateFixed />{p.follow ? "Following" : "Follow"}</button>
      </Show>
    </Show>
  </div>
}
