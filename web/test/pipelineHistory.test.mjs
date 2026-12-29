import assert from "node:assert/strict"
import test from "node:test"
import {
  activityWindow, catalogWindow, pageStart, rankPipelines, recentBatches, recentPage,
} from "../src/pipelineHistory.ts"

const key = "shop/build", quiet = "shop/checks"
const run = (n, fields) => ({
  project: "shop", pipeline: "build", id: `run-${n}`, startedAt: n, endedAt: n + 1, status: "passed", ...fields,
})
const batch = (page, entries) => ({
  known: new Set(entries.flatMap(([k]) => page.rows.get(k).map(r => r.id))), rows: new Map(entries),
})
const ids = page => page.rows.get(key).map(r => r.id)

test("isolated diagnostics affect neither catalog ranking nor latest launch", () => {
  const failed = run(1, { status: "failed" })
  const live = [run(3, { diagnostic: true }), run(2, { pipeline: "checks" }), failed]
  assert.deepEqual([...activityWindow(live, false, "").keys], [quiet, key])
  const first = recentPage([key], live, true)
  assert.deepEqual(ids(first), ["run-1"])
  const older = recentPage([key], live.slice(0, 1), true, first, batch(first, [[key, [failed]]]))
  assert.deepEqual(ids(older), ["run-1"])
  assert.equal(older.rows.get(key)[0].status, "failed")
})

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

const pipeline = n => `shop/p${n}`
const names = count => new Map(Array.from({ length: count }, (_, n) => [pipeline(n), n]))
const launch = (n, tick, fields) => run(tick, { pipeline: `p${n}`, ...fields })

test("name paging skips history; activity, duration and phase consider matches beyond row 50", () => {
  const candidates = names(77)
  const feed = [launch(3, 10), launch(5, 9)]
  const activity = activityWindow(feed, true, "")
  const selection = (order, phase = "", offset = 0) => catalogWindow(candidates, order, phase, offset, activity)
  assert.deepEqual(selection("name", "", 50).keys, [...candidates.keys()].slice(50))
  assert.equal(pageStart(100, 50), 0)
  assert.equal(pageStart(100, 51), 50)
  const { keys, global } = selection("activity")
  assert.equal(global, true)
  assert.equal(keys.length, 77)
  assert.deepEqual(selection("duration").keys, keys)
  assert.deepEqual(selection("name", "failed").keys, keys)
  const initial = recentPage(keys, feed, true)
  const partly = recentPage(keys, feed, true, initial, batch(initial, keys.slice(0, 50).map(k => [k, []])))
  for (const order of ["activity", "duration", "name"]) {
    assert.equal(rankPipelines(keys, partly, order, "none", 30), undefined)
  }
  assert.equal(rankPipelines(keys, partly, "duration", "", 30), undefined)
  const entries = keys.slice(50).map(k => [k, []])
  entries.at(-1)[1] = [launch(76, 8, { status: "failed", endedAt: 27 }), launch(76, 5)]
  entries.at(-2)[1] = [launch(75, 7, { status: "running", phase: "queued", endedAt: undefined })]
  const complete = recentPage(keys, feed, true, partly, batch(partly, entries))
  const rank = (order, phase = "") => rankPipelines(keys, complete, order, phase, 30)
  assert.deepEqual(rank("activity").slice(0, 5), [3, 5, 76, 75, 0].map(pipeline))
  assert.deepEqual(rank("duration").slice(0, 5), [75, 76, 3, 5, 0].map(pipeline))
  assert.deepEqual(rank("name", "failed"), [pipeline(76)])
  assert.deepEqual(rank("duration", "queued"), [pipeline(75)])
  assert.deepEqual(rank("activity", "running"), [])
  assert.deepEqual(rank("activity", "passed"), [pipeline(3), pipeline(5)])
  assert.equal(rank("name", "none").length, 73)
})

test("a large catalog reads only the needed activity prefix, ignoring repeats, children and other scopes", () => {
  const candidates = names(10_000)
  const feed = [launch(7, 502), launch(7, 501), launch(1, 500, { project: "elsewhere" })]
  const first = activityWindow(feed, true, "shop")
  const select = (activity, offset = 0) => catalogWindow(candidates, "activity", "", offset, activity)
  const plan = select(first)
  assert.deepEqual(plan.keys, [])
  assert.deepEqual(plan.before, { startedAt: 500, id: "run-500" })
  const next = { startedAt: 300, id: "run-300" }
  const continued = activityWindow(feed, true, "shop", first, {
    before: plan.before, next, runs: [
      launch(9, 499, { source: "child" }), launch(10, 498, { id: "child-" + "0".repeat(64) }),
      ...Array.from({ length: 64 }, (_, n) => launch(9999 - n, 497 - n)),
    ],
  })
  const page = select(continued)
  assert.equal(page.before, undefined)
  assert.equal(page.global, undefined)
  assert.equal(page.keys.length, 50)
  assert.deepEqual(page.keys.slice(0, 4), [7, 9999, 9998, 9997].map(pipeline))
  assert.equal(select(continued, 50).before, next)
  // Only an exhausted history permits filling the remaining rows by name.
  const complete = activityWindow(feed, true, "shop", continued, { before: next, runs: [launch(12, 299)] })
  const second = select(complete, 50)
  assert.deepEqual(second.keys.slice(14, 19), [9936, 12, 0, 1, 2].map(pipeline))
  assert.equal(new Set([...page.keys, ...second.keys]).size, 100)
  assert.equal(select(complete, 9950).keys.length, 50)
})

test("activity switches to catalog batches when a busy pipeline hides the rest of the catalog", () => {
  const candidates = names(120)
  const feed = [launch(119, 300)]
  const first = activityWindow(feed, true, "")
  const older = { before: first.next, runs: Array.from({ length: 200 }, (_, i) => launch(119, 299 - i)), next: run(100) }
  const page = activityWindow(feed, true, "", first, older)
  const updated = activityWindow([launch(119, 301), ...feed], true, "", page, older)
  const selection = catalogWindow(candidates, "activity", "", 0, updated)
  assert.equal(selection.before, undefined)
  assert.equal(selection.global, true)
  assert.equal(selection.keys.length, 120)
  assert.deepEqual(catalogWindow(candidates, "activity", "", 50, updated), selection)
})

test("a cursor survives new launches, but a burst or scope change invalidates late pages", () => {
  const feed = [launch(2, 20), launch(3, 19)]
  const initial = activityWindow(feed, true, "")
  const answer = { before: initial.next, runs: [launch(4, 18)] }
  const live = [launch(3, 21), feed[0]]
  const current = activityWindow(live, true, "", initial, answer)
  assert.deepEqual([...current.keys], [3, 2, 4].map(pipeline))
  assert.equal(current.next, undefined)
  const burst = activityWindow([launch(5, 100)], true, "", initial, answer)
  assert.deepEqual([...burst.keys], [pipeline(5)])
  assert.equal(burst.next.startedAt, 100)
  const changed = activityWindow(live, true, "shop", initial, answer)
  assert.deepEqual([...changed.keys], [3, 2].map(pipeline))
  assert.equal(changed.next.startedAt, 20)
  const hidden = activityWindow(live, false, "shop", changed)
  assert.equal(activityWindow(live, true, "shop", hidden).next.startedAt, 20)
})

test("activity breaks ties with the run cursor; duration uses name order for ties and puts missing times last", () => {
  const keys = [...names(5).keys()]
  const feed = [
    launch(2, 8, { id: "z" }), launch(0, 8, { id: "a" }),
    launch(1, 6, { status: "interrupted", endedAt: undefined }), launch(4, 5, { endedAt: 5 }),
  ]
  const all = recentPage(keys, feed, false)
  assert.deepEqual(rankPipelines(keys, all, "activity", "", 10), [2, 0, 1, 4, 3].map(pipeline))
  assert.deepEqual(rankPipelines(keys, all, "duration", "", 10), [0, 2, 4, 1, 3].map(pipeline))
  assert.deepEqual(rankPipelines(keys, all, "name", "none", 10), [pipeline(3)])
})

test("recent requests respect both the 50-key limit and long project/pipeline paths", () => {
  const keys = [...names(103).keys()]
  assert.deepEqual([...recentBatches(keys)].map(params => params.size), [50, 50, 3])
  const long = keys.map((k, i) => `${"p".repeat(100)}/${String(i).padStart(100, "0")}`)
  const requests = [...recentBatches(long)]
  assert.deepEqual(requests.flatMap(params => params.getAll("key")), long)
  assert.ok(requests.every(params => params.size <= 50 && params.toString().length <= 8000))
  assert.deepEqual([...recentBatches([])], [])
})
