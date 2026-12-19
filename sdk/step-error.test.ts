import assert from "node:assert/strict"
import { test } from "node:test"
import { child, extension, isStepError, pipeline, settled, step, type StepError } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"
import { fixtureMocks, mock, simulate } from "@nebula/sdk/testing"

test("step errors retain the final physical attempt and display name across recovery and retry", async () => {
  const task = exec("compile", {
    argv: ["make"], recovery: "repeat", retry: { attempts: 2, when: { exitCodes: [75] } },
  })
  const job = pipeline("build", async () => {
    try { await task } catch (error) {
      if (!isStepError(error)) throw error
      const failure: StepError = error
      return [failure.step, failure.kind, failure.attempt, failure.exitCode, failure.message]
    }
  })
  const result = await simulate(job(), {
    interruptions: [{ step: exec, after: "execution" }],
    overrides: fixtureMocks({ steps: { compile: [
      { output: null }, { error: "retry", exitCode: 75 }, { error: "broken", exitCode: 42 },
    ] } }),
  })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["compile", "process", 3, 42, "compile: broken"])
})

test("mock failures carry only public fields and preserve ordinary Error behavior", async () => {
  const read = step("read", { retry: { attempts: 2 } })
  const original = Object.assign(Error("exit status 75"), { privateData: "secret" })
  const result = await simulate(read(), { overrides: [mock(read, original)] })
  assert.equal(result.status, "failed")
  assert.equal(result.calls(read)[1].error, original)
  const error = result.error
  assert.ok(isStepError(error) && error instanceof Error)
  assert.deepEqual([error.kind, error.step, error.attempt], ["handler", "read", 2])
  assert.equal(String(error), "Error: read: exit status 75")
  assert.equal(typeof error.stack, "string")
  assert.ok(!("exitCode" in error) && !("privateData" in error) && !("cause" in error))
  assert.equal(JSON.stringify(error), "{}")
  assert.equal(isStepError(Object.assign(Error(error.message), { kind: "handler", step: "read", attempt: 2 })), false)
  assert.equal(isStepError(null), false)
})

test("terminal mock failures are not retried or mistaken for process exits", async () => {
  const read = step("read", { retry: { attempts: 3 } })
  for (const [properties, kind, attempt] of [
    [{ name: "TimeoutError", exitCode: 75 }, "timeout", 1],
    [{ name: "AbortError" }, "canceled", 1],
    [{ kind: "queue-timeout" }, "queue-timeout", 0],
    [{ kind: "invalid-input" }, "invalid-input", 1],
  ] as const) {
    const result = await simulate(read(), { overrides: [mock(read, Object.assign(Error("stop"), properties))] })
    assert.equal(result.status, "failed")
    assert.ok(isStepError(result.error))
    assert.deepEqual([result.error.kind, result.error.attempt, result.error.exitCode], [kind, attempt, undefined])
    assert.equal(result.calls(read).length, 1)
  }
  const bad = step<void, bigint>("bad", { retry: { attempts: 3 } })
  const result = await simulate(bad(), { overrides: [mock(bad, 1n)] })
  assert.equal(result.status, "failed")
  assert.ok(isStepError(result.error) && result.error.kind === "invalid-result")
  assert.equal(result.calls(bad).length, 1)
})

test("inline errors propagate, child boundaries and extension decoders yield ordinary errors", async () => {
  const read = step("read")
  const leaf = pipeline("leaf", () => read())
  const decode = extension("test.decode", {
    input: String, output() { throw Error("not a number") },
  })
  const job = pipeline("root", async () => {
    const outcomes = await settled([leaf(), child(leaf), decode("")])
    return outcomes.map(item => item.status === "failed" && isStepError(item.error))
  })
  const result = await simulate(job(), { overrides: [mock(read, Error("offline")), mock("test.decode", "bad")] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, [true, false, false])
  const missing = await simulate(leaf())
  assert.equal(missing.status, "failed")
  assert.equal(isStepError(missing.error), false)
})
