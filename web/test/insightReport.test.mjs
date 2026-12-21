import assert from "node:assert/strict"
import test from "node:test"
import { normalize, range, reportURL, route, selectedInterval, validRange } from "../src/insights/report.ts"
import { rate } from "../src/insights/types.ts"

const day = 86400e6
const follow = link => route(link.slice(1))

test("custom windows override presets exactly and invalid bounds fall back to a relative range", () => {
  const end = 800 * day
  const read = q => range(new URLSearchParams(q), end)
  assert.deepEqual(read(""), { from: end - 7 * day, to: end, preset: "7d" })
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
