import assert from "node:assert/strict"
import test from "node:test"
import { normalize, range, reportURL, route, validRange } from "../src/insights/report.ts"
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