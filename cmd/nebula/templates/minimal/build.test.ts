import assert from "node:assert/strict"
import { test } from "node:test"
import { log } from "@nebula/sdk/steps"
import { assertCalls, mock, simulate } from "@nebula/sdk/testing"
import build from "./build.ts"

test("debug adds a second build without dropping release", async () => {
  const result = await simulate(build({ revision: "v1", debug: true }), {
    overrides: [mock(log, undefined)],
  })

  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, { revision: "v1", modes: ["release", "debug"] })
  assertCalls(result, log, [["Build v1 in release and debug mode"]])
})
