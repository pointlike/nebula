import assert from "node:assert/strict"
import { test } from "node:test"
import { mock, simulate } from "@nebula/sdk/testing"
import release, { reviewed } from "./signals/release.ts"

test("the review service gets the address and only approval releases the version", async () => {
  for (const [decision, outcome] of [["approved", "ready"], ["rejected", "held"]] as const) {
    const result = await simulate(release({ version: "v2" }), {
      runId: "release-42",
      overrides: [mock("log", null)],
      signals: [{ signal: reviewed, key: "v2", after: "2h", data: decision }],
    })
    assert.equal(result.status, "passed")
    assert.equal(result.elapsedMs, 2 * 60 * 60 * 1000)
    assert.deepEqual(result.calls("log")[0].args, ['{"runId":"release-42","key":"v2"}'])
    assert.deepEqual(result.output, { version: "v2", outcome })
  }
})

test("a review for another version cannot release this version", async () => {
  const result = await simulate(release({ version: "v3" }), {
    overrides: [mock("log", null)],
    signals: [{ signal: reviewed, key: "v2", after: "1h", data: "approved" }],
  })
  assert.equal(result.status, "passed")
  assert.equal(result.elapsedMs, 48 * 60 * 60 * 1000)
  assert.deepEqual(result.output, { version: "v3", outcome: "expired" })
})
