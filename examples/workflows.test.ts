import assert from "node:assert/strict"
import { hash } from "node:crypto"
import { readFileSync } from "node:fs"
import { test } from "node:test"
import { setImmediate } from "node:timers/promises"
import { exec, snapshot, type Artifact } from "@nebula/sdk/build"
import { log, readText, sha256 } from "@nebula/sdk/steps"
import { assertCalls, assertChildRuns, fixtureMocks, mock, mockChild, mockSequence, simulate, simulateEvent } from "@nebula/sdk/testing"
import ci, { checkPackage } from "./ci.ts"
import events, { acknowledged } from "./events.ts"
import partitions from "./partitions.ts"
import release, { reviewed } from "./release.ts"
import project from "./workflows/nebula.ts"

const source: Artifact = { kind: "tree", digest: "source", size: 10 }
const graph = readFileSync(new URL("./workflows/shop/graph.json", import.meta.url), "utf8")

test("CI tests only affected packages, passing one snapshot to each child", async () => {
  const result = await simulate(ci({ changed: "cart" }), {
    overrides: [mock(readText, graph), mock(snapshot, source), mock(exec, undefined)],
  })
  assert.equal(result.status, "passed")
  assertCalls(result, snapshot, 1)
  assertChildRuns(result, checkPackage, [[source, "cart"], [source, "receipt"]])
  for (const run of result.calls(checkPackage)) {
    assertCalls(run.result!, exec, [[{ input: source, argv: ["node", `${run.args[1]}/test.mjs`] }]])
  }
})

test("CI bounds each wave and waits for all dependencies before testing a shared consumer", async () => {
  const deps: Record<string, string[]> = { app: ["a", "b", "c"], a: ["lib"], b: ["lib"], c: ["lib"], lib: [] }
  const done: string[] = []
  let active = 0, peak = 0
  const result = await simulate(ci({ changed: "lib" }), {
    overrides: [mock(readText, JSON.stringify(deps)), mock(snapshot, source), mockChild(checkPackage, async (_, name) => {
      for (const dep of deps[name]) assert.ok(done.includes(dep))
      peak = Math.max(peak, ++active)
      await setImmediate()
      done.push(name)
      active--
      return name
    })],
  })
  assert.equal(result.status, "passed")
  assert.equal(peak, 2)
  assert.deepEqual(result.output.tested, ["lib", "a", "b", "c", "app"])
})

test("CI rejects malformed graphs before snapshotting and gates dependents on success", async () => {
  for (const bad of [{ money: ["missing"] }, { money: ["money"] }, { money: [], "../bad": [] }]) {
    const result = await simulate(ci(), { overrides: [mock(readText, JSON.stringify(bad)), mock(snapshot, source)] })
    assert.equal(result.status, "failed")
    assert.match(String(result.error), /Unknown dependency|cycle|Invalid package/)
    assertCalls(result, snapshot, 0)
    assertChildRuns(result, checkPackage, 0)
  }
  const result = await simulate(ci(), {
    overrides: [mock(readText, graph), mock(snapshot, source), mock(exec, Error("broken"))],
  })
  assert.equal(result.status, "failed")
  assertChildRuns(result, checkPackage, [[source, "money"]])
})

test("a lost partition result repeats once; the manifest still follows row order", async () => {
  const result = await simulate(partitions({ cents: "1,2,3,4,5", partitions: 3 }), {
    interruptions: [{ step: sha256, after: "execution" }],
    overrides: [mock(sha256, async text => {
      if (text === "[1]") await setImmediate()
      return hash("sha256", text)
    })],
  })
  assert.equal(result.status, "passed")
  const parts = [
    { start: 0, end: 1, total: 1, digest: hash("sha256", "[1]") },
    { start: 1, end: 3, total: 5, digest: hash("sha256", "[2,3]") },
    { start: 3, end: 5, total: 9, digest: hash("sha256", "[4,5]") },
  ]
  assert.deepEqual(result.output, { parts, total: 15, manifest: hash("sha256", JSON.stringify(parts)) })
  assertCalls(result, sha256, 5)
  const attempts = result.calls(sha256).filter(call => call.input === "[1]")
  assert.deepEqual(attempts.map(call => call.status), ["interrupted", "passed"])
  assert.equal(attempts[0].idempotencyKey, attempts[1].idempotencyKey)
})

test("partitions skip empty slices and reject invalid rows or limits before hashing", async () => {
  const result = await simulate(partitions({ cents: "0", partitions: 8 }), { overrides: [mock(sha256, "hash")] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output.parts, [{ start: 0, end: 1, total: 0, digest: "hash" }])
  for (const params of [{ cents: "3,,7" }, { partitions: 1.5 }, { partitions: 65 }, { concurrency: 0 }]) {
    const invalid = await simulate(partitions(params), { overrides: [mock(sha256, "hash")] })
    assert.equal(invalid.status, "failed")
    assertCalls(invalid, sha256, 0)
  }
})

const candidate = { ...source, digest: "sha256:abc" }
const published = { ...source, digest: "publication" }
const approve = { signal: reviewed, key: "stable", data: "approve" }
const fixtures = [mock(snapshot, source), mock(log, undefined)]

test("release smoke-tests the exact package it later publishes, only after approval", async () => {
  const scenario = JSON.parse(readFileSync(new URL("./workflows/release.json", import.meta.url), "utf8"))
  const result = await simulate(release(), {
    overrides: fixtureMocks(scenario),
    signals: [{ signal: reviewed, key: "stable", data: scenario.signals[reviewed.signalName].output, after: "2m" }],
  })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, { channel: "stable", outcome: "published", artifact: published })
  assert.deepEqual(result.calls(exec).map(c => [c.name, c.input.input, c.elapsedMs]), [
    ["package", source, 0], ["smoke-test", candidate, 0], ["publish", candidate, 120000],
  ])
})

test("a rejection, wrong channel or invalid review cannot publish", async () => {
  const overrides = [...fixtures, mockSequence(exec, candidate, undefined)]
  for (const [signal, outcome] of [
    [{ ...approve, data: "reject" }, "rejected"], [{ ...approve, key: "canary" }, "expired"],
  ] as const) {
    const result = await simulate(release(), { overrides, signals: [signal] })
    assert.equal(result.status, "passed")
    assert.equal(result.output.outcome, outcome)
    assertCalls(result, exec, 2)
  }
  const invalid = await simulate(release(), { overrides, signals: [{ ...approve, data: true }] })
  assert.equal(invalid.status, "failed")
  assertCalls(invalid, exec, 2)
})

test("publication errors fail the run and identify the candidate for diagnosis", async () => {
  const result = await simulate(release(), {
    overrides: [...fixtures, mockSequence(exec, candidate, undefined, Error("store unavailable"))],
    signals: [approve],
  })
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /store unavailable/)
  assert.match(result.calls(log)[1].input, /failed.*sha256:abc/)
})

test("opening an incident launches a page; a delayed answer routes to that run only", async () => {
  const opened = simulateEvent(project, "pager", { id: "open-1", type: "incident.opened", data: "api" })
  assert.equal(opened.status, "accepted")
  assert.deepEqual(opened.triggers, { page: { status: "matched", input: { incident: "api" } } })
  const data = { runId: "page-1", key: "api:1", responder: "sam" }
  const answered = simulateEvent(project, "pager", { id: "ack-1", type: "page.answered", data })
  assert.equal(answered.status, "accepted")
  assert.deepEqual(answered.triggers, {})
  assert.equal(simulateEvent(project, "pager", { type: "page.answered", data: {} }).status, "invalid")
  const answer = answered.signals.answer!
  assert.deepEqual(answer, { pipeline: "events", signal: acknowledged.signalName, runId: "page-1", key: "api:1", data: "sam" })
  const result = await simulate(events({ incident: "api" }), {
    runId: answer.runId, overrides: [mock(log, undefined)],
    signals: [{ signal: acknowledged, key: answer.key, data: answer.data, after: "45s" }],
  })
  assert.equal(result.status, "passed")
  assert.equal(result.elapsedMs, 45000)
  assert.deepEqual(result.output, { incident: "api", outcome: "acknowledged", attempt: 1, responder: "sam" })
  assertCalls(result, log, [[JSON.stringify({ runId: "page-1", key: "api:1" })]])
})

test("an answer at the deadline misses the first page; retry once with a fresh key, then escalate", async () => {
  const result = await simulate(events(), {
    overrides: [mock(log, undefined)],
    signals: [{ signal: acknowledged, key: "outage:1", data: "sam", after: "1m" }],
  })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, { incident: "outage", outcome: "escalated" })
  assert.deepEqual(result.calls(log).map(c => c.elapsedMs), [0, 65000, 125000])
  assert.equal(JSON.parse(result.calls(log)[1].input).key, "outage:2")
})
