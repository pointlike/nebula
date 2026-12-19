import { duration } from "../timing.ts"

// Forecasts are approximations at the snapshot time, not live countdowns.
export function estimate(us?: number) {
  if (!us || us <= 0 || !Number.isFinite(us)) return
  if (us < 1e6) return "<1s"
  return duration(Math.round(us / 1e6) * 1e6)
}
