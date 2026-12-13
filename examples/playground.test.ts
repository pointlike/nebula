import assert from "node:assert/strict"
import { test } from "node:test"
import { exec } from "@nebula/sdk/build"
import { mock, previewSchedule, simulate, simulateEvent } from "@nebula/sdk/testing"
import transform from "./playground/projects/analytics/transform.ts"
import reports from "./playground/projects/analytics/reports.ts"
import media from "./playground/projects/media.ts"
import operations from "./playground/projects/operations.ts"
import deploy, { approval } from "./playground/projects/storefront/deploy.ts"

test("the media interval outpaces one real worker but not two", async () => {
  const [a, b] = previewSchedule(media.triggers.transcode, { from: "2026-01-01T00:00:00Z", count: 2 })
  const seconds = (b.getTime() - a.getTime()) / 1000
  const result = await simulate(media.pipelines.transcode(), {
    overrides: [mock(exec, { kind: "tree", size: 1024, digest: "clip" })],
  })
  assert.equal(result.status, "passed")
  const encoders = result.trace.filter(step => step.scheduling?.requires?.pool === "media")
  assert.equal(encoders.length, 1)
  const [encode] = result.calls(exec)
  assert.equal(encode.input.cache, undefined)
  const busy = Number(encode.input.argv.at(-2))
  assert.ok(seconds < busy && busy < 2 * seconds)
})

test("partitioning preserves total net sales even across uneven ranges", async () => {
  const overrides = [mock(exec, { kind: "tree" as const, size: 50, digest: "sales" })]
  const report = await simulate(reports(), { overrides })
  assert.equal(report.status, "passed")
  for (const partitions of [1, 37, 50]) {
    const result = await simulate(transform({ partitions }), { overrides })
    assert.equal(result.status, "passed")
    assert.equal(result.output.netCents, report.output.netCents)
  }
})

test("the shop only promotes an approved, verified checkout", async () => {
  for (const [decision, key, failCanary, outcome, last] of [
    ["approve", "v2", false, "deployed", "promote"],
    ["approve", "v2", true, "rolled-back", "rollback"],
    ["reject", "v2", false, "rejected", "bundle-checkout"],
    ["approve", "v1", false, "expired", "bundle-checkout"],
  ] as const) {
    const result = await simulate(deploy({ version: "v2", failCanary }), {
      runId: "release-1",
      signals: [{ signal: approval, key, after: "1s", data: decision }],
      overrides: [mock(exec, (command, { name }) => {
        if (name === "verify-canary" && command.env?.OVERCHARGE === "1") throw Error("incorrect price")
        if (command.outputs) return { kind: "tree", size: 10, digest: name }
      })],
    })
    assert.equal(result.status, "passed")
    assert.equal(result.output.outcome, outcome)
    const steps = result.calls(exec).map(call => call.name)
    assert.equal(steps.at(-1), last)
    assert.equal(steps.includes("promote"), outcome === "deployed")
    assert.equal(steps.includes("canary"), key === "v2" && decision === "approve")
  }
})

test("only significant replica lag launches a restore drill", () => {
  const alert = (seconds: unknown) => simulateEvent(operations, "alerts", { type: "replica.lag", data: { seconds } })
  assert.equal(alert("30").status, "invalid")
  const low = alert(29)
  assert.equal(low.status, "accepted")
  assert.equal(low.triggers.lagAlert?.status, "filtered")
  const high = alert(30)
  assert.equal(high.status, "accepted")
  assert.deepEqual(high.triggers.lagAlert, { status: "matched", input: { mode: "retry" } })
})
