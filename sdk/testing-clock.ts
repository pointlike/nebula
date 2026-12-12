import type { Invocation } from "./testing.ts"

type Deadline = { at: number, row: Invocation, order: number, resume: () => void }

// Each run owns its ready work, but only one clock can advance a simulation
// tree. Drain promise continuations (including newly started children) before
// firing one deadline. No turn scans runs that are waiting for other work.
export class Clock {
  now = 0
  mocks = 0
  readonly cancelAt: number
  canceled: boolean
  private scheduled = false
  private turns = new Set<() => void>()
  private timers: Deadline[] = []
  private ordered = true
  private order = 0

  constructor(cancelAt: number) {
    this.cancelAt = cancelAt
    this.canceled = cancelAt === 0
  }

  schedule(turn?: () => void) {
    if (turn) this.turns.add(turn)
    if (this.scheduled) return
    this.scheduled = true
    setImmediate(this.advance)
  }

  defer(delay: number, row: Invocation, resume: () => void) {
    this.timers.push({ at: this.now + delay, row, resume, order: this.order++ })
    this.ordered = false
  }

  private advance = () => {
    this.scheduled = false
    if (this.turns.size) {
      const ready = this.turns
      this.turns = new Set()
      for (const turn of ready) turn()
    } else {
      if (!this.ordered) {
        // A due signal precedes a timer at the same instant.
        this.timers.sort((a, b) => b.at - a.at ||
          Number(a.row.kind === "signal") - Number(b.row.kind === "signal") ||
          b.row.id - a.row.id || b.order - a.order)
        this.ordered = true
      }
      while (this.timers.length) {
        const next = this.timers[this.timers.length - 1]
        if (next.row.status !== "pending") {
          this.timers.pop()
          continue
        }
        if (next.at >= this.cancelAt) {
          // Active fixtures drain first. A child waiting on this clock is
          // not an active fixture and must not hold up cancellation.
          if (this.mocks) return
          this.canceled = true
          for (const timer of this.timers) if (timer.row.status === "pending") timer.resume()
          this.timers.length = 0
          return
        }
        this.now = next.at
        this.timers.pop()
        next.resume()
        break
      }
    }
    if (this.timers.length) this.schedule()
  }
}
