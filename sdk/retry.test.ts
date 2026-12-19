import assert from "node:assert/strict"
import { test } from "node:test"
import { all, extension, step, type StepOptions } from "@nebula/sdk"
import { exec, workspace } from "@nebula/sdk/build"
import { artifact, fixtureMocks, mock, mockSequence, simulate } from "@nebula/sdk/testing"

test("exec retries selected process exits with the same input and fresh scheduling", async () => {
  const command = { argv: ["make"], outputs: ["bin"], cache: { version: "v1" } } as const
  const exitCodes = [75]
  const task = exec("build", {
    ...command, timeout: "10s", queueTimeout: "1s",
    retry: { attempts: 3, delay: "500ms", when: { exitCodes } },
  })
  exitCodes[0] = 42
  const result = await simulate(task, { overrides: fixtureMocks({ steps: {
    build: [{ error: "busy", exitCode: 75 }, { output: artifact("bin") }],
  } }) })
  assert.equal(result.status, "passed")
  assert.equal(result.elapsedMs, 500)
  assert.deepEqual(result.calls(exec).map(c => c.input), [command, command])
  assert.equal(result.trace[0].scheduling?.timeoutMs, 10000)
  assert.equal(result.trace[0].scheduling?.queueTimeoutMs, 1000)
  for (const error of [Error("exit status 75"), Object.assign(Error("permanent"), { exitCode: 42 })]) {
    const failed = await simulate(task, { overrides: [mock(exec, error)] })
    assert.equal(failed.status, "failed")
    assert.equal(failed.calls(exec).length, 1)
  }
})

test("mixed filters allow handlers independently of exit codes and exclude terminal failures", async () => {
  const send = extension("demo.send", {
    input: String, output: String,
    retry: { attempts: 3, when: { kinds: ["handler", "process"], exitCodes: [75] } },
  })
  const task = send("message")
  const busy = Object.assign(Error("busy"), { exitCode: 75 })
  const result = await simulate(task, { overrides: [mockSequence(send, Error("not ready"), busy, "ok")] })
  assert.equal(result.status, "passed")
  assert.equal(result.calls(send).length, 3)
  for (const failure of [
    { exitCode: 1 }, { name: "TimeoutError", exitCode: 75 }, { name: "AbortError" },
    { kind: "indeterminate" }, { kind: "invalid-result" }, { kind: "invalid-input" },
  ]) {
    const failed = await simulate(task, { overrides: [mock(send, Object.assign(Error("stop"), failure))] })
    assert.equal(failed.calls(send).length, 1)
  }
})

test("capped jitter is stable across replays and independent across invocations and runs", async () => {
  const job = step("job", { retry: { attempts: 4, delay: 1000, backoff: "exponential", maxDelay: 1500, jitter: true } })
  const pair = all([job(), job()])
  async function times(runId: string) {
    const result = await simulate(pair, { runId, overrides: [mock(job, ({ attempt }) => {
      if (attempt < 4) throw Error("not ready")
    })] })
    assert.equal(result.status, "passed")
    const calls = result.calls(job)
    return [...new Set(calls.map(c => c.id))].map(id => {
      const attempts = calls.filter(c => c.id === id)
      return attempts.slice(1).map((call, i) => {
        const delay = call.elapsedMs - attempts[i].elapsedMs
        const cap = i === 0 ? 1000 : 1500
        assert.ok(delay >= cap / 2 && delay <= cap)
        return delay
      })
    })
  }
  const first = await times("run-a")
  assert.deepEqual(await times("run-a"), first)
  assert.notDeepEqual(first[0], first[1])
  assert.notDeepEqual(await times("run-b"), first)
})

test("retry policies reject invalid filters and mutable workspace commands", async () => {
  for (const when of [
    null, {}, { kind: "handler" }, { kinds: [] }, { kinds: ["timeout"] }, { kinds: ["process", "process"] },
    { kinds: ["handler"], exitCodes: [75] }, ...[[], [0], [-1], [1.5], [256], ["75"], [7, 7], Array(1)].map(exitCodes => ({ exitCodes })),
  ]) {
    assert.throws(() => step("bad", { retry: { attempts: 2, when } } as StepOptions), /retry.when/)
  }
  // @ts-expect-error jitter is a boolean
  assert.throws(() => exec("bad", { argv: ["make"], retry: { attempts: 2, jitter: "yes" } }), /retry.jitter/)
  const options = { resources: { cpu: 1 }, retry: { attempts: 2 } }
  // @ts-expect-error a mutable workspace command cannot be retried
  const invalid = await simulate(workspace(artifact("tree"), ws => ws.exec("write", ["make"], options)))
  assert.equal(invalid.status, "failed")
  assert.match(String(invalid.error), /retry/)
  const alias = step("workspace.exec", options)
  const result = await simulate(workspace(artifact("tree"), () => alias()), { overrides: [mock(alias, Error("busy"))] })
  assert.equal(result.status, "failed")
  assert.equal(result.calls(alias).length, 0)
})
