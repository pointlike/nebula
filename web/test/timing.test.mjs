import assert from "node:assert/strict"
import test from "node:test"
import { age, duration, elapsed, queuedSince, timelineState } from "../src/timing.ts"

test("compact durations keep subsecond measurements and omit trailing zero units", () => {
  assert.equal(duration(), "—")
  assert.equal(duration(0), "0s")
  assert.equal(duration(42), "42µs")
  assert.equal(duration(1234), "1.2ms")
  assert.equal(duration(60e6), "1m")
  assert.equal(duration(73e6), "1m 13s")
  assert.equal(duration(3600e6), "1h")
  assert.equal(duration(3720e6), "1h 2m")
  assert.equal(age(-1), "0s")
  assert.equal(age(73e6), "1m")
  assert.equal(age(86400e6), "1d")
})

test("live seconds stay stable while completed measurements keep their precision", () => {
  const run = { status: "running", startedAt: 1e6 }
  assert.equal(elapsed(run, 10.12e6), "9s")
  assert.equal(elapsed(run, 10.94e6), "9s")
  assert.equal(elapsed({ ...run, status: "passed", endedAt: 10.94e6 }, 20e6), "9.94s")
  assert.equal(elapsed({ ...run, status: "waiting" }, 20e6, 10.12e6), "9.12s")
  assert.equal(elapsed({ ...run, status: "interrupted" }, 20e6), "—")
})

test("only unstarted work in a live queue gets a ticking wait", () => {
  const run = { status: "running" }
  const step = { status: "ready", queuedAt: 1e6 }
  assert.equal(queuedSince(step, run), step.queuedAt)
  assert.equal(queuedSince({ ...step, status: "dispatched" }, run), step.queuedAt)
  assert.equal(queuedSince({ ...step, startedAt: 2e6 }, run), undefined)
  assert.equal(queuedSince(step, { status: "interrupted" }), undefined)
  assert.equal(queuedSince({ ...step, status: "waiting" }, run), undefined)
})

test("timeline colors describe the measured attempt during backoff and the next attempt after dispatch", () => {
  const step = { kind: "step", status: "waiting", attempts: 1, history: [{ number: 1, status: "failed" }] }
  assert.equal(timelineState(step), "failed")
  assert.equal(timelineState({ ...step, attempts: 2, status: "running" }), "running")
  assert.equal(timelineState({ kind: "step", status: "passed" }), "passed")
})

test("completed waits remain distinct from agent execution on the timeline", () => {
  for (const kind of ["signal", "child", "timer"]) {
    assert.equal(timelineState({ kind, status: "waiting" }), kind)
    assert.equal(timelineState({ kind, status: "passed" }), kind)
  }
})
