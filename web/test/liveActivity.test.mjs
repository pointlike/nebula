import assert from "node:assert/strict"
import test from "node:test"
import { comparison, historyFilters, origin, outcomeCount, pagination, replayBlock, rowRun } from "../src/automation/history.ts"
import { route } from "../src/automation/routes.ts"

const filters = fields => historyFilters(new URLSearchParams(fields))
const request = fields => new URL(filters(fields).url, "https://example.test")

test("activity URLs encode only history fields; inspecting a result keeps its request stable", () => {
  const fields = {
    project: "shop", activitySource: "src/1", activityTrigger: "tr:2", activityRange: "7d",
    activityScope: "deliveries", activitySearch: "v3 + release&run=42 #✓", activityStatus: "filtered", activityPage: "3",
  }
  const url = request(fields)
  assert.equal(url.pathname, "/api/automation/activity")
  assert.deepEqual(Object.fromEntries(url.searchParams), {
    project: "shop", source: "src/1", trigger: "tr:2", range: "7d", scope: "deliveries",
    search: fields.activitySearch, status: "filtered", page: "3",
  })
  assert.equal(request({ ...fields, inspect: "event:e", load: "id", triggerSearch: "other" }).href, url.href)
  assert.equal(request({ activityRange: "day", activityPage: "-2", activityStatus: "failed" }).search, "?range=24h&page=1")
  assert.equal(filters({ activityPage: "1.5" }).page, 1)
  assert.equal(filters({ activityStatus: "signal", activityScope: "deliveries" }).scope, "")
})

test("pipeline clickthrough is scoped to the project's deliveries and can be broadened", () => {
  const current = route("@triggers/activity?project=shop&activityPipeline=deploy&activityScope=deliveries&activityPage=3")
  const params = change => new URL(historyFilters(route(current.href(change).slice(1)).query).url, "https://example.test").searchParams
  assert.deepEqual(Object.fromEntries(params({})), { project: "shop", pipeline: "deploy", range: "24h", scope: "deliveries", page: "3" })
  const unscoped = params({ activityPipeline: "", activityPage: "" })
  assert.equal(unscoped.has("pipeline"), false)
  assert.equal(unscoped.get("project"), "shop")
  assert.equal(unscoped.get("scope"), "deliveries")
  assert.equal(params({ project: "other" }).has("pipeline"), false)
  assert.equal(params({ project: "other" }).get("page"), "1")
})

test("counts precede status filtering, but page ranges use only the filtered total", () => {
  const result = { total: 22, rows: [{}, {}], counts: { submitted: 22, invalid: 4, ignored: 1, signal: 3 } }
  assert.equal(outcomeCount(result, ""), 30)
  assert.equal(outcomeCount(result, "submitted"), 22)
  assert.equal(outcomeCount(result, "pending"), 0)
  assert.deepEqual(pagination(result, 2), { page: 2, pages: 2, start: 20, end: 22 })
  assert.equal(pagination(result, 80).page, 2)
  assert.equal(pagination({ ...result, total: 0, rows: [] }, 3).start, 0)
})

test("a sender ID is display text, never the receipt link; direct events use real origins", () => {
  const event = { receiptId: "rcpt", id: "release-184" }
  const delivery = { id: "evt", key: "source:rcpt" }
  assert.deepEqual(origin(event, delivery), { kind: "event", id: "rcpt", text: "release-184" })
  assert.equal(origin(event).id, "rcpt")
  const direct = (key, extra) => origin(undefined, { ...delivery, key, ...extra })
  assert.deepEqual(direct("run:abc"), { kind: "run", id: "abc", text: "abc" })
  assert.deepEqual(direct("hook:run:abc"), { kind: "delivery", id: "evt", text: "run:abc" })
  assert.equal(direct("time:300", { scheduledAt: 300 }).id, "evt")
  assert.equal(direct("replay:evt").id, "evt")
  assert.equal(direct("replay:old:evt", { original: "old" }).id, "old")
})

const entry = { id: "del", project: "shop", triggerId: "tr", version: 3, receivedAt: 100, status: "submitted", replayable: true }

test("a signal and its sibling deliveries never borrow each other's run", () => {
  const event = { receiptId: "rcpt", signalRun: "existing" }
  assert.equal(rowRun({ event, status: "signal" }), "existing")
  assert.equal(rowRun({ event, status: "pending", delivery: { ...entry, status: "pending" } }), undefined)
  const delivery = { ...entry, run: "launched", runStatus: "failed" }
  assert.equal(rowRun({ event, status: "submitted", delivery }), "launched")
})

test("replay honors the recorded retention decision and checks the current owning trigger", () => {
  const trigger = { id: "tr", project: "shop", owner: "code", version: 7, keepPayload: false }
  assert.equal(replayBlock(entry, trigger), undefined)
  assert.equal(replayBlock(entry, { ...trigger, owner: "dashboard" }), undefined)
  assert.match(replayBlock({ ...entry, status: "pending", replayable: false }, trigger), /pending/)
  assert.match(replayBlock({ ...entry, replayable: false }, { ...trigger, keepPayload: true }), /retained/)
  assert.match(replayBlock(entry, { ...trigger, paused: true }), /Resume/)
  assert.match(replayBlock(entry, trigger, "Pipeline unavailable"), /Pipeline unavailable/)
  for (const other of [undefined, { ...trigger, id: "other" }, { ...trigger, project: "other" }]) {
    assert.match(replayBlock(entry, other), /unavailable/)
  }
})

test("comparison respects server tie order, replay ancestry, manual choice and trigger ownership", () => {
  const prev = { ...entry, id: "prev" }
  const old = { ...entry, id: "old", receivedAt: 80 }
  const other = { ...entry, id: "other", triggerId: "wrong" }
  const newest = { ...entry, id: "new", receivedAt: 101 }
  const rows = [newest, entry, other, prev, old]
  const current = { ...entry, original: "old" }
  assert.equal(comparison(rows, entry, "").selected.id, "prev")
  assert.equal(comparison(rows, current, "").selected.id, "old")
  assert.equal(comparison(rows, current, "new").selected.id, "new")
  assert.equal(comparison(rows, current, "other").selected.id, "old")
  assert.deepEqual(comparison(rows, entry, "").options, [newest, prev, old])
  assert.equal(comparison([newest, prev, old], entry, "").selected.id, "old")
  assert.equal(comparison([entry, other], entry, "").selected, undefined)
})
