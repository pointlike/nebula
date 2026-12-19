import assert from "node:assert/strict"
import { readFileSync } from "node:fs"
import test from "node:test"
import { definition, draft, previewTiming, sources } from "../src/automation/form.ts"
import { agenda, dayLimit, midnight, occurrences } from "../src/automation/schedule.ts"

const agendaDay = (triggers, start, after) => agenda(triggers, start, 1, after)[0]

const us = iso => Date.parse(iso) * 1000
const now = us("2026-03-07T04:30:00Z")

test("preview agrees with shared coordinator and SDK slots at microsecond boundaries", () => {
  const fixtures = new URL("../../internal/schedule/testdata/slots.json", import.meta.url)
  for (const { from, slots, ...timing } of JSON.parse(readFileSync(fixtures, "utf8"))) {
    const expected = slots.map(us)
    assert.deepEqual(occurrences(timing, us(from), slots.length + 1, expected.at(-1)), expected)
    if (timing.cron) {
      const first = expected[0]
      assert.deepEqual(occurrences(timing, first - 1, 1), [first])
      assert.deepEqual(occurrences(timing, first, 1), [expected[1]])
    }
  }
})

test("editing an active interval keeps the stored nextAt phase, including during catch-up", () => {
  const t = { kind: "interval", id: "tick", version: 3, every: "1.001s", nextAt: now + 31, timezone: "UTC" }
  const d = draft("app/build", "Europe/Warsaw", t)
  const timing = previewTiming(d, t)
  const later = t.nextAt + 1_000_000_000 * 1_001_000
  assert.deepEqual(occurrences(timing, now, 1), [t.nextAt])
  assert.deepEqual(occurrences(timing, later - 1, 1), [later])
  assert.deepEqual(occurrences(timing, later, 1), [later + 1_001_000])
  assert.deepEqual(occurrences(previewTiming({ ...d, every: "1h" }, t), now, 1), [now + 3600e6])
  assert.deepEqual(occurrences(previewTiming(d, { ...t, paused: true }), now, 1), [now + 1_001_000])
  const config = definition("schedule", { ...d, timezone: "America/New_York" }, {}, t)
  assert.equal(config.timezone, "UTC")
  assert.equal("nextAt" in config, false)
  assert.equal("owner" in config, false)
  assert.deepEqual([config.id, config.version], ["tick", 3])
})

test("local calendar days include midnight, skip gaps, and count both instants of a fold", t => {
  const previous = process.env.TZ
  process.env.TZ = "Europe/Warsaw"
  t.after(() => {
    if (previous === undefined) delete process.env.TZ
    else process.env.TZ = previous
  })
  const hourly = { every: "1h", nextAt: now - 1800e6 }
  const halfPast = { cron: "30 2 * * *", timezone: "Europe/Warsaw" }
  for (const [from, start, hours, halfPastCount] of [
    ["2026-03-28T12:00Z", "2026-03-28T23:00Z", 23, 0],
    ["2026-10-24T12:00Z", "2026-10-24T22:00Z", 25, 2],
  ]) {
    const day = agendaDay([hourly, halfPast], midnight(us(from), 1))
    assert.equal(day.at, us(start))
    assert.equal(day.slots[0].at, day.at)
    assert.equal(day.slots.at(-1).at, day.end - 3600e6)
    assert.equal(day.end, day.at + hours * 3600e6)
    assert.equal(day.starts, hours + halfPastCount)
  }
})

test("a weekly preview agrees with independently capped days for shared and distinct calendars", () => {
  const start = midnight(now, 1)
  const daily = { cron: "15 9 * * *", timezone: "America/New_York" }
  const calendars = [daily, { ...daily }, { cron: "0 0 * * MON" }, { cron: "*/15 * * * *" }]
  const week = agenda(calendars, start, 7)
  assert.equal(week.length, 7)
  for (const day of week) {
    assert.deepEqual(day, agendaDay(calendars, day.at))
    assert.ok(day.slots.some(slot => slot.triggers.includes(daily) && slot.triggers.includes(calendars[1])))
  }
})

test("dense daily cutoff includes all exact collisions, even after pruning distinct phases", () => {
  const first = midnight(now, 1)
  const clocks = [3, 1, 2].map(n => ({ every: "1s", nextAt: first + n }))
  const cutoff = first + (dayLimit / 3 - 1) * 1e6 + 3
  const matching = { every: "1d", nextAt: cutoff }
  const day = agendaDay([...clocks, matching], first)
  assert.equal(day.limited, true)
  assert.equal(day.slots.length, dayLimit)
  assert.equal(day.starts, dayLimit + 1)
  assert.equal(day.collisions, 1)
  assert.deepEqual(day.slots.at(-1), { at: cutoff, triggers: [clocks[0], matching] })
  assert.equal(agendaDay(clocks, day.end).slots[0].at, day.end + 1)
})

test("a missing phase or unsupported zone cannot break previews for other schedules", () => {
  const missing = { every: "1h" }
  const unsupported = { cron: "0 1 * * *", timezone: "Not/AZone" }
  const good = { every: "1d", nextAt: now + 1 }
  const day = agendaDay([missing, unsupported, good], midnight(now), now)
  assert.deepEqual(day.unavailable, [missing, unsupported])
  assert.deepEqual(day.slots, [{ at: now + 1, triggers: [good] }])
})

test("a new cron defaults to the local zone; existing unzoned cron stays UTC, with advanced rules intact", () => {
  const zone = "Asia/Kathmandu"
  assert.equal(draft("app/build", zone).timezone, zone)
  for (const [cron, mode] of [["0 0 * * 0", "simple"], ["59 23 * * 1-5", "simple"], ["0 9 1 * MON", "cron"]]) {
    const d = draft("app/build", zone, { kind: "cron", cron })
    assert.equal(d.mode, mode)
    assert.deepEqual(previewTiming(d), { cron, timezone: "UTC", nextAt: undefined })
    assert.equal(definition("schedule", d, {}).cron, cron)
  }
})

test("switching types sends just the active fields, keeping static null distinct from webhook passthrough", () => {
  const d = { ...draft("app/build", "UTC"), name: "tags", revision: "pinned", secretEnv: "HOOK_KEY",
    event: "tag", provider: "gitlab", branches: "main", tags: " v1*, , v2* " }
  const tag = definition("git", d, {})
  assert.deepEqual(tag.tags, ["v1*", "v2*"])
  assert.equal(tag.authentication, "token")
  assert.equal(tag.revision, "pinned")
  assert.equal("branches" in tag, false)
  assert.equal(definition("git", { ...d, provider: "github" }, {}).authentication, "hmac")
  const hook = definition("webhook", d, null)
  assert.equal("input" in hook, false)
  assert.equal("tags" in hook, false)
  assert.equal(definition("webhook", { ...d, override: true }, null).input, null)
  assert.equal("secretEnv" in definition("schedule", d, {}), false)
})

test("completion sources exclude cross-project and indirect cycles, including paused edges", () => {
  const pipelines = ["build", "check", "deploy", "lint"].map(pipeline => ({ project: "app", pipeline }))
  pipelines.push({ project: "other", pipeline: "test" })
  const edges = [
    { id: "prod", project: "app", kind: "completion", source: "check", pipeline: "deploy" },
    { id: "test", project: "app", kind: "completion", source: "build", pipeline: "check", paused: true },
    { id: "other", project: "other", kind: "completion", source: "build", pipeline: "lint" },
  ]
  const choices = editing => sources(pipelines, edges, pipelines[0], editing).map(t => t.pipeline)
  assert.deepEqual(choices(), ["lint"])
  assert.deepEqual(choices("test"), ["check", "deploy", "lint"])
})
