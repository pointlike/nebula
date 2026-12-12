import assert from "node:assert/strict"
import { test } from "node:test"
import { lineCount, sha256 } from "@nebula/sdk/steps"
import { assertCalls, mock, simulate } from "@nebula/sdk/testing"
import build from "./build.ts"

test("both steps receive the same text", async () => {
  const text = "one\ntwo"
  const result = await simulate(build({ text }), {
    overrides: [mock(lineCount, 2), mock(sha256, "fixture")],
  })

  assert.equal(result.status, "passed")
  assertCalls(result, lineCount, [[text]])
  assertCalls(result, sha256, [[text]])
  assert.deepEqual(result.output, { lines: 2, digest: "fixture" })
})
