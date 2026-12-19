import assert from "node:assert/strict"
import test from "node:test"
import { route, activity } from "../src/automation/routes.ts"

const follow = hash => route(hash.slice(1))

test("trigger bookmarks, source drill-down and browser back preserve their filters", () => {
  const view = route("@triggers?id=tr_a&triggerSearch=publish&project=app")
  assert.equal(view.query.get("inspect"), "trigger:tr_a")
  const source = follow(view.href({ detail: "src_a", inspect: "" }, "sources"))
  const history = follow(source.href({ events: "all", eventPage: "3" }))
  const receipt = follow(history.href({ inspect: "event:rcpt_a" }))
  assert.equal(receipt.href({ inspect: "" }), history.href({}))
  const dry = follow(receipt.href({ source: "src_a", load: "rcpt_a", inspect: "" }, "test"))
  assert.equal(dry.page, "test")
  assert.equal(dry.query.get("load"), "rcpt_a")
  assert.equal(dry.href({ detail: "src_a" }, "sources"), source.href({}))
  assert.equal(source.href({}, "triggers"), view.href({ inspect: "" }))
})

test("pipeline editing stays scoped while activity can cross delivery boundaries", () => {
  const path = "@pipelines/site/build/triggers"
  const edit = route(path + "?id=orig&edit", path)
  assert.equal(edit.page, "edit")
  assert.equal(edit.query.get("trigger"), "orig")
  assert.equal(edit.href({ inspect: "trigger:orig" }, "triggers"), "#" + path + "?inspect=trigger%3Aorig")
  const history = follow(edit.href({ ...activity(), project: "site", activityPipeline: "build", activityScope: "deliveries" }, "activity"))
  assert.equal(history.page, "activity")
  assert.equal(history.query.get("activityPipeline"), "build")
  assert.ok(!history.query.has("trigger"))
  const next = follow(history.href({ project: "tools" }))
  assert.ok(!next.query.has("activityPipeline"))
})
