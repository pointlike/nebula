import type { Window } from "./types"

export type Plot = {
  title: string
  stacked?: boolean
  fit?: boolean
  unit?: "percent" | "duration"
  format: (value: number) => string
  lines: { label: string; color: string; values: (number | undefined)[]; dashed?: boolean }[]
}

function point(range: Window, from: number, to: number, at: number, gap = false) {
  const x = (t: number) => (Math.max(t, range.from) - range.from) * 100 / (range.to - range.from)
  return { from, to, at, gap, left: x(from), right: x(to), x: x(at) }
}

export function bucketAxis(range: Window, rows: Window[]) {
  const points = rows.map(({ from, to }) => point(range, from, to, from + (to - from) / 2))
  return { range, points, samples: false }
}

export type Axis = ReturnType<typeof bucketAxis>

// history.Samples groups by aligned intervals and returns the first recorded
// timestamp in each nonempty group. Only use the grouping for gaps and zoom;
// never stretch sparse readings across the window or invent intermediate ones.
export function sampleAxis(range: Window, rows: { at: number }[], intervalUs: number): Axis {
  const group = (at: number) => Math.floor(at / intervalUs)
  const points = rows.map(({ at }, i) => {
    // The first sample can partially overlap the requested window.
    const from = Math.max(range.from, at), to = Math.min(range.to, (group(at) + 1) * intervalUs)
    return point(range, from, to, at, i > 0 && group(at) > group(rows[i - 1].at) + 1)
  })
  return { range, points, samples: true }
}

// Buckets own [from, to); gauges snap to the nearest actual timestamp.
export function indexAt({ points, samples }: Axis, at: number) {
  let lo = 0, hi = points.length - 1
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    const end = samples ? (points[mid].from + points[mid + 1].from) / 2 : points[mid].to
    if (at >= end) lo = mid + 1
    else hi = mid
  }
  return hi
}

function scale(peak: number, unit: Plot["unit"]) {
  if (unit === "percent") return [100, 75, 50, 25, 0]
  const target = (peak || 1) / 4
  const time = unit === "duration" && target >= 1e6
  const multiple = !time ? 1 : target < 60e6 ? 1e6 : target < 3600e6 ? 60e6 : 3600e6
  const clock = multiple === 1e6 || multiple === 60e6
  const base = clock ? multiple : multiple * 10 ** Math.floor(Math.log10(target / multiple))
  const increments = clock ? [1, 2, 3, 5, 10, 15, 20, 30, 45, 60] : [1, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10]
  const step = Math.ceil(base * (increments.find(n => n * base >= target) ?? 10))
  const steps = Math.max(1, Math.ceil(peak / step))
  return Array.from({ length: steps + 1 }, (_, i) => (steps - i) * step)
}

// Fit the small Overview line chart to the observed range of both periods.
// The smallest step must still produce distinct labels at the displayed precision.
function fittedScale(peak: number, lines: Plot["lines"], unit: Plot["unit"]) {
  let low = peak
  for (const line of lines) for (const v of line.values) if (v != null) low = Math.min(low, v)
  if (low === peak) return scale(peak, unit)
  const resolution = unit === "percent" ? .1 : unit !== "duration" ? 1
    : peak >= 3600e6 ? 60e6 : peak >= 60e6 ? 1e6 : peak >= 1e6 ? 10000 : peak >= 1000 ? 100 : 1
  const target = Math.max(1, (peak - low) / resolution / 3)
  const base = 10 ** Math.floor(Math.log10(target))
  const step = ([1, 2, 5, 10].find(n => n * base >= target) ?? 10) * base * resolution
  const top = Math.ceil(peak / step)
  const bottom = Math.floor(low / step)
  return Array.from({ length: top - bottom + 1 }, (_, i) => +((top - i) * step).toFixed(1))
}

// One path per series. Break both the stroke and the fill at missing readings;
// a round, zero-length stroke keeps isolated measurements visible.
export function drawing(plot: Plot, lines: Plot["lines"], points: Axis["points"]) {
  const heights = points.map((_, i) => lines.reduce((h, line) => {
    const v = line.values[i] ?? 0
    return plot.stacked ? h + v : Math.max(h, v)
  }, 0))
  const peak = Math.max(0, ...heights)
  const ticks = plot.fit ? fittedScale(peak, lines, plot.unit) : scale(peak, plot.unit)
  const floor = ticks[ticks.length - 1]
  const y = (v: number) => 100 - 100 * (v - floor) / (ticks[0] - floor)
  let area = ""
  // Paint stacks from the top layer down, overlapping to avoid hairline seams.
  const layers = lines.slice().reverse().map(line => {
    let path = "", dots = ""
    points.forEach(({ x, left, right, gap }, i) => {
      const v = line.values[i]
      if (v == null) return
      if (plot.stacked) {
        if (!v) return
        const w = Math.min(4, (right - left) * .36), top = y(heights[i])
        const r = Math.min(.5, w / 2), h = Math.min(1.5, 100 - top)
        path += `M${x-w} 100V${top+h}q0 ${-h} ${r} ${-h}h${2*(w-r)}q${r} 0 ${r} ${h}V100Z`
        heights[i] -= v
      } else {
        const first = gap || line.values[i - 1] == null
        const last = points[i + 1]?.gap || line.values[i + 1] == null
        const xy = `${x} ${y(v)}`
        if (first && last) dots += `M${xy}h0`
        else path += `${first ? "M" : "L"}${xy}`
        if (line === lines[0]) area += `${first ? `M${x} 100` : ""}L${xy}${last ? "V100Z" : ""}`
      }
    })
    return { line, path, dots }
  })
  return { layers, area, ticks, y, primary: lines[0] }
}
