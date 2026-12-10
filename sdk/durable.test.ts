import assert from "node:assert/strict"
import { test } from "node:test"
import { all, pipeline, sleep, step } from "@nebula/sdk"
import { mock, simulate } from "@nebula/sdk/testing"

test("parallel virtual sleeps and backoff share one clock and one logical invocation", async () => {
  const request = step<(url: string) => string>("download", {
    retry: { attempts: 5, delay: "500ms", backoff: "exponential", maxDelay: "2s" },
  })
  const check = step("check")
  const sibling = pipeline("sibling", async () => {
    await sleep("1s")
    await check()
  })
  const job = pipeline("job", async () => {
    sleep("30d")
    await sleep(250)
    const file = request("report")
    const [a, b] = await all([file, file, sibling()])
    return [a, b]
  })
  const result = await simulate(job(), { overrides: [
    mock(request, (url, { attempt }) => {
      if (attempt < 5) throw Error("not ready")
      return url
    }),
    mock(check, () => {}),
  ] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["report", "report"])
  assert.equal(result.elapsedMs, 5750)
  assert.equal(result.calls(check)[0].elapsedMs, 1250)
  const calls = result.calls(request)
  assert.equal(new Set(calls.map(c => c.id)).size, 1)
  assert.deepEqual(calls.map(c => c.attempt), [1, 2, 3, 4, 5])
  assert.deepEqual(calls.map(c => c.elapsedMs), [250, 750, 1750, 3750, 5750])
  assert.equal(result.trace.filter(row => row.kind === "timer").length, 2)
})

test("only eligible failures retry and catch observes only the final error", async () => {
  const retry = step<void, string>("call", { retry: { attempts: 2, delay: "1d" } })
  const recover = pipeline("recover", async () => {
    try { return await retry() } catch (error) { return String(error) }
  })
  const failed = await simulate(recover(), { overrides: [
    mock(retry, ({ attempt }) => { throw Error(`failure ${attempt}`) }),
  ] })
  assert.equal(failed.status, "passed")
  assert.match(failed.output, /failure 2/)
  assert.equal(failed.elapsedMs, 86400000)

  const abort = Object.assign(new Error("stop"), { name: "AbortError" })
  const canceled = await simulate(retry(), { overrides: [mock(retry, abort)] })
  assert.equal(canceled.status, "failed")
  assert.equal(canceled.elapsedMs, 0)
  assert.equal(canceled.calls(retry).length, 1)
  assert.equal((await simulate(sleep("1.001s"))).elapsedMs, 1001)
  assert.throws(() => sleep("1.0001s"), /duration/)
  assert.throws(() => sleep(-1), /duration/)
  assert.throws(() => step("bad", { retry: { attempts: 0 } }), /attempts/)
})
