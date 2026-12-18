import { createMemo, createSignal, For, onSettled, Show } from "solid-js"
import { ChevronDown, ChevronRight, Focus, Layers, LocateFixed, Maximize, Minus, Plus, Zap } from "@lucide/solid"
import { deadline, elapsed, label, scheduleKind, stepNote, stepStatus, stepTitle, time, Selection, Status, Step } from "./model"

// IDs are topological. Live status, clock, selection, zoom and pan don't
// invalidate the layout.
function layout(nodes: Step[], vertical: boolean, toggled: Set<number>) {
  const width = vertical ? 158 : 206, height = vertical ? 56 : 66
  const row = vertical ? width + 12 : height + 14
  type Card = { x: number; y: number; node: Step; members?: Step[] }
  const positions = new Map<number, Card>()
  const columns: Step[][] = [], depths = new Map<number, number>()
  const edges: { from: number; to: number; control: boolean }[] = []
  for (const node of nodes) {
    let x = 0
    for (const control of [false, true]) {
      for (const id of (control ? node.control : node.data) || []) {
        const from = depths.get(id)
        if (from == null) continue
        x = Math.max(x, from + 1)
        edges.push({ from: id, to: node.id, control })
      }
    }
    depths.set(node.id, x)
    ;(columns[x] ??= []).push(node)
  }
  // Only fold parallel siblings. Keep all member IDs in the position index
  // so selecting a hidden step still centers its group and shows its edges.
  const band = vertical && columns.some(stage => stage.length >= 3)
  const column = vertical ? height + (band ? 48 : 24) : width + 60
  const cards: Card[] = []
  const groups: { id: number; count: number; x: number; y: number; width: number; height: number }[] = []
  const sizes = columns.map((stage, depth) => {
    let y = 0
    const add = (node: Step, members?: Step[]) => {
      const card = { node, members, x: depth * column, y }
      y += row
      cards.push(card)
      for (const item of members ?? [node]) positions.set(item.id, card)
    }
    for (let i = 0; i < stage.length;) {
      const node = stage[i]
      let end = i + 1
      while (node.kind === "step" && end < stage.length && stage[end].kind === "step" &&
        stage[end].parent === node.parent && end - i < 8) end++
      const members = stage.slice(i, end)
      if (members.length >= 3 && (stage.length > 5) !== toggled.has(node.id)) add(node, members)
      else {
        if (members.length >= 3) {
          // In a column the heading occupies its own row. In a horizontal
          // band it fits into the space between dependency levels.
          groups.push({ id: node.id, count: members.length, x: depth * column, y,
            width: vertical ? members.length * row - 12 : width,
            height: vertical ? height + 34 : members.length * row - 14 + 34 })
          if (!vertical) y += 34
        }
        for (const member of members) add(member)
      }
      i = end
    }
    return y
  })
  const extent = Math.max(row, ...sizes)
  for (const pos of [...cards, ...groups]) {
    pos.y += (extent - sizes[pos.x / column]) / 2
  }

  // Batch the background into two paths. A selection redraws just its
  // adjacent edges, even on a dense fan-in/fan-out page.
  const paths = { data: "", control: "" }
  const adjacent = new Map<number, typeof paths>()
  for (const { from, to, control } of edges) {
    const a = positions.get(from)!, b = positions.get(to)!
    const x = a.x + (vertical ? height : width), y = a.y + (vertical ? width : height) / 2
    const end = b.y + (vertical ? width : height) / 2
    const mid = (x + b.x) / 2, margin = (column - (vertical ? height : width)) / 3
    // Route skip-level edges outside the intermediate cards.
    const d = b.x - a.x <= column
      ? `M${x} ${y} C${mid} ${y},${mid} ${end},${b.x} ${end}`
      : `M${x} ${y} Q${x + margin} ${y} ${x + margin} -16 L${b.x - margin} -16 Q${b.x - margin} ${end} ${b.x} ${end}`
    const kind = control ? "control" : "data"
    paths[kind] += d
    for (const id of [from, to]) {
      const connected = adjacent.get(id) ?? { data: "", control: "" }
      connected[kind] += d
      adjacent.set(id, connected)
    }
  }
  if (vertical) {
    for (const pos of [...cards, ...groups]) [pos.x, pos.y] = [pos.y, pos.x]
    for (const group of groups) group.y -= 34
  }
  const depth = Math.max(0, columns.length - 1) * column, breadth = extent - row
  return {
    cards, groups, positions, paths, adjacent, width: (vertical ? breadth : depth) + width, height: (vertical ? depth : breadth) + height,
    cardWidth: width, cardHeight: height,
  }
}

type Viewport = { x: number; y: number; zoom?: number }

export function Graph(p: Selection & { focus: number; loading: boolean; follow: boolean; toggleFollow: () => void }) {
  let canvas!: HTMLDivElement
  const [bounds, setBounds] = createSignal({ w: 0, h: 0 })
  const vertical = createMemo(() => bounds().w < 545)
  const [toggled, toggle] = createSignal(new Set<number>())
  function fold(id: number) {
    const next = new Set(toggled())
    if (!next.delete(id)) next.add(id)
    toggle(next)
  }
  const dag = createMemo(() => layout(p.nodes, vertical(), toggled()))
  const connected = createMemo(() => dag().adjacent.get(p.selected || 0))
  const fitScale = () => Math.min(1, Math.max(1, bounds().w - (vertical() ? 32 : 68)) / dag().width,
    Math.max(1, bounds().h - (dag().groups.length ? 114 : 78)) / dag().height)
  const autoScale = () => Math.max(vertical() ? .84 : .9, fitScale())
  const center = (id: number, z: number) => {
    const graph = dag(), card = graph.positions.get(id)
    if (!card) return
    return {
      x: (graph.width / 2 - card.x - graph.cardWidth / 2) * z,
      y: (graph.height / 2 - card.y - graph.cardHeight / 2) * z,
    }
  }

  // At overview zoom a long chain can fit but not be read. Focus brings
  // a step back to reading size and only pans axes that would clip it.
  function reveal(position: Viewport, id?: number, force = false): Viewport {
    const { w, h } = bounds(), graph = dag()
    if (!id || !w || !h) return position
    const zoom = position.zoom && position.zoom < .6 ? undefined : position.zoom
    const z = zoom ?? autoScale(), target = center(id, z)
    if (!target) return position
    const dx = (w - graph.cardWidth * z) / 2, dy = (h - graph.cardHeight * z) / 2
    const clippedX = Math.abs(position.x - target.x) > dx - 10
    const clippedY = position.y - target.y < 24 - dy || position.y - target.y > dy - 34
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
  function caption(node: Step) {
    const at = deadline(node.deadline)
    if (at && node.status === "waiting" && (node.kind === "step" || node.kind === "timer")) {
      return `${node.kind === "timer" ? "Due" : scheduleKind(node.history?.at(-1) ?? node)} ${time(at)}`
    }
    const note = stepNote(node, p.run)
    if (note) return note
    if (node.kind === "join" || node.kind === "pipeline") return label(node.kind)
    if (node.cache?.status === "hit") return "Cached"
    const duration = node.startedAt && elapsed(node, node.endedAt || p.now)
    return label(stepStatus(node, p.run)) + (duration && duration !== "—" ? ` · ${duration}` : "")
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
            <g class="connected" data-state={dag().positions.get(p.selected || 0)?.node.status}>
              <path d={connected()?.data} />
              <path class="control" d={connected()?.control} />
            </g>
          </g>
        </svg>
        <For each={dag().groups}>{group =>
          <div class="parallel-group"
            style={{ left: `${group.x}px`, top: `${group.y}px`, width: `${group.width}px`, height: `${group.height}px` }}>
            <button aria-expanded="true" onClick={() => fold(group.id)}
              onFocus={e => { if (e.currentTarget.matches(":focus-visible")) setView(reveal(view(), group.id, true)) }}>
              <ChevronDown />{group.count} parallel steps
            </button>
          </div>
        }</For>
        <For each={dag().cards} keyed={card => card.node.id}>{card => {
          const node = () => card().node
          const status = () => stepStatus(node(), p.run)
          const position = () => ({ left: `${card().x}px`, top: `${card().y}px`, width: `${dag().cardWidth}px`, height: `${dag().cardHeight}px` })
          return <Show when={card().members} fallback={<button class="node" data-state={status()}
            aria-pressed={p.selected === node().id ? "true" : "false"} title={stepTitle(node(), p.run)}
            aria-label={`#${node().id} ${stepTitle(node(), p.run)}`}
            style={position()}
            onFocus={e => { if (e.currentTarget.matches(":focus-visible")) setView(reveal(view(), node().id)) }}
            onClick={() => p.select(node().id)}>
            <span class="node-title"><Status value={status()} /><strong>{node().name}</strong></span>
            <span class="node-meta">
              <Show when={node().cache?.status === "hit"}><Zap /></Show>
              <span>{caption(node())}</span>
            </span>
          </button>}>{members => {
            const failed = () => members().filter(n => n.status === "failed").length
            return <button class="node parallel" aria-expanded="false" style={position()}
              data-state={failed() ? "failed" : undefined}
              title={members().map(n => `#${n.id} ${n.name}`).join("\n")}
              aria-pressed={members().some(n => n.id === p.selected) ? "true" : "false"}
              onFocus={e => { if (e.currentTarget.matches(":focus-visible")) setView(reveal(view(), node().id)) }}
              onClick={() => fold(node().id)}>
              <span class="node-title"><Layers /><strong>{members().length} parallel steps</strong><ChevronRight /></span>
              <span class="node-meta"><span>
                #{node().id}–{members().at(-1)!.id} · {failed() ? `${failed()} failed` : `${members().filter(n => n.status === "passed").length} passed`}
              </span></span>
            </button>
          }}</Show>
        }}</For>
      </div>
      <div class="zoom">
        <button title="Zoom out" onClick={() => magnify(.8)}><Minus /></button>
        <button title="Actual size" onClick={() => magnify(1 / scale())}>{Math.round(scale() * 100)}%</button>
        <button title="Zoom in" disabled={scale() >= 2} onClick={() => magnify(1.25)}><Plus /></button>
        <button title="Fit graph" onClick={fit}><Maximize /></button>
        <button title="Center selected step" disabled={!p.selected} onClick={() => setView(reveal(view(), p.selected, true))}><LocateFixed /></button>
      </div>
      <Show when={p.run.status === "running" || p.run.status === "waiting"} fallback={
        <div class="legend"><i />Data<i class="dashed" />Control</div>
      }>
        <button class="graph-follow" aria-pressed={p.follow ? "true" : "false"} onClick={p.toggleFollow}><Focus />Follow</button>
      </Show>
    </Show>
  </div>
}
