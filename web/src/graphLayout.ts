import type { Step } from "./model"

// Only abbreviate numbered series when every member belongs to the range.
function groupLabel(steps: Step[]) {
  const match = /^(.*\D)(\d+)$/.exec(steps[0].name)
  if (match && steps.every((s, i) => s.name === match[1] + (Number(match[2]) + i))) {
    return `${steps[0].name} … ${Number(match[2]) + steps.length - 1}`
  }
  return `${steps.length} parallel steps`
}

type Level = { index: number; start: number; end: number; size: number }
type Box = { level: Level; x: number; y: number; width: number; height: number }
type Card = Box & { node: Step; members?: Step[]; label?: string; frame?: Frame; side: number }
type Frame = Box & { id: number; label: string }

// Lay out the DAG along x, then transpose the positions and SVG for mobile.
// The clock, status, zoom and current selection don't affect the geometry.
export function layout(nodes: Step[], vertical: boolean, compact: boolean, toggled: Set<number>) {
  const width = vertical ? 160 : compact ? 196 : 208, height = vertical ? 56 : compact ? 60 : 66
  const gap = compact ? 10 : 14, heading = 34
  const row = (vertical ? width : height) + gap
  const link = vertical ? 26 : compact ? 48 : 70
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

  const cards: Card[] = [], groups: Frame[] = []
  let depth = 0, breadth = vertical ? 2 * row - gap : height
  for (const [index, stage] of columns.entries()) {
    const start = index ? depth + link : 0
    const level = { index, start, end: start + (vertical ? height : width), size: 0 }
    let y = 0
    function add(node: Step, options: { members?: Step[]; frame?: Frame; x?: number; side?: number } = {}) {
      const { members, frame, x = start, side = 0 } = options
      const card: Card = { node, members, frame, label: members && groupLabel(members), level, x, y, width, height, side }
      cards.push(card)
      // Selecting a folded member still centers its group and shows its edges.
      for (const item of members ?? [node]) positions.set(item.id, card)
      y += row
    }
    for (let i = 0; i < stage.length;) {
      const node = stage[i]
      let end = i + 1
      while (node.kind === "step" && end < stage.length && stage[end].kind === "step" &&
        stage[end].parent === node.parent && end - i < 8) end++
      const members = stage.slice(i, end)
      if (members.length < 3) {
        for (const member of members) add(member)
      } else if ((stage.length > 5) !== toggled.has(node.id)) {
        add(node, { members })
      } else {
        const frame = { level, id: node.id, label: groupLabel(members), x: start, y, width, height: heading }
        groups.push(frame)
        if (vertical) {
          // Keep the entire batch within two card widths, including an odd last row.
          frame.width = 2 * row - gap
          frame.height += Math.ceil(members.length / 2) * (height + gap) - gap
          level.end = Math.max(level.end, start + frame.height)
          for (const [j, member] of members.entries()) {
            y = frame.y + (j % 2) * row
            add(member, { frame, x: start + heading + Math.floor(j / 2) * (height + gap), side: j % 2 ? 1 : -1 })
          }
          y = frame.y + 2 * row
        } else {
          frame.height += members.length * row - gap
          y += heading
          for (const member of members) add(member, { frame })
        }
      }
      i = end
    }
    // A lone card can use the full width of a pair on a phone.
    if (vertical && y === row) {
      y = 2 * row
      cards.at(-1)!.width = y - gap
    }
    level.size = y - gap
    breadth = Math.max(breadth, level.size)
    depth = level.end
  }
  for (const box of [...cards, ...groups]) box.y += (breadth - box.level.size) / 2

  // Batch background paths. Redraw only adjacent edges for a selection. On
  // mobile, enter each member on the outside and leave through the center gap.
  const paths = { data: "", control: "" }
  const adjacent = new Map<number, typeof paths>()
  for (const { from, to, control } of edges) {
    const a = positions.get(from)!, b = positions.get(to)!
    const x = a.level.end, end = b.level.start, mid = (x + end) / 2, margin = link / 3
    const y = a.y + (vertical ? a.width : height) / 2 - a.side * row / 2
    const target = b.y + (vertical ? b.width : height) / 2 + b.side * row / 2
    const out = a.side ? `M${a.x + height / 2} ${y + a.side * gap / 2}V${y}H${x}`
      : vertical && a.x + height < x ? `M${a.x + height} ${y}H${x}` : `M${x} ${y}`
    const enter = b.side ? `H${b.x + height / 2}v${-b.side * gap / 2}` : ""
    // Route skip-level edges outside the intermediate cards.
    const path = b.level.index === a.level.index + 1
      ? `C${mid} ${y},${mid} ${target},${end} ${target}`
      : `Q${x + margin} ${y} ${x + margin} -16 L${end - margin} -16 Q${end - margin} ${target} ${end} ${target}`
    const d = out + path + enter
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
  }
  return { cards, groups, positions, paths, adjacent, width: vertical ? breadth : depth, height: vertical ? depth : breadth }
}
