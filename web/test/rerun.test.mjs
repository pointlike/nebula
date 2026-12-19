import assert from "node:assert/strict"
import test from "node:test"
import { attemptLabel, canRerun, impact, selectableStep, selectiveRequest } from "../src/rerun.ts"

const published = { project: "app", pipeline: "build", revision: "pinned", version: 5, status: "failed" }
const trace = { status: "failed", rerun: { source: "second", root: "first", mode: "failed" } }

test("reruns require launch access, administrator rights and a completed published root", () => {
  for (const status of ["passed", "failed", "canceled"]) {
    assert.ok(canRerun({ ...published, status }, { ...trace, status }, true, true))
  }
  assert.equal(canRerun(published, trace, false, true), false)
  assert.equal(canRerun(published, trace, true, false), false)
  for (const change of [{ revision: "" }, { pipeline: "" }, { project: "" }, { version: 0 }, { source: "child" }]) {
    assert.equal(canRerun({ ...published, ...change }, trace, true, true), false)
  }
  for (const status of ["running", "waiting", "interrupted"]) {
    assert.equal(canRerun({ ...published, status }, { status }, true, true), false)
    assert.equal(canRerun(published, { status }, true, true), false)
  }
})

test("diagnostics are identified in the attempt family but never become rerun sources", () => {
  const diagnostic = { ...trace.rerun, mode: "selected", steps: [4], only: true }
  assert.equal(attemptLabel(diagnostic), "Isolated diagnostic")
  assert.equal(canRerun(published, { status: "failed", rerun: diagnostic }, true, true), false)
})

test("only recorded commands and reused steps can seed a selection", () => {
  assert.ok(selectableStep({ kind: "step", attempts: 2 }))
  assert.ok(selectableStep({ kind: "step", reusedFrom: 3 }))
  assert.equal(selectableStep({ kind: "step", status: "blocked" }), false)
  for (const kind of ["child", "timer", "signal", "pipeline", "join"]) {
    assert.equal(selectableStep({ kind, attempts: 1 }), false)
  }
})

test("the selected request snapshots invocation IDs across pages and defaults to downstream work", () => {
  const draft = { mode: "selected" }, ids = new Set()
  assert.equal(selectiveRequest("second", draft, ids, true), undefined)
  ids.add(210).add(3).add(12).add(3)
  const preview = selectiveRequest("second", draft, ids, true)
  ids.delete(12)
  assert.deepEqual(preview, { source: "second", mode: "selected", steps: [3, 12, 210] })
  assert.deepEqual(selectiveRequest("second", draft, ids, false),
    { source: "second", mode: "selected", steps: [3, 210], only: true })
  assert.deepEqual(selectiveRequest("second", { mode: "failed" }, ids, false), { source: "second", mode: "failed" })
})

test("impact uses the whole server plan, including skipped and same-name invocations", () => {
  const decisions = Array.from({ length: 240 }, (_, i) =>
    ({ id: i + 2, name: "test", action: i === 215 ? "run" : i < 80 ? "reuse" : "skip" }))
  assert.deepEqual(impact(decisions), { run: 1, reuse: 80, skip: 159 })
})
