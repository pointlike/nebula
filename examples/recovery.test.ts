import assert from "node:assert/strict"
import { test } from "node:test"
import { pipeline, step } from "@nebula/sdk"
import { mock, simulate } from "@nebula/sdk/testing"

const publish = step<(version: string) => string>("publish", { recovery: "repeat" })
const release = pipeline("release", (version: string) => publish(version))

test("the registry sees two calls but creates one release if the first response is lost", async () => {
  const receipts = new Map<string, string>()
  const registry = mock(publish, (version, { idempotencyKey }) => {
    const saved = receipts.get(idempotencyKey)
    if (saved) return saved
    const receipt = `${version}-${receipts.size + 1}`
    receipts.set(idempotencyKey, receipt)
    return receipt
  })

  const result = await simulate(release("v1"), {
    runId: "release-42",
    overrides: [registry],
    interruptions: [{ step: publish, after: "execution" }],
  })
  assert.equal(result.status, "passed")
  assert.equal(result.calls(publish).length, 2)
  assert.equal(result.output, "v1-1")
  assert.equal(receipts.size, 1)

  const fresh = await simulate(release("v1"), { runId: "release-43", overrides: [registry] })
  assert.equal(fresh.status, "passed")
  assert.equal(fresh.output, "v1-2")
})
