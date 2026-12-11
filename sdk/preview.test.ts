import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import { test } from "node:test"
import { pipeline } from "@nebula/sdk"
import { interval, schedule } from "@nebula/sdk/project"
import { previewSchedule } from "@nebula/sdk/testing"

const job = pipeline("scheduled", () => "ok")

test("SDK schedule previews match Go slots, including gaps and repeated clock times", () => {
  const file = new URL("../internal/schedule/testdata/slots.json", import.meta.url)
  const cases: { cron?: string, every?: string, timezone?: string, from: string, slots: string[] }[] =
    JSON.parse(readFileSync(file, "utf8"))
  for (const { cron, every, timezone, from, slots } of cases) {
    const trigger = cron ? schedule(cron, job, { timezone }) : interval(every!, job)
    const dates = previewSchedule(trigger, { from, count: slots.length })
    assert.deepEqual(dates, slots.map(s => new Date(s)), `${cron ?? every} ${timezone ?? "UTC"}`)
  }
})

test("Date input is exclusive and is not mutated", () => {
  const from = new Date("2026-01-01T00:00:00Z")
  const dates = previewSchedule(schedule("0 * * * *", job, { timezone: "Asia/Kathmandu" }), { from, count: 2 })
  assert.deepEqual(dates, [new Date("2026-01-01T00:15:00Z"), new Date("2026-01-01T01:15:00Z")])
  assert.equal(from.toISOString(), "2026-01-01T00:00:00.000Z")
  assert.deepEqual(previewSchedule(interval("1s", job), { from, count: 0 }), [])
})

test("reject invalid preview inputs and impossible schedules before iterating", () => {
  const options = { from: "2026-01-01T00:00:00Z", count: 1 }
  for (const cron of ["0 0 * *", "0 0 30 FEB *", "*/0 * * * *", "0 9-5 * * *", "60 * * * *", "0 0 * * 8", "1, * * * *"]) {
    assert.throws(() => previewSchedule(schedule(cron, job), options), RangeError)
  }
  for (const every of ["999ms", "1.0001s", "36501d", "-1h"]) {
    assert.throws(() => previewSchedule(interval(every, job), options), RangeError)
  }
  assert.throws(() => previewSchedule(schedule("0 0 * * *", job, { timezone: "Wrong/Zone" }), options), RangeError)
  assert.throws(() => previewSchedule({ spec: { kind: "webhook" } }, options), TypeError)
  const timer = interval("15m", job)
  assert.throws(() => previewSchedule(timer, { ...options, count: -1 }), RangeError)
  assert.throws(() => previewSchedule(timer, { from: new Date(NaN) }), RangeError)
})
