import assert from "node:assert/strict"
import test from "node:test"
import {
  findingId, performanceItem, perspectives, rank, spark, stepId, tableOrder, tablePage,
} from "../src/insights/performance.ts"
import { normalize, route } from "../src/insights/report.ts"
import { rate, scope } from "../src/insights/types.ts"

test("step and finding links survive hash navigation, refresh and ambiguous path boundaries", () => {
  const name = "unit/compile:δ?+%3A#&"
  const steps = [
    { project: "a:b", pipeline: "c", name },
    { project: "a", pipeline: "b:c", name },
    { project: "a", pipeline: "b", name: `c:${name}` },
    { project: "", pipeline: "", name },
    { project: "", pipeline: "", name: name.replace("%3A", ":") },
  ]
  const findings = steps.map(r => ({ ...r, kind: "memory", recent: { example: "old" } }))
  const report = { steps, findings }
  const page = route("@insights?range=24h&perfGroup=steps&perfSort=-p95Us&perfPage=2")
  for (const row of [...steps, ...findings]) {
    const inspect = row.kind ? findingId(row) : stepId(row, row.name)
    const next = route(page.href({ inspect }).slice(1))
    assert.equal(performanceItem(report, next.query.get("inspect")), row)
    assert.equal(next.href({ inspect: "" }), page.href({}))
  }
  const original = findingId(findings[0])
  const refreshed = { ...findings[0], recent: { example: "new" } }
  assert.equal(performanceItem({ findings: [refreshed] }, original), refreshed)
  assert.equal(performanceItem(report, "step:%ZZ"), undefined)
  assert.equal(performanceItem(report, stepId(findings[0], "outside top steps")), undefined)
})

test("sort defaults follow the summary metric and ignore hidden or invalid URL fields", () => {
  const order = (sort, view, metric) => tableOrder(sort, ["count", "success", ...perspectives[view]], view, metric)
  assert.equal(order(null, "Summary", "runs"), "-count")
  assert.equal(order(null, "Summary", "duration"), "-p95Us")
  assert.equal(order("-executionUs", "Summary", "success"), "success")
  assert.equal(order("p95Us", "Summary", "runs"), "p95Us")
  assert.equal(order("queueUs", "Summary", "execution"), "-count")
  assert.equal(order(null, "Timing", "execution"), "-executionUs")
  assert.equal(order("-failed", "Timing", "runs"), "-count")
  assert.equal(order("--count", "Timing", "duration"), "-p95Us")
  assert.equal(order("constructor", "Reliability", "success"), "success")
  assert.equal(order("p50Us", "Resources", "duration"), "-peakMemoryBytes")
  assert.equal(order("-name", "Resources", "duration"), "-name")
  assert.equal(order("retries", "Reliability", "success"), "retries")
})

test("ranking keeps untimed and undecided rows last, separate from measured zero", () => {
  const base = { name: "test", pipeline: "ci", count: 1, passed: 0, failed: 0, p95Us: 0 }
  const { steps } = normalize({ totals: {}, series: [], steps: [
    { ...base, project: "c", timed: 0, blocked: 1 },
    { ...base, project: "b", timed: 1, passed: 1, p95Us: 120, peakMemoryBytes: 1024 },
    { ...base, project: "a", timed: 1, failed: 1, peakMemoryBytes: 0 },
  ] })
  const rows = steps.map(r => ({ ...r, group: scope(r), success: rate(r) }))
  for (const field of ["p95Us", "success", "peakMemoryBytes", "name"]) {
    assert.deepEqual(rank(rows, field).map(r => r.project), ["a", "b", "c"])
    if (field !== "name") assert.deepEqual(rank(rows, `-${field}`).map(r => r.project), ["b", "a", "c"])
  }
  assert.deepEqual(rows.map(r => r.project), ["c", "b", "a"])
})

test("search spans pipeline and step names before clamping a stale page", () => {
  const rows = Array.from({ length: 20 }, (_, i) => ({ group: i % 2 ? "docs/test" : "media/video", name: `Render ${i}` }))
  const page = tablePage(rows, " RENDER   Media/VIDEO ", "3")
  assert.deepEqual(page.visible, [rows[16], rows[18]])
  assert.equal(page.total, 10)
  assert.equal(page.page, 2)
  assert.equal(tablePage(rows, " ", "Infinity").page, 1)
  assert.deepEqual(tablePage(rows, "docs video", "2").visible, [])
})

test("sparklines keep isolated zeros visible and break at unmeasured runs", () => {
  assert.equal(spark([undefined, undefined]), undefined)
  const single = spark([0])
  assert.equal(single.count, 1)
  assert.ok(single.path && !single.path.includes("NaN"))
  const line = spark([0, undefined, 5, 6, undefined, 2])
  assert.deepEqual([line.min, line.max, line.count], [0, 6, 4])
  assert.equal(line.path.match(/M/g).length, 3)
  assert.equal(line.path.match(/L/g).length, 1)
})
