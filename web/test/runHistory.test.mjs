import assert from "node:assert/strict"
import test from "node:test"
import { runFilters, runsHref, workspaceRoute } from "../src/navRoutes.ts"
import { compactID, criteria, empty, historyCounts, historyFilters, historyPage, historyParams, historyWindow, sources } from "../src/runHistory.ts"

function parse(href) {
  const hash = href.slice(1)
  const { project, phase } = workspaceRoute(hash, true)
  return historyFilters(hash, project, phase)
}

test("unfiltered history reuses the shell and filtered history sends all criteria before paging", () => {
  assert.deepEqual(parse("#@runs?follow=1"), empty)
  assert.equal(historyParams(empty, undefined, undefined, new URLSearchParams()).size, 0)
  const filters = { q: "media / transcode", pipeline: "transcode", source: "child", range: "1h", revision: "a%_+" }
  const route = parse(runsHref("media", "active", filters))
  assert.deepEqual(route, { ...filters, phase: "active" })
  const cursor = { before: "33000001", beforeID: "older + ?&/α" }
  const params = historyParams(route, "media", 1000001, new URLSearchParams(cursor))
  assert.deepEqual(Object.fromEntries(params), {
    ...cursor, history: "1", status: "active", project: "media", pipeline: "transcode", source: "child",
    revision: "a%_+", since: "1000001", q: "media/transcode",
  })
})

test("All projects qualifies the selected pipeline without changing the route's project", () => {
  const pipeline = "app/build"
  const href = runsHref(undefined, "waiting", { pipeline, q: "#run+1" })
  assert.equal(workspaceRoute(href.slice(1), true).project, undefined)
  assert.equal(parse(href).pipeline, pipeline)
  const params = historyParams(parse(href), undefined, undefined, new URLSearchParams())
  assert.deepEqual(Object.fromEntries(params), {
    project: "app", pipeline: "build", phase: "waiting", history: "1", q: "run+1",
  })
})

test("only known sources, ranges and properly scoped pipelines can reach the history stream", () => {
  for (const source of sources) assert.equal(parse(runsHref(undefined, "", { source })).source, source)
  assert.deepEqual(parse("#@runs?source=actor&phase=hidden&range=constructor&pipeline=build"), empty)
  assert.deepEqual(parse("#@runs?project=media&pipeline=other/build"), empty)
  assert.deepEqual(parse("#@runs?pipeline=a/b/c"), empty)
})

test("rapid status changes share a scope, including a return to the shell before the next snapshot", () => {
  const start = new URLSearchParams()
  let page = historyPage(empty, undefined, undefined, start)
  assert.equal(page.statusChange, false)
  for (const phase of [...runFilters, ""]) {
    page = historyPage({ ...empty, phase }, undefined, undefined, start, page)
    assert.equal(page.statusChange, true)
    assert.deepEqual(Object.fromEntries(page.params), phase
      ? { [phase === "active" ? "status" : "phase"]: phase, history: "1" } : {})
  }
})

test("changing project, another filter, the time boundary or just the cursor cannot reuse a status result", () => {
  const start = new URLSearchParams()
  const older = new URLSearchParams({ before: "123", beforeID: "older" })
  const filters = { ...empty, phase: "failed", q: "foo", pipeline: "build", source: "manual", range: "1h", revision: "abcdef" }
  const page = historyPage(filters, "app", 45, start)
  const waiting = { ...filters, phase: "waiting" }
  assert.deepEqual(criteria, ["q", "pipeline", "source", "range", "revision"])
  for (const key of criteria) {
    assert.equal(historyPage({ ...waiting, [key]: "" }, "app", 45, start, page).statusChange, false, key)
  }
  assert.equal(historyPage(waiting, "other", 45, start, page).statusChange, false)
  assert.equal(historyPage(waiting, "app", 46, start, page).statusChange, false)
  const second = historyPage(filters, "app", 45, older, page)
  assert.equal(second.statusChange, false)
  assert.equal(second.atStart, false)
  const changed = historyPage(waiting, "app", 45, start, second)
  assert.equal(changed.statusChange, true)
  assert.equal(changed.atStart, true)
  assert.equal(changed.params.has("beforeID"), false)
})

test("complete results distinguish lifecycle Active from display Waiting; filtered results omit unknown counts", () => {
  const runs = [
    { status: "waiting" }, { status: "running", phase: "waiting" }, { status: "running", phase: "queued" },
    { status: "failed" }, { status: "canceled" }, { status: "interrupted" },
  ]
  assert.deepEqual(historyCounts(runs, ""), { all: 6, active: 3, waiting: 2, failed: 1 })
  assert.deepEqual(historyCounts(runs.slice(0, 3), "active"), { active: 3, waiting: 2 })
  assert.deepEqual(historyCounts([], "failed"), { failed: 0 })
  assert.deepEqual(historyCounts([], "queued"), {})
})

test("complete filtered snapshots update only known totals while status metadata catches up", () => {
  const previous = Object.freeze({ all: 150, active: 12, waiting: 4, failed: 10 })
  const active = historyCounts([{ status: "running" }, { status: "running", phase: "waiting" }], "active", previous)
  assert.deepEqual(active, { all: 150, active: 2, waiting: 1, failed: 10 })
  assert.deepEqual(historyCounts([], "failed", active), { ...active, failed: 0 })
  assert.deepEqual(historyCounts([], "passed", previous), previous)
  assert.deepEqual(historyCounts([], "", previous), { all: 0, active: 0, waiting: 0, failed: 0 })
  assert.deepEqual(historyCounts([], "waiting", undefined), { waiting: 0 })
})

const run = n => ({ id: String(n), startedAt: n })
const windowFrom = n => Array.from({ length: 50 }, (_, i) => run(n - i))

test("live prepends appear immediately at the top and preserve the scrolled page and exclusive cursor", () => {
  const cursor = run(51)
  const previous = historyWindow(windowFrom(100), cursor)
  Object.assign(cursor, run(52))
  const live = windowFrom(101)
  live[1].status = "passed"
  const top = historyWindow(live, cursor)
  assert.deepEqual(top.rows[0], run(101))
  assert.deepEqual(top.next, run(52))
  const held = historyWindow(live, cursor, previous)
  assert.equal(held.incoming, "1 new run")
  assert.equal(held.rows[0].status, "passed")
  assert.deepEqual(held.rows.map(r => r.id), previous.rows.map(r => r.id))
  assert.deepEqual(held.next, run(51))
  const more = historyWindow(windowFrom(110), run(61), held)
  assert.equal(more.incoming, "10 new runs")
  assert.deepEqual(more.rows, previous.rows)
  const burst = historyWindow(windowFrom(200), run(151), more)
  assert.equal(burst.incoming, "Show latest")
  assert.equal(burst.rows.length, 50)
  assert.deepEqual(burst.next, run(51))
  assert.deepEqual(historyWindow([], undefined, burst).rows, [])
})

test("leaving a phase removes a row even while a prepend is held for reveal", () => {
  const held = historyWindow([run(4), run(3), run(2)])
  const current = historyWindow([run(5), run(4), run(2)], undefined, held)
  assert.deepEqual(current.rows, [run(4), run(2)])
  assert.equal(current.incoming, "1 new run")
  assert.equal(current.next, undefined)
})

test("compact identifiers preserve both ends and complete Unicode characters", () => {
  assert.equal(compactID("8462"), "8462")
  assert.equal(compactID("run-abcd2345efgh"), "45efgh")
  assert.equal(compactID("abc🪐" + "x".repeat(80) + "🔎12345"), "abc🪐…🔎12345")
})
