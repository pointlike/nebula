import assert from "node:assert/strict"
import { test } from "node:test"
import { log } from "@nebula/sdk/steps"
import { mock, simulate, simulateTrigger } from "@nebula/sdk/testing"
import build from "./build.ts"
import project from "./nebula.ts"

test("the weekday trigger overrides the default reminder", async () => {
  const trigger = simulateTrigger(project.triggers.weekdays)
  assert.equal(trigger.status, "matched")

  const result = await simulate(build(trigger.input), {
    overrides: [mock(log, () => {})],
  })
  assert.equal(result.status, "passed")
  assert.equal(result.calls(log)[0].input, "Review the build queue")
})
