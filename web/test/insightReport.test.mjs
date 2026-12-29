import assert from "node:assert/strict"
import test from "node:test"
import { intervalRows, normalize, range, reportURL, route, selectedInterval, validRange } from "../src/insights/report.ts"
import { cacheRate, firstPass, rate } from "../src/insights/types.ts"

const day = 86400e6
const follow = link => route(link.slice(1))

test("custom windows override presets exactly and invalid bounds fall back to a relative range", () => {
  const end = 800 * day
  const read = q => range(new URLSearchParams(q), end)
  assert.deepEqual(read(""), { from: end - 7 * day, to: end, preset: "7d" })
  assert.deepEqual(read("range=14d"), { from: end - 14 * day, to: end, preset: "14d" })
  assert.deepEqual(read("range=1h&from=0&to=901"), { from: 0, to: 901, preset: "custom" })
  assert.equal(validRange({ from: 1, to: 1 + 366 * day }), true)
  for (const [from, to] of [[1, 1], [4, 3], [-1, 1], [0, 366 * day + 1], [2, 3.1], [2 ** 53, 2 ** 53 + 2]]) {
    assert.deepEqual(read({ range: "1h", from, to }), { from: end - day / 24, to: end, preset: "1h" })
  }
})

test("analysis, attempt output and comparison links preserve the investigation, not unrelated filters", () => {
  const first = "base+1", second = "clip&2"
  const pipe = { project: "web", pipeline: "checks" }
  const embedded = route("@pipelines/web/checks/insights?range=1h&metric=duration&perfSearch=video", pipe)
  assert.equal(embedded.href({ perfPage: "3" }), "#@pipelines/web/checks/insights?range=1h&metric=duration&perfSearch=video&perfPage=3")
  const pair = follow(embedded.href({ first, second, cmpFilter: "Critical path" }, "compare"))
  const step = follow(pair.href({ id: second, inspect: "invocation:42" }, "run"))
  const logs = follow(step.href({ attempt: "2", tab: "logs", logSearch: "x/y ?&" }))
  assert.equal(logs.query.get("logSearch"), "x/y ?&")
  assert.equal(logs.query.get("attempt"), "2")
  assert.equal(follow(logs.href({ inspect: "invocation:3" })).query.has("attempt"), false)
  assert.deepEqual(follow(logs.href({}, "compare")).query, pair.query)
  const other = follow(logs.href({ id: "another", inspect: "" }))
  assert.equal(other.query.has("first") || other.query.has("cmpFilter") || other.query.has("tab"), false)
  const trends = follow(logs.href({}, "trends"))
  assert.deepEqual(Object.fromEntries(trends.query), { ...pipe, range: "1h", metric: "duration", perfSearch: "video" })
  assert.equal(follow(trends.href({ pipeline: "deploy" })).query.has("perfSearch"), false)
})

test("the two report tabs reuse data and keep the interval and embedded pipeline", () => {
  const pipe = { project: "web", pipeline: "checks" }
  const embedded = hash => route(hash.slice(1), pipe)
  const base = embedded("#@pipelines/web/checks/insights?interval=3&inspect=bucket:3")
  assert.equal(base.performance, false)
  const link = base.href({ section: "performance", perfGroup: "steps" })
  assert.equal(link, "#@pipelines/web/checks/insights?interval=3&section=performance&perfGroup=steps")
  const table = embedded(link)
  assert.equal(table.performance, true)
  const window = { from: 1, to: 11 }
  assert.equal(reportURL(base.query, window, "previous"), reportURL(table.query, window, "previous"))
  assert.equal(embedded(table.href({ section: "overview" })).performance, false)
  const legacy = follow("#@insights?perfSearch=lint&perfPage=2")
  assert.equal(legacy.performance, true)
  const narrowed = follow(legacy.href(pipe))
  assert.equal(narrowed.performance, true)
  assert.equal(narrowed.query.has("perfSearch"), false)
})

test("run and revision comparison links isolate their selections", () => {
  const runs = follow("#@insights/compare?range=14d&first=11&second=13&cmpFilter=slow")
  const revisions = follow(runs.href({ compareBy: "revisions", project: "web", pipeline: "build" }))
  const pair = follow(revisions.href({ baseRevision: "a+b", candidateRevision: "b#c" }))
  assert.deepEqual(Object.fromEntries(pair.query), {
    range: "14d", compareBy: "revisions", project: "web", pipeline: "build", baseRevision: "a+b", candidateRevision: "b#c",
  })
  const other = follow(pair.href({ pipeline: "deploy" }))
  assert.equal(other.query.get("compareBy"), "revisions")
  assert.equal(other.query.has("baseRevision") || other.query.has("candidateRevision"), false)
  for (const link of [pair.href({ first: "one", second: "two" }), pair.href({ compareBy: "" }), pair.href({}, "trends")]) {
    const { query } = follow(link)
    assert.equal(query.has("compareBy") || query.has("baseRevision") || query.has("candidateRevision"), false)
  }
})

test("prior intervals end at the current window and optional observations retain zero", () => {
  const data = normalize({
    from: 6, to: 12, totals: { count: 2, firstPassRate: 0, cacheHits: 0, cacheMisses: 3 },
    series: [{ at: 6, count: 2 }], previousSeries: [{ at: 0, count: 1, p95Us: 0 }, { at: 4, count: 0, p95Us: 0 }],
    pipelines: [{ count: 2, previous: { count: 1, firstPassRate: .75, cacheHits: 0, cacheMisses: 0 } }],
  })
  assert.deepEqual(data.previousSeries.map(s => [s.from, s.to, s.p95Us]), [[0, 4, 0], [4, 6, undefined]])
  assert.equal(firstPass(data.totals), 0)
  assert.equal(cacheRate(data.totals), 0)
  assert.equal(firstPass(data.pipelines[0].previous), 75)
  assert.equal(cacheRate(data.pipelines[0].previous), undefined)
  assert.equal(cacheRate({ cacheHits: 3 }), undefined)
  assert.equal(firstPass({}), undefined)
})

test("report requests do not change when moving through a table or inspector", () => {
  const base = route("@insights?project=web&pipeline=checks&previous=off")
  const win = { from: 200, to: 301 }
  const detail = follow(base.href({ perfPage: "2", perfView: "Timing", inspect: "bucket:3" }))
  assert.equal(reportURL(base.query, win, "explore"), reportURL(detail.query, win, "explore"))
  const fields = mode => Object.fromEntries(new URL(reportURL(detail.query, win, mode), "http://localhost").searchParams)
  const selection = { project: "web", pipeline: "checks", from: "200", to: "301" }
  assert.deepEqual(fields("previous"), { ...selection, explore: "1", previous: "1" })
  assert.deepEqual(fields("recent"), { ...selection, recent: "1" })
  const zoom = follow(detail.href({ from: "212", to: "223" }))
  assert.equal(zoom.query.has("inspect") || zoom.query.has("perfPage"), false)
})

test("chart filtering only requests the chosen server interval, scoped to the current pipeline", () => {
  const report = normalize({
    from: 1, to: 14, totals: { count: 6 },
    series: [{ at: 1, count: 4 }, { at: 7, count: 0 }, { at: 13, count: 2 }],
  })
  const query = route("@pipelines/web/ci/insights?interval=2&previous=on&perfSearch=build",
    { project: "web", pipeline: "ci" }).query
  const pin = selectedInterval(query, report)
  assert.equal(pin.index, 2)
  assert.equal(pin.bucket, report.series[2])
  assert.equal(pin.url, "/api/insights?from=13&to=14&explore=1&project=web&pipeline=ci")
  query.set("inspect", "bucket:2")
  query.set("perfPage", "3")
  assert.equal(selectedInterval(query, report).url, pin.url)
  query.set("interval", "1")
  assert.equal(selectedInterval(query, report).url, "")
  query.set("interval", "0")
  assert.equal(selectedInterval(query, report).bucket.from, 1)
  const single = normalize({ from: 1, to: 2, totals: { count: 120 }, series: [{ at: 1, count: 120 }] })
  assert.equal(selectedInterval(query, single).url, "")
  for (const key of ["", " ", "01", "-1", "3", "0.5", "1e0", "constructor"]) {
    query.set("interval", key)
    assert.equal(selectedInterval(query, report), undefined)
  }
  query.delete("interval")
  assert.equal(selectedInterval(query, report), undefined)
})

test("reusing sparse rows for an interval never compares them with the entire previous window", () => {
  const report = normalize({
    from: 6, to: 12, totals: { count: 2 }, previous: { count: 9 },
    series: [{ at: 6, count: 0 }, { at: 9, count: 2 }],
    pipelines: [{ count: 2, previous: { count: 9 } }],
  })
  const pin = selectedInterval(new URLSearchParams("interval=1"), report)
  assert.equal(pin.url, "")
  const rows = intervalRows(report, pin.bucket)
  assert.deepEqual([rows.from, rows.to], [9, 12])
  assert.equal(rows.pipelines[0].previous, undefined)
  assert.equal(rows.pipelines[0].count, 2)
  assert.equal(report.pipelines[0].previous.count, 9)
})

test("changing interval resets both table pages; changing scope also drops the selection", () => {
  const base = route("@insights?range=7d&start=10&perfPage=2&perfSearch=unit&inspect=bucket:3")
  const pinned = follow(base.href({ interval: "0" }))
  assert.deepEqual(Object.fromEntries(pinned.query), { range: "7d", perfSearch: "unit", interval: "0" })
  const detail = follow(pinned.href({ start: "20", perfPage: "3", inspect: "bucket:0" }))
  assert.equal(detail.query.get("interval"), "0")
  for (const change of [{ interval: "" }, { from: "12", to: "25" }, { range: "6h" }, { pipeline: "test" }, { project: "web" }]) {
    const next = follow(detail.href(change)).query
    for (const name of ["interval", "start", "perfPage", "inspect"]) assert.equal(next.has(name), false)
  }
})

test("partial final buckets, missing counters and zero-length observations remain distinguishable", () => {
  const empty = { count: 0, p50Us: 0, p95Us: 0, p99Us: 0, passed: 0, failed: 0 }
  const measured = { ...empty, count: 2, passed: 1, canceled: 1 }
  const report = normalize({
    from: 1, to: 12, totals: measured, previous: empty,
    series: [{ ...measured, at: 1 }, { ...empty, at: 7 }],
    steps: [{ ...empty, count: 1, blocked: 1, timed: 0 }, { ...measured, timed: 1, cpuUs: 0 }],
  })
  assert.deepEqual(report.series.map(s => [s.from, s.to, s.p95Us]), [[1, 7, 0], [7, 12, undefined]])
  assert.equal(report.previous.p50Us, undefined)
  assert.equal(report.totals.recoveries, 0)
  assert.equal(rate(report.totals), 100)
  assert.equal(rate(report.steps[0]), undefined)
  assert.deepEqual(report.steps.map(s => [s.p99Us, s.cpuUs]), [[undefined, undefined], [0, 0]])
})
