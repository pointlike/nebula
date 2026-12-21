import assert from "node:assert/strict"
import test from "node:test"
import { activitySummary } from "../src/overviewActivity.ts"

const summary = (...series) => activitySummary({ from: 0, to: 24 * 3600e6, series })
const empty = { passed: 0, failed: 0, canceled: 0 }

test("the Overview pass rate excludes cancellations while the chart includes them", () => {
  const activity = summary({ passed: 2, failed: 1, canceled: 1 }, empty, { passed: 0, failed: 0, canceled: 5 })
  assert.equal(activity.completed, 9)
  assert.equal(activity.passRate, 66.7)
  assert.equal(activity.scale, 6)
  assert.equal(activity.bars.length, 3)
  assert.equal(activity.bars[0]["--failed"], "25%")
  assert.equal(activity.bars[0]["--canceled"], "50%")
  assert.equal(activity.bars[1]["--height"], "0%")
  assert.equal(activity.bars[2]["--canceled"], "100%")
})

test("empty, canceled-only and failed-only windows distinguish no pass rate from zero", () => {
  assert.deepEqual(summary(empty).bars, [])
  assert.equal(summary().passRate, undefined)
  const canceled = summary({ ...empty, canceled: 2 })
  assert.equal(canceled.passRate, undefined)
  assert.equal(canceled.bars[0]["--height"], "100%")
  assert.equal(summary({ ...empty, failed: 1 }).passRate, 0)
})
