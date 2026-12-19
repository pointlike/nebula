import assert from "node:assert/strict"
import test from "node:test"
import { change, differences, indexRun, measurement, newestTerminal, wallTime } from "../src/insights/runDetails.ts"

const step = (id, executionUs, props) => ({ id, name: "build/test", status: "passed", attempts: 1,
  timed: props?.attempts !== 0, queueUs: 5, executionUs, ...props })

test("comparison uses the service's graph occurrences and critical paths, not position or identical IDs", () => {
  const before = indexRun({
    steps: [step(2, 10), step(3, 6), step(4, 50, { attempts: 2 })], criticalPath: [4, 2],
  })
  const after = indexRun({
    steps: [step(3, 20), step(2, 1), step(7, 500)], criticalPath: [7, 3],
  })
  const pairs = [
    { name: "build/test", occurrence: 2, baselineId: 3, candidateId: 2, baselineUs: 6, candidateUs: 1 },
    { name: "build/test", occurrence: 1, baselineId: 2, candidateId: 3, baselineUs: 10, candidateUs: 20 },
    { name: "removed", occurrence: 1, baselineId: 4, baselineUs: 50, candidateUs: 0 },
    { name: "added", occurrence: 1, candidateId: 7, baselineUs: 0, candidateUs: 500 },
  ]
  assert.deepEqual(before.path.map(s => s.id), [4, 2])
  assert.equal(before.pathTime, 60)
  assert.equal(before.attempts, 4)
  const { rows, max } = differences(pairs, before, after, "executionUs")
  assert.equal(max, 10)
  assert.deepEqual(rows.map(r => [r.occurrence, r.baseline?.id, r.candidate?.id, r.delta, r.path]), [
    [1, 2, 3, 10, "Both runs"], [2, 3, 2, -5, ""],
    [1, 4, undefined, undefined, "Baseline"], [1, undefined, 7, undefined, "Candidate"],
  ])
})

test("missing resources and unattempted steps are not measured zeroes or improvements", () => {
  const before = indexRun({ steps: [step(3, 8, { cpuUs: 0, peakMemoryBytes: 120 }), step(4, 4)], criticalPath: [] })
  const after = indexRun({
    steps: [step(1, 0, { cpuUs: 4, queueUs: 0 }), step(2, 0, { attempts: 0, status: "blocked", queueUs: 0 })],
    criticalPath: [],
  })
  const pairs = [
    { baselineId: 3, candidateId: 1, baselineUs: 8, candidateUs: 0 },
    { baselineId: 4, candidateId: 2, baselineUs: 4, candidateUs: 0 },
  ]
  const deltas = key => differences(pairs, before, after, key).rows.map(r => r.delta)
  assert.deepEqual(deltas("executionUs"), [-8, undefined])
  assert.deepEqual(deltas("queueUs"), [-5, undefined])
  assert.deepEqual(deltas("cpuUs"), [4, undefined])
  assert.deepEqual(deltas("peakMemoryBytes"), [undefined, undefined])
  assert.equal(measurement(step(1, 0, { attempts: 0, status: "dispatched" }), "queueUs"), 5)
  assert.equal(measurement(step(2, 0, { attempts: 1, timed: false }), "executionUs"), undefined)
  assert.equal(change(0, 4).relative, undefined)
  assert.equal(change(4, 0).relative, "−100%")
  assert.equal(change(4, 4).relative, "0%")
  assert.equal(change(4, undefined).delta, undefined)
})

test("unfinished runs have no wall time; terminal zero-duration runs do", () => {
  for (const status of ["running", "waiting", "interrupted"]) {
    assert.equal(wallTime({ durationUs: 0, status }), undefined)
  }
  assert.equal(wallTime({ durationUs: 0, status: "failed" }), 0)
  assert.equal(wallTime({ durationUs: 42, status: "canceled" }), 42)
})

test("the default candidate respects the half-open window, pipeline scope and local names", () => {
  const runs = [
    { id: "later", status: "passed", startedAt: 20 },
    { id: "open", status: "waiting", startedAt: 19 },
    { id: "uncertain", status: "interrupted", startedAt: 18 },
    { id: "local", status: "failed", startedAt: 17, name: "test" },
    { id: "catalog", status: "canceled", startedAt: 10, project: "ci", pipeline: "test" },
    { id: "earlier", status: "passed", startedAt: 9, project: "prod", pipeline: "test" },
  ]
  const newest = filters => newestTerminal(runs, new URLSearchParams(filters), { from: 10, to: 20 })
  assert.equal(newest({ pipeline: "test" }), "local")
  assert.equal(newest({ project: "ci", pipeline: "test" }), "catalog")
  assert.equal(newest({ project: "prod" }), undefined)
})
