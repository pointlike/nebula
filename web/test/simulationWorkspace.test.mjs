import assert from "node:assert/strict"
import test from "node:test"
import { delta, value } from "../src/simulations/comparison.ts"
import { clock, parseUs } from "../src/simulations/time.ts"
import { apply, experiments, summarize } from "../src/simulations/study.ts"
import { defaults, scenario } from "../src/simulation.ts"

test("trying a measured change starts from the simulated fleet and keeps prior settings intact", () => {
  const w = { agents: [{ pool: "gpu" }, { pool: "gpu" }, { pool: "linux" }] }
  const study = { source: "history", draft: defaults() }
  study.draft.fleet = [{ name: "gpu", slots: 2 }]
  study.draft.steps = [{ name: "test", multiplier: .6 }]
  study.draft.workload = [{ name: "kernel/ci", frequency: 1.5 }]
  const run = { ...study, report: { candidate: w } }
  const first = scenario(study.draft, w)
  const trial = (kind, target) => scenario(apply(run, { kind, target }, w).draft, w)
  assert.deepEqual(trial("pool", "gpu").fleet, { gpu: { replicas: 3, slots: 2 } })
  assert.equal(trial("step", "test").steps.test.multiplier, .48)
  assert.equal(trial("sweep", "2.5").frequency, 2.5)
  assert.deepEqual(trial("sweep", "2.5").workload, first.workload)
  assert.deepEqual(scenario(study.draft, w), first)
  assert.throws(() => trial("removal", "gpu-a"))
})

test("history keeps the reproducible draft and summary without retaining playback", () => {
  const c = { passed: 1, trace: [{}], series: [{}], agents: [{}], pipelines: [{}], steps: [{}] }
  const run = { source: "history", draft: defaults(), id: 2, report: { candidate: c, durationUs: 120e6 } }
  const saved = summarize(run)
  assert.deepEqual(saved.metrics, { passed: 1 })
  assert.deepEqual(saved.draft, run.draft)
  assert.equal(saved.source, run.source)
  assert.equal(saved.durationUs, run.report.durationUs)
  assert.ok(!("report" in saved))
  assert.equal(c.trace.length, 1)
})

test("guided faults land on traffic, and changing fleets grow relative to each snapshot", () => {
  const w = { from: 1000, to: 3600e6 + 1000, changes: 2, firstArrivalUs: 3599e6 + 123456,
    agents: [{ id: "original", pool: "" }, { id: "later", pool: "" }], firstAgent: "later", names: ["compile"] }
  const items = experiments(w)
  assert.equal(items.length, 7)
  const { study } = items.find(row => row.name === "Agent maintenance")
  const fault = scenario(study.draft, w).faults[0]
  assert.equal(fault.agent, "later")
  assert.equal(parseUs(fault.at), w.firstArrivalUs)
  assert.ok(parseUs(fault.duration) < 1e6)
  const addOne = s => apply({ ...s, report: { candidate: { agents: w.agents } } }, { kind: "pool", target: "" }, w)
  const first = addOne(study)
  assert.deepEqual(scenario(addOne(first).draft, w).fleet, { "": { extraReplicas: 2 } })
  assert.equal(first.draft.fleet[0].extraReplicas, 1)
  first.draft.fleet = [{ name: "", replicas: 3, slots: 2 }]
  assert.deepEqual(scenario(addOne(first).draft, w).fleet, { "": { replicas: 4, slots: 2 } })
  const empty = experiments({ ...w, agents: [], names: [], firstAgent: "" })
  assert.deepEqual(empty.map(e => e.name), ["Traffic increase", "Custom scenario"])
})

test("latency changes do not reward missing, dropped or failed work", () => {
  const base = { completed: 100, arrivals: 100, p95Us: 12e6, throughput: 100 }
  const faster = { ...base, p95Us: 8e6 }
  const show = patch => delta("p95Us", { ...faster, ...patch }, base)
  assert.deepEqual(show({}), { text: "−4s", tone: "green" })
  for (const patch of [{ unfinished: 1 }, { failed: 1 }, { indeterminate: 1 }, { arrivals: 50 }]) {
    assert.equal(show(patch).tone, undefined)
  }
  assert.equal(show({ completed: 0 }).text, "—")
  assert.equal(value("p95Us", { completed: 0 }), "—")
  assert.equal(delta("throughput", { ...base, throughput: 200 }, base).tone, undefined)
})

test("timeline offsets keep compound Go durations and reject partial input", () => {
  assert.equal(parseUs("1h2m3.05s4ms"), 3723054000)
  assert.equal(parseUs("0"), 0)
  assert.equal(parseUs("40µs"), 40)
  assert.ok(Number.isNaN(parseUs("3 minutes")))
  assert.equal(clock(parseUs("14m57s")), "14:57")
  assert.equal(clock(parseUs("90m")), "1:30:00")
})
