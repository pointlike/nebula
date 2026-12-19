import assert from "node:assert/strict"
import test from "node:test"
import {
  expectations, p95, p95Delta, recommendation, recovery, sweepPlot,
} from "../src/simulations/analysis.ts"
import { calibrationRows, delta, value } from "../src/simulations/comparison.ts"

// Relevant fields from the doubled capacity workload during GPU maintenance.
const candidate = {
  arrivals: 180, completed: 180, passed: 180, failed: 0, indeterminate: 0, blocked: 0,
  maxBacklog: 13, unfinished: 0, p95Us: 126e6, throughput: 360,
  serviceRecoveryUs: 300e6, workloadRecoveryUs: 417e6, recoveryUs: 717e6,
}
const gpu = { ...candidate, kind: "pool", target: "gpu", p95Us: 23e6, maxBacklog: 2 }
const step = { ...candidate, kind: "step", target: "test", p95Us: 75.4e6, maxBacklog: 8 }

test("calibration uses the original replay, not a duration-adjusted baseline or missing counters", () => {
  const report = {
    observed: { ...candidate, p50Us: 10e6, p95Us: 25e6, p99Us: 25e6 }, baseline: candidate,
    calibration: [
      { metric: "p95Us", actual: 25e6, simulated: 20e6, errorPct: -20 },
      { metric: "failed", actual: 0, simulated: 1 },
      { metric: "throughput", actual: 360, simulated: 360, errorPct: 0 },
    ],
  }
  const rows = calibrationRows(report)
  const metric = name => rows.find(r => r.name === name)
  assert.deepEqual(metric("P95 duration"), { name: "P95 duration", actual: "25s", replay: "20s", error: "−20%" })
  assert.equal(metric("Failed").actual, "0")
  assert.equal(metric("Failed").error, "—")
  assert.equal(metric("Runs / hour").error, "0%")
  assert.equal(metric("Completed").replay, "—")
  assert.equal(metric("Attempts"), undefined)
  const censored = { ...report.observed, completed: 0, p95Us: 0, unfinished: 180 }
  assert.equal(calibrationRows({ observed: censored }).find(r => r.name === "P95 duration").actual, "—")
  assert.deepEqual(calibrationRows({ baseline: candidate }), [])
})

test("overview deltas distinguish zero time, missing work, and changes of demand or reference", () => {
  assert.equal(value("p95Us", { ...candidate, p95Us: 0 }), "0s")
  assert.equal(value("p95Us", { completed: 0, p95Us: 0 }), "—")
  assert.equal(delta("p95Us", gpu, { ...candidate, failed: 1, passed: 179 }).tone, undefined)
  assert.equal(delta("p95Us", gpu, { ...candidate, completed: 179, passed: 179, unfinished: 1 }).tone, undefined)
  assert.equal(delta("p95Us", gpu, candidate, false).tone, undefined)
  const busier = { ...gpu, arrivals: 200, completed: 200, passed: 200 }
  assert.equal(delta("p95Us", busier, candidate).tone, undefined)
  assert.equal(delta("completed", { ...busier, completed: 180, passed: 180, unfinished: 20 }, candidate).text, "0 / +20")
})

test("recommendation uses the best candidate-relative sensitivity trial, never a sweep or removal", () => {
  const unrelated = ["sweep", "removal"].map(kind => ({ ...gpu, kind, p95Us: 1e6 }))
  const comparisons = Object.freeze([...unrelated, step, gpu])
  const result = recommendation({ candidate, comparisons })
  assert.equal(result.row, gpu)
  assert.equal(result.benefit, "reduces P95 by 81.7%")
  assert.equal(result.before, "2m 6s")
  assert.equal(result.after, "23s")
  assert.equal(recommendation({ candidate, comparisons: [step] }).row, step)
  assert.equal(recommendation({ candidate, comparisons: unrelated }), undefined)
  assert.equal(recommendation({ candidate }), undefined)
})

test("a faster subset is never a speedup; additional successes are a separate finding", () => {
  const partial = { ...gpu, completed: 160, passed: 160, unfinished: 20 }
  for (const row of [
    partial, { ...gpu, arrivals: 160, completed: 160, passed: 160 },
    { ...gpu, failed: 1, passed: 179 }, { ...gpu, indeterminate: 1, passed: 179 },
    { ...gpu, blocked: 1 },
  ]) {
    assert.equal(p95Delta(candidate, row), undefined)
    assert.equal(recommendation({ candidate, comparisons: [row] }), undefined)
  }
  assert.equal(recommendation({ candidate: partial, comparisons: [{ ...partial, p95Us: 1e6 }] }), undefined)
  const failed = { ...candidate, failed: 1, passed: 179 }
  assert.equal(p95Delta(failed, { ...failed, p95Us: 2e6 }), undefined)
  const result = recommendation({ candidate: partial, comparisons: [gpu] })
  assert.equal(result.benefit, "yields 20 more successful runs")
  assert.equal(result.before, undefined)
  assert.equal(p95({ completed: 0, p95Us: 0 }), "—")
})

test("sweep plots use actual multiplier spacing and leave gaps for missing P95, but keep backlog", () => {
  const rows = [
    { ...candidate, target: "1" },
    { ...candidate, target: "2", completed: 0, p95Us: 0, maxBacklog: 180 },
    { ...candidate, target: "2.5" },
    { ...candidate, target: "4" },
  ]
  const plot = sweepPlot(rows, "p95Us")
  assert.deepEqual(plot.points.map(p => Math.round(p.x)), [0, 33, 50, 100])
  assert.equal(plot.points[1].y, undefined)
  assert.equal(plot.path.match(/M/g).length, 2)
  assert.equal(sweepPlot(rows, "maxBacklog").points[1].y, 0)
  const only = sweepPlot([rows[0]], "unfinished")
  assert.equal(only.points[0].x, 50)
  assert.equal(only.points[0].y, 100)
})

test("expectations preserve zero limits and strict bounds and distinguish later iterations", () => {
  const violations = ["p95Duration: 2m6s does not satisfy <2m6s", "maxBacklog: 13 exceeds 9"]
  const limits = { p95Duration: "<2m6s", recoveryTime: "12m", maxBacklog: 9, maxUnfinished: 0, minThroughput: 360 }
  const checks = expectations({ candidate, violations }, limits)
  assert.deepEqual(checks.map(r => [r.expected, r.actual, !!r.violation]), [
    ["<2m6s", "2m 6s", true], ["≤ 12m", "11m 57s", false], ["≤ 9", "13", true],
    ["≤ 0", "0", false], ["≥ 360", "360", false],
  ])
  const other = { candidate, violations: ["iteration 2: failedRuns: 1 exceeds 0"] }
  assert.equal(expectations(other, { failedRuns: 0 })[0].violation, undefined)
  assert.deepEqual(expectations(other, { p95Duration: "" }), [])
})

test("expectations show exact elapsed values near strict limits and explain missing measurements", () => {
  const limits = { p95Duration: "<1h", recoveryTime: "<1m" }
  const checks = expectations({ candidate: { ...candidate, p95Us: 3600e6 + 1, recoveryUs: 0 } }, limits)
  assert.deepEqual(checks.map(r => r.actual), ["1h 0.000001s", "0s"])
  const missing = expectations({ candidate: { ...candidate, completed: 0, unrecovered: true },
    violations: ["p95Duration: no completed runs", "recoveryTime: not recovered within the window"] }, limits)
  assert.deepEqual(missing.map(r => [r.actual, !!r.violation]), [["No completions", true], ["Not recovered", true]])
})

const drain = { type: "drain", at: "3m", duration: "5m" }

test("service restoration and queue catch-up use successive intervals from the first fault", () => {
  const report = { durationUs: 1800e6, candidate }
  assert.deepEqual(recovery(report, [drain]), {
    start: 180e6, service: 300e6, workload: 417e6, restoredAt: 480e6, recoveredAt: 897e6,
  })
  const trace = [{ type: "fault", atUs: 0 }, { type: "restore", atUs: 300e6 }]
  const immediate = { trace, serviceRecoveryUs: 300e6, recoveryUs: 300e6 }
  const result = recovery({ ...report, candidate: immediate }, [])
  assert.equal(result.restoredAt, result.recoveredAt)
  assert.equal(result.workload, 0)
  assert.equal(recovery({ ...report, candidate: {} }, [drain]), undefined)
})

test("an unrecovered horizon is never mistaken for a recovery timestamp", () => {
  const report = { durationUs: 600e6, candidate: { unrecovered: true, serviceRecoveryUs: 300e6, recoveryUs: 420e6, workloadRecoveryUs: 120e6 } }
  const waiting = recovery(report, [drain])
  assert.equal(waiting.restoredAt, 480e6)
  assert.equal(waiting.recoveredAt, undefined)
  const open = { durationUs: 600e6, candidate: { unrecovered: true, recoveryUs: 420e6, serviceRecoveryUs: 420e6 } }
  assert.equal(recovery(open, [{ ...drain, duration: "" }]).restoredAt, undefined)
  assert.equal(recovery(open, [{ ...drain, duration: "7m" }]).restoredAt, 600e6)
  const boundary = { durationUs: 600e6, candidate: { unrecovered: true, truncated: true } }
  assert.deepEqual(recovery(boundary, [{ ...drain, at: "10m" }]), {
    start: 600e6, service: 0, workload: 0, restoredAt: undefined, recoveredAt: undefined,
  })
})
