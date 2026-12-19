import assert from "node:assert/strict"
import test from "node:test"
import {
  buckets, busy, chart, eventIndex, eventLimit, eventWindow, filterLanes, position, stamp, timeline, viewport,
} from "../src/simulations/playback.ts"

const point = (atUs, running, queued) => ({ atUs, running, queued })
const playback = (candidate, faults = []) => timeline({ durationUs: 60e6, candidate }, { faults })
const event = (type, atUs, running, invocation, run = 1) => ({
  type, ...point(atUs, running, 0), agent: "builder", run, invocation, step: `step-${invocation}`,
})

test("only settled queue levels count toward peak; concurrent commands can stop independently", () => {
  const d = playback({ trace: [
    { type: "queued", ...point(5, 0, 3) },
    event("started", 5, 1, 1),
    event("started", 5, 2, 2),
    { type: "queued", ...point(8, 2, 1) },
    event("pending", 10, 1, 1),
    event("completed", 14, 1, 1),
    { type: "aborted", run: 1, ...point(16, 1, 0) },
    { type: "finished", run: 1, ...point(16, 0, 0) },
  ] })
  const lane = d.lanes[0]
  assert.equal(d.read(4).running, 0)
  assert.equal(d.read(5).running, 2)
  assert.equal(d.peak.atUs, 8)
  assert.equal(d.activity(lane, 9).count, 2)
  assert.equal(d.activity(lane, 10).command.step, "step-2")
  assert.equal(d.activity(lane, 14).count, 1)
  assert.equal(d.activity(lane, 16).count, 0)
  assert.equal(d.read(14).completed, 0)
  assert.equal(d.read(16).completed, 1)
})

test("a trace limit can split one timestamp; never extend that state or a busy lane into sampled time", () => {
  const d = playback({
    truncated: true,
    trace: [event("started", 0, 1, 1), { type: "queued", ...point(8, 1, 7) }],
    series: [point(0, 1, 0), point(10, 2, 2), point(20, 1, 0)],
  })
  assert.equal(d.read(7).running, 1)
  assert.equal(d.read(8), undefined)
  assert.equal(d.read(19).queued, 2)
  assert.equal(d.peak.atUs, 10)
  assert.equal(d.activity(d.lanes[0], 8), undefined)
  const after = { start: 8, end: 20 }
  assert.equal(busy(d.lanes[0], after, d.cutoff), "")
  assert.equal(chart(d.points, after, d.cutoff, false).layers[0].stroke, "")
})

test("an outage can delay the finish acknowledgement after a workspace abort", () => {
  const d = playback({ trace: [
    { type: "queued", run: 1, ...point(0, 0, 1) },
    { type: "queued", run: 1, ...point(0, 0, 2) },
    { ...event("started", 0, 1, 1), queued: 1 },
    { type: "fault", detail: "outage coordinator", ...point(1, 1, 1) },
    { type: "aborted", run: 1, detail: "mutable workspace lost", ...point(2, 1, 1) },
    { type: "finished", run: 1, ...point(6, 0, 0) },
  ] })
  assert.equal(d.trace[4].running, 1)
  assert.deepEqual(d.read(3), { ...point(2, 0, 0), completed: 0 })
  assert.equal(d.activity(d.lanes[0], 3).count, 0)
  assert.equal(d.read(6).completed, 1)
})

test("faults can outlast the trace; recovery is relative to first active fault, not the service restore", () => {
  const faults = [
    { type: "drain", at: "15s", duration: "10s", scope: "agent", target: "gpu-b" },
    { type: "failure", value: 0, at: "2s", duration: "1s" },
    { type: "outage", at: "5s", duration: "2s" },
  ]
  const d = playback({ series: [point(0, 0, 0)], serviceRecoveryUs: 20e6, recoveryUs: 31e6 }, faults)
  assert.deepEqual(d.faults.map(f => [f.start, f.end]), [[5e6, 7e6], [15e6, 25e6]])
  assert.equal(d.recovery, 36e6)
  const down = playback({ unrecovered: true, recoveryUs: 55e6 }, [{ ...faults[2], duration: "" }])
  assert.equal(down.faults[0].end, 60e6)
  assert.equal(down.recovery, undefined)
  const edge = playback({ unrecovered: true }, [{ ...faults[2], at: "60s" }])
  assert.equal(edge.faults[0].start, 60e6)
  assert.equal(edge.recovery, undefined)
})

test("overview averages integrate virtual time, retaining short spikes and clipping edge intervals", () => {
  const points = [point(0, 2, 1), point(11, 0, 11), point(12, 4, 1), point(22, 3, 0)]
  const rows = buckets(points, { start: 2, end: 24 }, 10)
  assert.deepEqual(rows.map(p => [p.running, p.queued]), [[1.8, 2], [4, 1], [3, 0]])
  assert.equal(rows[0].max.queued, 11)
  assert.equal(rows[0].max.running, 2)
  assert.deepEqual(viewport(24, 10, 23), { start: 14, end: 24 })
  // Moving past the spike must not change the vertical scale.
  const ticks = view => chart(points, view, Infinity, false).ticks
  assert.deepEqual(ticks({ start: 12, end: 22 }), ticks({ start: 0, end: 24 }))
})

test("event stepping preserves order inside a timestamp without changing settled counts or lanes", () => {
  const d = playback({ trace: [
    { type: "queued", run: 1, step: "step-1", ...point(0, 0, 1) },
    event("started", 0, 1, 1),
    event("completed", 0, 0, 1),
    event("started", 0, 1, 2, 2),
    event("started", 4, 2, 1, 3),
    { ...event("started", 7, 3, 1, 4), agent: "builder-2" },
  ] })
  const { match } = eventIndex(d.trace)
  const all = match({})
  assert.equal(eventWindow(d.trace, all, 0).current, 3)
  assert.deepEqual(eventWindow(d.trace, all, 0, 0), { start: 0, current: 0, previous: undefined, next: 1 })
  assert.deepEqual(eventWindow(d.trace, all, 0, 2), { start: 0, current: 2, previous: 1, next: 3 })
  assert.equal(d.trace[2].running, 0)
  assert.equal(d.read(0).running, 1)
  assert.equal(d.activity(d.lanes[0], 0).command.run, 2)
  assert.deepEqual(match({ run: "1" }), [0, 1, 2])
  const started = match({ agent: "builder", step: "step-1", type: "started" })
  assert.deepEqual(started, [1, 4])
  assert.deepEqual(eventWindow(d.trace, started, 0, 2), { start: 0, current: undefined, previous: 1, next: 4 })
  assert.equal(eventWindow(d.trace, started, 1).previous, 1)
  assert.deepEqual(match({ agent: "builder-2", run: "1" }), [])
  assert.deepEqual(match({ type: "pending" }), [])
})

test("a 10,000-event cutoff at zero keeps all transitions inspectable but only plots the settled sample", () => {
  const trace = Array.from({ length: 10000 }, (_, i) => ({ type: "queued", run: i + 1, ...point(0, 0, i + 1) }))
  const sample = { ...point(0, 350, 42), completed: 8 }
  const d = playback({ trace, truncated: true, series: [sample] })
  const { match } = eventIndex(trace)
  const all = match({})
  const last = eventWindow(trace, all, 0, 9999)
  assert.equal(all.slice(last.start, last.start + eventLimit).length, 7)
  assert.equal(last.current, 9999)
  assert.equal(last.next, undefined)
  assert.deepEqual(match({ run: "10000" }), [9999])
  assert.deepEqual(d.read(0), sample)
  assert.equal(d.max, 350)
  assert.deepEqual(d.lanes, [])
  assert.equal(d.work, undefined)
})

test("fit work ignores distant fleet and control events but retains unfinished work and precise offsets", () => {
  const day = 86400e6
  const start = 3 * day + 1001, end = start + 5
  const trace = [
    { type: "fault", ...point(0, 0, 0) },
    event("started", start, 1, 1),
    event("completed", end, 0, 1),
    { type: "fleet", ...point(6 * day, 0, 0) },
  ]
  const data = candidate => timeline({ durationUs: 7 * day, candidate }, { faults: [] })
  const d = data({ trace })
  assert.deepEqual(d.work, { start, end })
  assert.equal(stamp(start), "72:00:00.001001")
  assert.equal(stamp(end, 5), "72:00:00.001006")
  assert.equal(position(d.work, start + 1), 20)
  assert.deepEqual(data({ trace: trace.slice(0, 2), unfinished: 1 }).work, { start, end: 7 * day })
})

test("a sampled-only timeline has no synthetic agent activity or trace before its first sample", () => {
  const d = playback({ agents: [{ id: "worker" }], series: [{ ...point(10, 5, 1), completed: 10 }] })
  assert.equal(d.read(0), undefined)
  assert.equal(d.read(11).completed, 10)
  assert.deepEqual(d.lanes, [])
  const view = viewport(0, 0, 0)
  assert.deepEqual(view, { start: 0, end: 0 })
  assert.equal(position(view, 0), 0)
  assert.equal(chart(d.points, view, d.cutoff, false).layers[0].samples, "")
})

test("large fleets show busy agents first and stay searchable by ID and pool", () => {
  const agents = Array.from({ length: 10000 }, (_, i) => ({ id: `agent-${i}`, pool: i === 7000 ? "GPU" : "cpu" }))
  const d = playback({ agents, trace: [{ ...event("started", 0, 1, 1), agent: "agent-9999" }] })
  assert.equal(d.lanes[0].id, "agent-9999")
  assert.equal(filterLanes(d.lanes, " gPu ")[0].id, "agent-7000")
  assert.equal(filterLanes(d.lanes, "AGENT-9001")[0].id, "agent-9001")
  assert.deepEqual(filterLanes(d.lanes, "missing"), [])
})
