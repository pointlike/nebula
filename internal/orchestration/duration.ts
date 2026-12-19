/** Nonnegative whole milliseconds, or a duration such as `"250ms"`, `"1.5s"` or `"2h"`. */
export type Duration = number | `${number}${"ms" | "s" | "m" | "h" | "d"}`

// Keep deadlines representable in both Go durations and JS Unix microseconds.
export function milliseconds(value: Duration): number {
  let ms: number
  if (typeof value === "number") {
    ms = value
  } else {
    const match = typeof value === "string" && /^(\d+(?:\.\d+)?)(ms|s|m|h|d)$/.exec(value)
    if (!match) throw new RangeError(`Invalid duration: ${value}`)
    const units: Record<string, number> = { ms: 1, s: 1000, m: 60000, h: 3600000, d: 86400000 }
    // Multiplication can turn 1.001s into 1000.9999999999999ms. Check
    // the conversion in the original unit before accepting the integer.
    const n = Number(match[1]), unit = units[match[2]]
    ms = Math.round(n * unit)
    if (ms / unit !== n) throw new RangeError(`Invalid duration: ${value} (expected whole milliseconds)`)
  }
  if (!Number.isSafeInteger(ms) || ms < 0 || ms > 3153600000000) {
    throw new RangeError(`Invalid duration: ${value} (expected whole milliseconds up to 36500 days)`)
  }
  return ms
}
