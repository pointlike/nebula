import assert from "node:assert/strict"
import test from "node:test"
import {
  finishTarget, forecastClock, liveRun, startTarget, throughput, timeLeft, workPercent,
} from "../src/runForecast.ts"

const at = new Date(2026, 6, 15, 23, 58).getTime() * 1000
const forecast = { at, samples: 0, remainingUs: 150e6, queueUs: 15e6, deadline: at + 60e6 }
const run = { status: "running", phase: "queued", forecast }

test("start and finish share the prediction anchor, independent of elapsed queue and deadline", () => {
  const queued = { ...run, queueUs: 80e6, timingAt: at - 5e6 }
  assert.equal(startTarget(queued), at + 15e6)
  assert.equal(finishTarget(queued), at + 150e6)
  assert.equal(timeLeft(finishTarget(queued) - (at + 90e6)), "~1m left")
  assert.equal(timeLeft(finishTarget(queued) - (at + 149.5e6)), "<1s left")
  assert.equal(timeLeft(finishTarget(queued) - (at + 155e6)), "Past estimate")
  assert.equal(startTarget({ ...queued, phase: "running" }), undefined)
  assert.equal(forecastClock(startTarget(queued), at), "23:58:15")
  assert.match(forecastClock(finishTarget(queued), at), /.+ 00:01$/)
})

test("a missing or unknown duration never falls back to history or a hard deadline", () => {
  assert.equal(finishTarget({ status: "running" }), undefined)
  for (const remainingUs of [undefined, 0, -1]) {
    const r = { ...run, forecast: { ...forecast, typicalUs: 20e6, remainingUs, queueUs: remainingUs } }
    assert.equal(finishTarget(r), undefined)
    assert.equal(startTarget(r), undefined)
  }
})

test("a later queued step can have a start without a known duration", () => {
  const queued = { ...run, forecast: { ...forecast, steps: { 3: { startUs: 45e6 } } } }
  const node = { id: 3, kind: "step", status: "ready" }
  assert.equal(startTarget(queued, node), at + 45e6)
  assert.equal(startTarget(queued, { ...node, id: 4 }), undefined)
  assert.equal(finishTarget(queued, node), undefined)
})

test("either a stopped feed or a stopped detail suppresses the live overlay during a refresh", () => {
  for (const status of ["interrupted", "failed", "passed", "canceled"]) {
    const stopped = { ...run, status }
    assert.equal(liveRun(stopped, run), false)
    assert.equal(liveRun(run, stopped), false)
    assert.equal(finishTarget(stopped), undefined)
  }
  assert.equal(liveRun({ ...run, canceling: true }, run), false)
  assert.equal(liveRun(run, { ...run, endedAt: at }), false)
  assert.equal(liveRun({ ...run, status: "waiting", reason: "signal" }, run), false)
})

test("signals block a run ETA but don't invalidate independent work on a later page", () => {
  const node = { id: 401, kind: "step", status: "running" }
  const r = {
    ...run, phase: "running", totals: { waiting: 1 },
    forecast: { ...forecast, reason: "signal", steps: { 401: { samples: 0, remainingUs: 20e6, source: "progress" } } },
  }
  assert.equal(finishTarget(r), undefined)
  assert.equal(finishTarget(r, node), at + 20e6)
  assert.equal(finishTarget(r, { ...node, id: 1 }), undefined)
  assert.equal(finishTarget(r, { ...node, status: "passed" }), undefined)
  assert.equal(finishTarget(r, { ...node, kind: "signal", deadline: at + 10e6 }), undefined)
  assert.equal(finishTarget({ ...r, status: "waiting", reason: "signal" }, node), undefined)
})

test("a scheduled wake is not a finish, but a retry forecast may include the following attempt", () => {
  const waiting = { status: "waiting", wakeAt: at + 10e6 }
  const retry = { at, remainingUs: 10e6, samples: 0, source: "retry" }
  assert.equal(finishTarget({ ...waiting, forecast: retry }), undefined)
  assert.equal(finishTarget({ ...waiting, forecast: { ...retry, source: "timer" } }), undefined)
  assert.equal(finishTarget({ ...waiting, forecast: { ...retry, source: "timer", remainingUs: 35e6 } }), at + 35e6)
  const step = { id: 2, kind: "step", status: "waiting", deadline: waiting.wakeAt, endedAt: at - 20e6 }
  const r = { ...waiting, forecast: { ...retry, steps: { 2: { ...retry, remainingUs: 25e6 } } } }
  assert.equal(liveRun(r, r), true)
  assert.equal(finishTarget(r, step), at + 25e6)
})

test("only measured work yields a fraction; small or nearly complete reports don't imply an endpoint", () => {
  assert.equal(workPercent(), undefined)
  assert.equal(workPercent({ completed: 0, total: 0 }), undefined)
  assert.equal(workPercent({ completed: 7, total: 4 }), undefined)
  assert.equal(workPercent({ completed: 0, total: 250 }), "0%")
  assert.equal(workPercent({ completed: 1, total: 250 }), "<1%")
  assert.equal(workPercent({ completed: 249, total: 250 }), "99%")
  assert.equal(workPercent({ completed: 250, total: 250 }), "100%")
})

test("throughput uses the report timestamp and a valid origin for this attempt", () => {
  const work = { at, completed: 40, total: 100, unit: "records" }
  assert.equal(throughput(work, at - 8e6), "5 records/s")
  assert.equal(throughput(work, at - 120e6), "20 records/min")
  assert.equal(throughput(work, at - 7200e6), "20 records/h")
  assert.equal(throughput(work), undefined)
  assert.equal(throughput(work, at), undefined)
  assert.equal(throughput(work, at + 1e6), undefined)
})
