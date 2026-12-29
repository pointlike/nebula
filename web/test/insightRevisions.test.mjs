import assert from "node:assert/strict"
import test from "node:test"
import { revisionMetrics, revisionPipelines, revisionURL, stepMedian } from "../src/insights/revisionData.ts"
import { route } from "../src/insights/report.ts"

test("comparison pins one pipeline and preserves historical scopes without a catalog", () => {
  const scoped = { project: "acme", pipeline: "ci" }
  const runs = [
    { project: "other", pipeline: "ci", revision: "x" },
    { ...scoped, revision: "v1" },
    { name: "local" },
  ]
  const catalog = [{ project: "acme", pipeline: "build" }, { ...scoped, metadata: { name: "extra" } }]
  const current = revisionPipelines(new URLSearchParams("project=acme"), catalog, runs)
  assert.deepEqual(current.selected, scoped)
  assert.equal(current.options.length, 3)
  assert.equal(revisionPipelines(new URLSearchParams("project=missing"), catalog, runs).selected, undefined)
  assert.deepEqual(revisionPipelines(new URLSearchParams(scoped), [], []), { selected: scoped, options: [scoped] })
})

test("revision requests encode exact IDs and windows and reject ambiguous selections", () => {
  const pipe = { project: "a", pipeline: "ci" }, win = { from: 0, to: 42 }
  assert.equal(revisionURL(undefined, win, "", ""), "")
  assert.equal(revisionURL(pipe, win, "same", "same"), "")
  const url = new URL(revisionURL(pipe, win, "v1+2", "a&b"), "http://localhost")
  assert.equal(url.pathname, "/api/insights/revisions")
  assert.deepEqual(Object.fromEntries(url.searchParams), {
    ...pipe, from: "0", to: "42", baseRevision: "v1+2", candidateRevision: "a&b",
  })
  const view = route("@insights/compare?compareBy=revisions&" + url.searchParams)
  const switched = route(view.href({ pipeline: "build", baseRevision: "", candidateRevision: "" }, "compare").slice(1))
  assert.deepEqual(Object.fromEntries(switched.query), {
    compareBy: "revisions", project: "a", pipeline: "build", from: "0", to: "42",
  })
})

test("revision deltas use points for rates and relative changes for durations and retries", () => {
  const a = { count: 3, passed: 0, failed: 2, canceled: 1, p50Us: 0, p95Us: 40, retries: 2 }
  const b = { count: 4, passed: 3, failed: 1, firstPassRate: 0, p50Us: 5, p95Us: 30, p95QueueUs: 0,
    retries: 3, cacheHits: 0, cacheMisses: 1 }
  const rows = revisionMetrics(a, b)
  assert.deepEqual(rows.map(r => r.delta?.text), ["+75 pp", undefined, undefined, "−25%", undefined, undefined, "+50%"])
  assert.deepEqual(rows.map(r => r.delta?.tone), ["green", undefined, undefined, "green", undefined, undefined, "red"])
  assert.deepEqual(rows.map(r => r.candidate), ["75%", "0%", "5µs", "30µs", "0s", "0%", "3"])
  assert.equal(rows[2].baseline, "0s")
  assert.equal(rows[4].baseline, "—")
})

test("steps distinguish unmeasured calls from an absent step and a measured zero", () => {
  const baseline = { count: 5, timed: 4, p50Us: 5 }, candidate = { count: 1, timed: 0 }
  const row = stepMedian({ name: "ci/test", baseline, candidate })
  assert.equal(row.candidate, "—")
  assert.equal(row.delta, undefined)
  assert.equal(row.baselineTitle, "4 of 5 calls timed")
  assert.equal(stepMedian({ baseline }).delta.text, "Removed")
  assert.equal(stepMedian({ candidate }).delta.text, "Added")
  assert.equal(stepMedian({ baseline, candidate: { count: 1, timed: 1, p50Us: 0 } }).delta.text, "−100%")
})
