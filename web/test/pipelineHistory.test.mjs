import assert from "node:assert/strict"
import test from "node:test"
import { recentPage } from "../src/pipelineHistory.ts"

const key = "shop/build", quiet = "shop/checks"
const run = (n, fields) => ({
  project: "shop", pipeline: "build", id: `run-${n}`, startedAt: n, endedAt: n + 1, status: "passed", ...fields,
})
const batch = (page, entries) => ({
  known: new Set(entries.flatMap(([k]) => page.rows.get(k).map(r => r.id))), rows: new Map(entries),
})
const ids = page => page.rows.get(key).map(r => r.id)

test("a complete shell needs no backfill; child runs do not count toward the twelve", () => {
  const child = run(20, { id: "child-" + "0".repeat(64) })
  const live = [child, ...Array.from({ length: 11 }, (_, i) => run(15 - i))]
  const all = recentPage([key, quiet], live, false)
  assert.equal(all.missing.size, 0)
  assert.equal(ids(all).length, 11)
  assert.deepEqual(all.rows.get(quiet), [])
  // The shell temporarily hides next when the selected run changes.
  assert.deepEqual([...recentPage([key, quiet], live, true, all).missing], [key, quiet])
  assert.deepEqual([...recentPage([key], live, true).missing], [key])
  const full = recentPage([key, quiet], [run(30), ...live, run(1)], true)
  assert.deepEqual([...full.missing], [quiet])
  assert.equal(ids(full).length, 12)
  assert.equal(ids(full).at(-1), "run-5")
})

test("the latest run keeps its activity through a queue transition and an off-page wait", () => {
  const active = run(10, { status: "running", phase: "running", executing: 2, queued: 1, endedAt: undefined })
  const page = recentPage([key], [active], true)
  assert.equal(page.rows.get(key)[0].executing, 2)
  const queued = run(11, { status: "running", phase: "queued", reason: "capacity", queued: 1, endedAt: undefined })
  const next = recentPage([key], [queued, active], true, page)
  assert.equal(next.rows.get(key)[0].reason, "capacity")
  assert.equal(next.rows.get(key)[0].executing, undefined)
  const other = run(12, { pipeline: "checks" })
  const overlap = recentPage([key], [other, queued], true, next)
  const shifted = recentPage([key], [other], true, overlap)
  assert.equal(shifted.rows.get(key)[0].queued, 1)
  assert.deepEqual(shifted.pending, [key])
  const waiting = run(11, { status: "waiting", phase: "waiting", reason: "signal", wakeAt: 123, endedAt: undefined })
  const updated = recentPage([key], [other], true, shifted, batch(shifted, [[key, [waiting, run(10)]]]))
  assert.equal(updated.rows.get(key)[0].reason, "signal")
  assert.equal(updated.rows.get(key)[0].wakeAt, 123)
})

test("a late backfill cannot undo a live completion or lose a launch displaced during the request", () => {
  const waiting = run(10, { status: "running", phase: "queued", endedAt: undefined })
  const first = recentPage([key, quiet], [waiting, run(9)], true)
  const next = recentPage([key, quiet], [run(11), run(10)], true, first)
  const outside = n => run(n, { project: "another" })
  const shifted = recentPage([key, quiet], [outside(12), run(11)], true, next)
  const response = batch(first, [[key, [waiting, run(9), run(8)]], [quiet, []]])
  const loaded = recentPage([key, quiet], [outside(13), outside(12)], true, shifted, response)
  assert.deepEqual(ids(loaded), ["run-11", "run-10", "run-9", "run-8"])
  assert.equal(loaded.rows.get(key)[1].status, "passed")
  assert.deepEqual(loaded.pending, [])
  assert.equal(loaded.missing.size, 0)
  const continued = recentPage([key, quiet], [outside(14), outside(13)], true, loaded, response)
  assert.deepEqual(ids(continued), ids(loaded))
  assert.equal(continued.missing.size, 0)
})

test("a displaced head invalidates quiet strips; changing pages discards old rows and answers", () => {
  const first = recentPage([key, quiet], [run(20)], true)
  const response = batch(first, [[key, [run(20)]], [quiet, [run(1)]]])
  const loaded = recentPage([key, quiet], [run(20)], true, first, response)
  const burst = recentPage([key, quiet], [run(99)], true, loaded, response)
  assert.equal(burst.generation, loaded.generation + 1)
  assert.deepEqual([...burst.missing], [key, quiet])
  assert.deepEqual(burst.rows.get(quiet), [])
  const page = recentPage([key], [run(20)], true, loaded, response)
  assert.equal(page.rows.size, 1)
  const reopened = recentPage([quiet], [run(20)], true, page, response)
  assert.deepEqual([...reopened.missing], [quiet])
  assert.deepEqual(reopened.rows.get(quiet), [])
})

test("overlapping snapshots keep the last twelve even after all of them leave the shell", () => {
  const feed = Array.from({ length: 12 }, (_, i) => run(12 - i))
  const first = recentPage([key], feed, true)
  let page = first
  for (let n = 13; n <= 80; n++) {
    feed.unshift(run(n, { pipeline: "checks" }))
    feed.pop()
    page = recentPage([key], feed, true, page)
    assert.equal(page.missing.size, 0)
    assert.deepEqual(ids(page), ids(first))
  }
  const next = recentPage([key], [run(81), ...feed.slice(0, -1)], true, page)
  assert.deepEqual(ids(next), ["run-81", ...ids(first).slice(0, -1)])
})

test("only unfinished runs outside the feed need polling; responses respect cursor ties and removal", () => {
  const active = run(10, { status: "running", phase: "waiting", endedAt: undefined })
  const older = run(3, { status: "interrupted", endedAt: undefined })
  const first = recentPage([key], [active], true)
  const response = batch(first, [[key, [active, run(10, { id: "run-z" }), older]]])
  const loaded = recentPage([key], [active], true, first, response)
  assert.deepEqual(ids(loaded), ["run-z", "run-10", "run-3"])
  assert.deepEqual(loaded.pending, [key])
  const refreshed = recentPage([key], [active], true, loaded, batch(loaded, [[key, [active]]]))
  assert.deepEqual(ids(refreshed), ["run-10"])
  assert.equal(refreshed.rows.get(key)[0].phase, "waiting")
  assert.deepEqual(refreshed.pending, [])
})
