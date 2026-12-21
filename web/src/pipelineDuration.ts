export type DurationPoint = { id: string; startedAt: number; endedAt: number; status: string }
export const runtime = (r: DurationPoint) => r.endedAt - r.startedAt
export const timestamp = new Intl.DateTimeFormat("en-US", {
  month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23",
})
const clock = new Intl.DateTimeFormat("en-GB", { timeStyle: "medium" })
const precise = new Intl.DateTimeFormat("en-GB", {
  hour: "2-digit", minute: "2-digit", second: "2-digit", fractionalSecondDigits: 3,
})

function tickSize(peak: number) {
  const step = peak / 4
  const unit = [3600e6, 900e6, 300e6, 60e6, 30e6, 15e6, 5e6, 1e6, 100e3, 10e3, 1e3, 100, 10]
    .find(u => u * 3 <= step) || 1
  return Math.max(1, Math.ceil(step / unit)) * unit
}

// A burst can start many runs within the same minute. Use the same
// precision across the axis and omit duplicate timestamps.
function stamps(points: DurationPoint[], width: number) {
  const n = points.length
  if (!n) return []
  // Match whole columns: rounding fractional strides can put two stamps
  // on adjacent short bars even on a wide chart.
  const stride = Math.max(1, Math.ceil(128 * n / Math.max(1, width)))
  const count = width < 188 ? 1 : Math.min(10, 1 + Math.floor((n - 1) / stride))
  const indices = Array.from({ length: count }, (_, i) =>
    count === 1 ? n - 1 : Math.round(i * (n - 1) / (count - 1)))
  const times = indices.map(at => points[at].startedAt / 1000)
  const gap = Math.min(...times.slice(1).map((t, i) => t - times[i]))
  const format = gap >= 60_000 || times[count - 1] - times[0] >= 86_400_000 ? timestamp : gap >= 1000 ? clock : precise
  const labels = indices.map((at, i) => ({ at, text: format.format(times[i]) }))
  return labels.filter((tick, i) => tick.text !== labels[i - 1]?.text)
}

// The statistics API supplies the last 32 completed runs newest first.
// Keep the newest results and a full-height touch target for every bar.
export function durationPlot(recent: DurationPoint[], width: number) {
  const limit = Math.max(1, Math.min(32, Math.floor(width / 26)))
  const points = recent.slice(0, limit).reverse()
  return {
    points, labels: stamps(points, width),
    outcomes: ["passed", "failed", "canceled"].filter(status => points.some(r => r.status === status)),
    step: tickSize(Math.max(0, ...points.map(runtime))),
  }
}
