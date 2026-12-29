import assert from "node:assert/strict"
import test from "node:test"
import {
  change, fields, findingId, performanceItem, performanceTitle, perspective, perspectives, pipelineId,
  rank, spark, stepId, tableOrder, tablePage, value,
} from "../src/insights/performance.ts"
import { normalize, reportURL, route } from "../src/insights/report.ts"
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
  const order = (sort, name, metric) => {
    const view = perspective(name, metric)
    return tableOrder(sort, perspectives[view], view, metric)
  }
  assert.equal(order(null, "Summary", "runs"), "-count")
  assert.equal(order(null, "Summary", "duration"), "-p95Us")
  assert.equal(order("-executionUs", "Summary", "success"), "success")
  assert.equal(order("p95Us", "Summary", "runs"), "p95Us")
  assert.equal(order("queueUs", "Summary", "execution"), "-executionUs")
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
  assert.equal(single.nearest(.5), 0)
  assert.ok(single.path && !single.path.includes("NaN"))
  const line = spark([0, undefined, 5, 6, undefined, 2])
  assert.deepEqual([line.min, line.max, line.count], [0, 6, 4])
  assert.equal(line.path.match(/M/g).length, 3)
  assert.equal(line.path.match(/L/g).length, 1)
  for (let i = 0; i < 6; i++) assert.equal(line.nearest(line.x(i) / 80), i)
})

test("performance navigation keeps the same report request until a pipeline drilldown", () => {
  const start = route("@insights?range=14d&section=performance")
  const range = { from: 100, to: 200 }
  const url = page => reportURL(page.query, range, "previous")
  const next = route(start.href({
    perfSearch: "compile test", perfSort: "-change", perfView: "Timing", perfField: "p95Us", perfPage: "3",
    metric: "duration", inspect: pipelineId({ project: "a", pipeline: "ci" }),
  }).slice(1))
  assert.equal(url(next), url(start))
  const drill = route(next.href({ project: "a", pipeline: "ci", section: "performance", perfGroup: "steps" }).slice(1))
  assert.notEqual(url(drill), url(start))
  assert.equal(drill.query.get("perfGroup"), "steps")
  for (const k of ["perfSearch", "perfSort", "perfPage", "inspect"]) assert.equal(drill.query.has(k), false)
})

test("pipeline and improvement inspectors have stable, scoped IDs including on embedded routes", () => {
  const pipelines = [
    { project: "a:b", pipeline: "c/%20?#+" },
    { project: "a", pipeline: "b:c/%20?#+" },
    { project: "", pipeline: "" },
  ]
  const findings = ["duration", "improvement"].map(kind => ({ ...pipelines[0], kind }))
  const report = { pipelines, findings }
  const embedded = route("@pipelines/a/b/insights?section=performance&perfGroup=pipelines", pipelines[0])
  for (const row of pipelines) {
    const id = pipelineId(row)
    assert.ok(id.startsWith("pipeline:"))
    const url = embedded.href({ inspect: id })
    assert.match(url, /^#@pipelines\/a\/b\/insights\?/)
    const next = route(url.slice(1), pipelines[0])
    assert.equal(performanceItem(report, next.query.get("inspect")), row)
    assert.equal(performanceTitle(id), "Pipeline performance")
    assert.equal(next.href({ inspect: "" }), embedded.href({}))
  }
  assert.equal(performanceItem(report, "pipeline:%ZZ"), undefined)
  assert.equal(performanceItem(report, findingId(findings[1])), findings[1])
  assert.equal(performanceTitle(findingId(findings[1])), "Duration improvement")
  assert.equal(performanceTitle("finding:constructor:foo"), "Investigation")
})

test("metric links select a sortable column with the right units for pipelines and steps", () => {
  const defaults = {
    runs: ["Timing", "-count"], duration: ["Timing", "-p95Us"], median: ["Timing", "-p50Us"],
    queue: ["Timing", "-p95QueueUs"], execution: ["Timing", "-executionUs"],
    success: ["Reliability", "success"], firstPass: ["Reliability", "firstPass"], cache: ["Efficiency", "cache"],
  }
  for (const [metric, [view, sort]] of Object.entries(defaults)) {
    assert.equal(perspective(null, metric), view)
    for (const steps of [false, true]) {
      const { main, extra } = fields(view, steps)
      const all = [...main, ...extra]
      assert.equal(tableOrder(null, all, view, metric), sort)
      assert.ok(all.includes(sort.replace(/^-/, "")))
      assert.equal(new Set(all).size, all.length)
    }
  }
  assert.equal(perspective("Summary", "runs"), "Timing")
  assert.equal(perspective("constructor", "queue"), "Timing")
  assert.equal(perspective("Resources", "success"), "Resources")
  assert.ok(fields("Timing", true).main.includes("criticalRate"))
  assert.ok(fields("Timing", false).extra.includes("queueUs"))
  assert.ok(fields("Reliability", true).extra.includes("blocked"))
  assert.ok(!fields("Reliability", false).extra.includes("blocked"))
  assert.ok(fields("Resources", true).main.includes("throttledUs"))
})

test("cache, first pass, critical path and queue sorting distinguish measured zero from missing data", () => {
  const rows = [
    { group: "a", pipeline: "a", cacheHits: 0, cacheMisses: 0 },
    { group: "b", pipeline: "b", cacheHits: 1, cacheMisses: 3, firstPassRate: .4, criticalRate: .25, p95QueueUs: 1 },
    { group: "c", pipeline: "c", cacheHits: 0, cacheMisses: 1, firstPassRate: 0, criticalRate: 0, p95QueueUs: 0 },
  ]
  assert.equal(value(rows[1], "firstPass"), 40)
  assert.equal(value(rows[1], "criticalRate"), 25)
  assert.equal(value(rows[1], "cache"), 25)
  assert.equal(value({ cacheHits: 0 }, "cache"), undefined)
  for (const field of ["cache", "firstPass", "criticalRate", "p95QueueUs"]) {
    assert.equal(value(rows[0], field), undefined)
    assert.equal(value(rows[2], field), 0)
    assert.deepEqual(rank(rows, field), [rows[2], rows[1], rows[0]])
    assert.deepEqual(rank(rows, `-${field}`), [rows[1], rows[2], rows[0]])
  }
})

test("change uses rate points or relative differences and keeps incomparable rows last", () => {
  const rows = [
    { group: "a", pipeline: "a", p95Us: 0, previous: { p95Us: 100 } },
    { group: "b", pipeline: "b", p95Us: 80, previous: { p95Us: 40 } },
    { group: "c", pipeline: "c", p95Us: 10, previous: { p95Us: 0 } },
    { group: "d", pipeline: "d", p95Us: 10 },
  ]
  assert.equal(change({ firstPassRate: .25, previous: { firstPassRate: 0 } }, "firstPass"), 25)
  assert.equal(change({ passed: 0, failed: 1, previous: { passed: 1, failed: 1 } }, "success"), -50)
  assert.equal(change({ cacheHits: 1, cacheMisses: 2, previous: {} }, "cache"), undefined)
  assert.deepEqual(rows.map(r => change(r, "p95Us")), [-100, 100, undefined, undefined])
  assert.deepEqual(rank(rows, "change", "p95Us"), rows)
  assert.deepEqual(rank(rows, "-change", "p95Us"), [rows[1], rows[0], rows[2], rows[3]])
  assert.equal(tableOrder("-change", ["p95Us", "change"], "Timing", "duration"), "-change")
  assert.equal(tableOrder("-change", ["p95Us"], "Timing", "duration"), "-p95Us")
})
