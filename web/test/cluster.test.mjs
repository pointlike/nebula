import assert from "node:assert/strict"
import test from "node:test"
import {
  agentHref, agentsHref, clusterRoute, executing, pageSize, queueHref, selectedWork, snapshot, workHref,
} from "../src/cluster/types.ts"

const route = href => clusterRoute(href.slice(1))
const lease = {
  run: "suite/one?x=3 +&%#", invocation: 12, attempt: 2, handler: "exec", state: "queued",
  queue: "pool/one?+&%# δ", priority: "low", effectivePriority: "high", queuedAt: 123,
}

test("deep links keep arbitrary names, tool context and page boundaries out of scheduler parameters", () => {
  const agent = route(agentHref("a/1 ?&=x+ü", "work", "maintenance"))
  assert.equal(agent.selected, "a/1 ?&=x+ü")
  assert.equal(agent.detail, "work")
  assert.equal(agent.base, agentsHref("maintenance"))
  assert.equal(agent.url, "/api/cluster?view=agents")
  assert.equal(route(queueHref()).url, "/api/cluster?view=queues")
  const target = route(workHref(lease, "queued", pageSize))
  assert.equal(target.name, lease.queue)
  assert.equal(target.base, queueHref(lease.queue, "queued", pageSize))
  assert.equal(target.list, route(target.base).url)
  assert.deepEqual(Object.fromEntries(new URL(target.url, "http://localhost").searchParams), {
    view: "queues", queue: lease.queue, offset: "50", limit: "50", selectedRun: lease.run,
    invocation: "12", attempt: "2",
  })
  assert.equal(route(workHref(lease, "running", pageSize)).offset, 0)
  assert.equal(route(queueHref("media", "queued", 65)).offset, pageSize)
})

test("ignore malformed or incomplete selectors and never forward a view or legacy run filter", () => {
  assert.equal(route("#@cluster/queues/%GG?run=x&view=agents").url, "/api/cluster?view=queues")
  assert.equal(route("#@cluster?tool=queued&offset=100").offset, 0)
  for (const bad of ["", "-1", "1.5", "NaN", "1e90"]) {
    const r = route(`#@cluster/queues/build/queued?offset=${bad}&invocation=1&run=foo&attempt=${bad}&limit=0`)
    assert.equal(r.selected, "")
    assert.equal(r.url, "/api/cluster?view=queues&queue=build&limit=50")
  }
})

test("off-page selection follows only the same attempt from ready to assigned and executing", () => {
  const target = route(workHref(lease))
  const selected = { ...lease, blocked: { local: "pool mismatch" } }
  const raw = { at: 456, runs: [{ id: lease.run, pipeline: "proj/build" }], total: 78 }
  const ready = snapshot({ ...raw, selected, waiting: [{ ...lease, invocation: 4 }] })
  assert.equal(selectedWork(ready, target).blocked.local, "pool mismatch")
  assert.equal(ready.selected.step, "exec")
  assert.equal(ready.selected.pipeline, "proj/build")
  assert.equal(ready.selected.queuedAt, 123)
  assert.equal(ready.at, 456)
  assert.equal(ready.total, 78)
  assert.equal(ready.waiting[0].blocked, undefined)
  assert.equal(selectedWork(ready, route(workHref({ ...lease, queue: "other" }))), undefined)
  for (const state of ["offered", "accepted", "authorized", "running", "stopping"]) {
    const data = snapshot({ ...raw, active: [{ ...lease, state, agent: "a" }] })
    const active = selectedWork(data, target)
    assert.equal(executing(active), ["running", "stopping"].includes(state))
    assert.equal(route(workHref(active)).tab, executing(active) ? "running" : "queued")
    assert.equal(selectedWork(data, route(workHref({ ...lease, attempt: 3 }))), undefined)
  }
  assert.equal(selectedWork(snapshot({ at: 789 }), target), undefined)
})

test("samples are bound to an exact assignment and never carried across refreshes", () => {
  const sample = { ...lease, agent: "worker", at: 123, usage: { cpuUs: 456 } }
  const active = [{ ...lease, agent: sample.agent, step: "Test", state: "running" }]
  const data = snapshot({ at: 234, active, usage: [sample], runs: [{ id: lease.run }] })
  assert.equal(data.active[0].sample.usage.cpuUs, 456)
  assert.equal(data.active[0].step, "Test")
  assert.equal(data.active[0].pipeline, "")
  assert.equal(data.runs[0].priority, "normal")
  assert.equal(data.runs[0].queue, "default")
  for (const other of [{ attempt: 1 }, { agent: "other" }, { invocation: 3 }, { run: "earlier" }]) {
    assert.equal(snapshot({ active, usage: [{ ...sample, ...other }] }).active[0].sample, undefined)
  }
  assert.equal(snapshot({ active }).active[0].sample, undefined)
  assert.deepEqual(snapshot({ at: 234, waiting: null }).waiting, [])
  assert.deepEqual(data.history, [])
})
