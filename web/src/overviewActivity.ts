type Bucket = { passed: number; failed: number; canceled: number }
export type Activity = { from: number; to: number; series: Bucket[] }

const total = (b: Bucket) => b.passed + b.failed + b.canceled

// Bucket heights share an even scale so the midpoint is a whole run.
// The color stops are relative to each bar, including canceled outcomes.
export function activitySummary(data: Activity) {
  let completed = 0, passed = 0, failed = 0, peak = 0
  for (const b of data.series) {
    const n = total(b)
    completed += n
    passed += b.passed
    failed += b.failed
    peak = Math.max(peak, n)
  }
  const scale = 2 * Math.ceil(peak / 2)
  const passRate = passed + failed ? +(100 * passed / (passed + failed)).toFixed(1) : undefined
  const bars = !completed ? [] : data.series.map(b => {
    const n = total(b)
    return {
      "--height": `${100 * n / scale}%`,
      "--failed": `${100 * b.failed / (n || 1)}%`,
      "--canceled": `${100 * (b.failed + b.canceled) / (n || 1)}%`,
    }
  })
  return { ...data, completed, passRate, scale, bars }
}
