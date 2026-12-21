import assert from "node:assert/strict"
import test from "node:test"
import { condition, filterItems, inventoryPage, sourceRoutes } from "../src/automation/listing.ts"
import { route } from "../src/automation/routes.ts"
import { editable } from "../src/trigger.ts"

const trigger = { id: "tr", name: "nightly", project: "site", pipeline: "build", kind: "cron", cron: "0 9 * * 1-5", owner: "dashboard" }
const subscription = { ...trigger, id: "sub", name: "publish", owner: "code", kind: "subscription", event: "deploy", stream: "repo" }
const source = { id: "src", name: "repo", project: "site", kind: "webhook", subscriptions: ["sub"], events: ["deploy"], pending: 3 }
const filter = (items, options) => filterItems(items, options, item => item.error || "", () => "")

test("trigger counts share owner, type and search criteria across status tabs", () => {
  const triggers = [trigger, { ...trigger, id: "other", kind: "interval", every: "15m", paused: true },
    { ...trigger, id: "bad", error: "Target disabled" }, subscription, { ...trigger, pipeline: "lint" }]
  const f = { search: "Site / Build", owner: "dashboard", kind: "schedule", status: "Issue" }
  const { counts, rows } = filter(triggers, f)
  assert.deepEqual(counts, { All: 3, Active: 1, Paused: 1, Issue: 1, Pending: 0 })
  assert.deepEqual(rows.map(t => t.id), ["bad"])
  assert.equal(filter(triggers, { ...f, kind: "cron", status: "Paused" }).rows.length, 0)
  assert.deepEqual(filter(triggers, { owner: "code", search: "repo" }).rows, [subscription])
  assert.equal(condition(trigger), "Weekdays at 09:00 · UTC")
})

test("pending counts sources independently of pause, issues and backlog volume", () => {
  const items = [source, { ...source, paused: true, pending: 10 }, { ...source, error: "Key missing", pending: 0 }]
  const { counts, rows } = filter(items, { search: "DEPLOY", status: "Pending" })
  assert.deepEqual(counts, { All: 3, Active: 1, Paused: 1, Issue: 1, Pending: 2 })
  assert.deepEqual(rows, items.slice(0, 2))
  assert.equal(editable(source), false)
  assert.equal(editable(subscription), false)
  assert.equal(editable(trigger), true)
})

test("routes use published IDs and distinguish subscriptions from signals", () => {
  const triggers = new Map([["sub", subscription], ["other", { ...subscription, pipeline: "ignored" }]])
  const signals = { approved: { pipeline: "release" }, stopped: { pipeline: "build" } }
  assert.deepEqual(sourceRoutes({ ...source, signals }, triggers), {
    label: "1 subscription · 2 signals", targets: ["build", "release"],
  })
  assert.deepEqual(sourceRoutes({ ...source, subscriptions: null }, triggers), { label: "No routes", targets: [] })
})

test("legacy editor parameters on a code-managed source cannot open the trigger form", () => {
  const detail = route("@sources?edit&id=src")
  assert.equal(detail.page, "sources")
  assert.equal(detail.query.get("detail"), "src")
  assert.equal(route("@sources?new").page, "sources")
  assert.equal(route("@sources/test?source=src").page, "test")
})

test("paging bounds mounted rows and survives inspection, filters and a shrinking inventory", () => {
  const rows = Array.from({ length: 51 }, (_, n) => n)
  assert.deepEqual(inventoryPage(rows, 4), { page: 3, pages: 3, start: 50, rows: [50] })
  assert.equal(inventoryPage(rows, NaN).rows.length, 25)
  assert.equal(inventoryPage(rows.slice(0, 24), 2).page, 1)
  const list = route("@triggers?triggerPage=3&sourcePage=2&triggerOwner=code")
  assert.equal(list.href({ inspect: "trigger:tr" }), "#@triggers?triggerPage=3&sourcePage=2&triggerOwner=code&inspect=trigger%3Atr")
  const edit = route(list.href({ trigger: "tr", from: "list" }, "edit").slice(1))
  assert.equal(edit.href({}, "triggers"), list.href({}))
  assert.equal(list.href({ project: "site" }), "#@triggers?triggerOwner=code&project=site")
})
