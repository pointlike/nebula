import { createEffect, createMemo, createSignal, For, onSettled, Show, untrack } from "solid-js"
import { Maximize, Minus, Plus, Zap } from "@lucide/solid"
import { deadline, elapsed, label, scheduleKind, stepNote, stepStatus, stepTitle, time, Selection, Status, Step, StepIcon } from "./model"

// IDs are in topological order. Assign each invocation to the first column
// after its dependencies, then center the columns on a common axis.
function layout(nodes: Step[], vertical: boolean) {
  const width = vertical ? 166 : 196, height = vertical ? 57 : 76
  const column = vertical ? height + 27 : width + 74, row = vertical ? width + 20 : height + 56
  const positions = new Map<number, { x: number; y: number; node: Step }>()
  const counts: number[] = []
  const edges: { from: number; to: number; control: boolean }[] = []
  for (const node of nodes) {
    let x = 0
    for (const control of [false, true]) {
      for (const id of (control ? node.control : node.data) || []) {
        const from = positions.get(id)
        if (!from) continue
        x = Math.max(x, from.x + 1)
        edges.push({ from: id, to: node.id, control })
      }
    }
    const y = counts[x] || 0
    positions.set(node.id, { x, y, node })
    counts[x] = y + 1
  }
  const rows = counts.reduce((max, count) => Math.max(max, count), 1)
  for (const pos of positions.values()) {
    pos.y = (pos.y + (rows - counts[pos.x]) / 2) * row
    pos.x *= column
  }
  const paths = edges.map(({ from, to, control }) => {
    const a = positions.get(from)!, b = positions.get(to)!
    const x = a.x + (vertical ? height : width), y = a.y + (vertical ? width : height) / 2
    const end = b.y + (vertical ? width : height) / 2
    const mid = (x + b.x) / 2
    const margin = (column - (vertical ? height : width)) / 3
    // Route skip-level edges outside the intermediate cards.
    const d = b.x - a.x <= column
      ? `M${x} ${y} C${mid} ${y},${mid} ${end},${b.x} ${end}`
      : `M${x} ${y} Q${x + margin} ${y} ${x + margin} -16 L${b.x - margin} -16 Q${b.x - margin} ${end} ${b.x} ${end}`
    return { d, control, from, to }
  })
  const cards = [...positions.values()]
  if (vertical) {
    for (const pos of cards) [pos.x, pos.y] = [pos.y, pos.x]
  }
  const depth = Math.max(0, counts.length - 1) * column, breadth = (rows - 1) * row
  return {
    cards, paths, width: (vertical ? breadth : depth) + width, height: (vertical ? depth : breadth) + height,
    cardWidth: width, cardHeight: height,
  }
}

export function Graph(p: Selection & { focus?: number }) {
  let canvas!: HTMLDivElement
  const [bounds, setBounds] = createSignal({ w: 0, h: 0 })
  const [pan, setPan] = createSignal({ x: 0, y: 0 })
  const [zoom, setZoom] = createSignal<number>()
  const vertical = createMemo(() => bounds().w < 650)
  const dag = createMemo(() => layout(p.nodes, vertical()))
  const scale = () => zoom() ?? Math.max(.32, Math.min(1,
    (bounds().w - (vertical() ? 28 : 68)) / dag().width, (bounds().h - (vertical() ? 65 : 96)) / dag().height))
  // An explicit jump (including a parent link) can land outside the fitted
  // viewport on a wide graph. Leave manual pan and zoom alone afterwards.
  createEffect(() => {
    const id = p.focus, graph = dag(), { w, h } = bounds()
    if (!id || !w || !h) return
    const card = graph.cards.find(c => c.node.id === id)
    if (!card) return
    const z = untrack(scale), position = untrack(pan)
    const x = (graph.width / 2 - card.x - graph.cardWidth / 2) * z
    const y = (graph.height / 2 - card.y - graph.cardHeight / 2) * z
    const clippedX = Math.abs(position.x - x) > (w - graph.cardWidth * z) / 2
    const clippedY = Math.abs(position.y - y) > (h - graph.cardHeight * z) / 2 - 20
    if (clippedX || clippedY) return { x, y }
  }, position => {
    if (position) setPan(position)
  })
  function caption(node: Step) {
    const at = deadline(node.deadline)
    if (at && node.status === "waiting" && (node.kind === "step" || node.kind === "timer")) {
      return `${node.kind === "timer" ? "Due" : scheduleKind(node.history?.at(-1) ?? node)} ${time(at)}`
    }
    return stepNote(node, p.run) ?? (node.startedAt ? elapsed(node, p.now) : label(node.kind === "step" ? node.status : node.kind))
  }
  function fit() {
    setPan({ x: 0, y: 0 })
    setZoom(undefined)
  }
  function magnify(ratio: number, x = 0, y = 0) {
    const z = Math.max(.2, Math.min(2, scale() * ratio))
    const delta = z / scale()
    setPan(pos => ({ x: x + (pos.x - x) * delta, y: y + (pos.y - y) * delta }))
    setZoom(z)
  }
  onSettled(() => {
    const observer = new ResizeObserver(([entry]) => setBounds({ w: entry.contentRect.width, h: entry.contentRect.height }))
    observer.observe(canvas)
    return () => observer.disconnect()
  })
  let drag: { x: number; y: number } | undefined
  return <div class={vertical() ? "canvas vertical" : "canvas"} ref={canvas}
    onWheel={e => {
      e.preventDefault()
      const rect = canvas.getBoundingClientRect()
      magnify(Math.exp(-e.deltaY * .002), e.clientX - rect.x - rect.width / 2, e.clientY - rect.y - rect.height / 2)
    }}
    onPointerDown={e => {
      if (e.button || (e.target as Element).closest("button")) return
      canvas.setPointerCapture(e.pointerId)
      drag = { x: e.clientX - pan().x, y: e.clientY - pan().y }
    }}
    onPointerMove={e => drag && setPan({ x: e.clientX - drag.x, y: e.clientY - drag.y })}
    onLostPointerCapture={() => drag = undefined}>
    <Show when={p.nodes.length} fallback={<div class="blank">No steps recorded</div>}>
      <div class="plane" style={{
        transform: `translate(${pan().x - dag().width * scale() / 2}px,${pan().y - dag().height * scale() / 2 - (vertical() ? 20 : 8)}px) scale(${scale()})`,
      }}>
        <svg width={dag().width} height={dag().height} aria-hidden="true">
          <g transform={vertical() ? "matrix(0 1 1 0 0 0)" : undefined}>
            <For keyed={false} each={dag().paths}>{edge =>
              <path d={edge().d} class={`${edge().control ? "control" : ""} ${p.selected === edge().from || p.selected === edge().to ? "connected" : ""}`} />
            }</For>
          </g>
        </svg>
        <For each={dag().cards} keyed={card => card.node.id}>{card =>
          <button class="node" aria-pressed={p.selected === card().node.id ? "true" : "false"} title={stepTitle(card().node, p.run)}
            style={{ left: `${card().x}px`, top: `${card().y}px`, width: `${dag().cardWidth}px`, height: `${dag().cardHeight}px` }}
            onClick={() => p.select(card().node.id)}>
            <StepIcon node={card().node} />
            <div class="node-label">
              <strong>{card().node.name}</strong>
              <small>
                <Show when={card().node.cache?.status === "hit"}><Zap />Cached · </Show>
                {caption(card().node)}
              </small>
            </div>
            <Status value={stepStatus(card().node, p.run)} />
          </button>
        }</For>
      </div>
      <div class="zoom">
        <button title="Zoom out" onClick={() => magnify(.83)}><Minus /></button>
        <button title="Actual size" onClick={() => magnify(1 / scale())}>{Math.round(scale() * 100)}%</button>
        <button title="Zoom in" onClick={() => magnify(1.2)}><Plus /></button>
        <button title="Fit graph" onClick={fit}><Maximize /></button>
      </div>
      <div class="legend"><i />Data<i class="dashed" />Control</div>
    </Show>
  </div>
}
