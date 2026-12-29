import assert from "node:assert/strict"
import { test } from "node:test"
import { all, child, input, pipeline, step, type Task } from "@nebula/sdk"
import { mock, simulate } from "@nebula/sdk/testing"

const lookup = step<string, string>("test.lookup")

test("nested task handles fail at JSON boundaries without demanding the task", async () => {
  const send = step<unknown>("send")
  const echo = pipeline("echo", (data: unknown) => data)
  const value = lookup("abc")
  for (const data of [{ value }, [value]]) {
    const leak = pipeline("leak", () => data)
    for (const task of [leak(), send(data), child(echo, data), child(leak)]) {
      const result = await simulate<unknown>(task, { overrides: [mock(send, undefined), mock(lookup, "result")] })
      assert.equal(result.status, "failed")
      assert.match(String(result.error), /Task.*await.*all\(\)/)
      assert.equal(result.calls(lookup).length, 0)
      assert.equal(result.calls(send).length, 0)
      assert.equal(result.calls(echo).length, 0)
      assert.equal(result.calls(leak)[0]?.result?.calls(lookup).length ?? 0, 0)
    }
  }
})

test("handles can still travel in memory before a named join", async () => {
  const prepare = pipeline("prepare", () => ({ value: lookup("abc") }))
  const job = pipeline("job", async () => all(await prepare()))
  const result = await simulate(job(), { overrides: [mock(lookup, "result")] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, { value: "result" })
  assert.equal(result.calls(lookup).length, 1)
})

test("child defaults apply to omitted and trailing undefined arguments; null stays explicit", async () => {
  const name = pipeline("name", (text: string | null = "default") => text)
  const options = pipeline("options", p => p.tag, { inputs: { tag: input.string({ default: "main" }) } })
  const missing = pipeline("missing", () => undefined)
  const job = pipeline("job", async () => {
    assert.equal(await missing(), undefined)
    assert.equal(await child(missing), null)
    return all([child(name), child(name, undefined), child(name, missing()), child(name, null),
      child(name, "value"), child(options, undefined)])
  })
  const result = await simulate(job())
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["default", "default", "default", null, "value", "main"])
  assert.equal(result.calls(name).filter(c => !c.args.length).length, 3)

  const pair = pipeline("pair", (a: string | undefined, b: string) => [a, b])
  const invalid = await simulate(child(pair, undefined, "later"))
  assert.equal(invalid.status, "failed")
  assert.match(String(invalid.error), /only trailing child arguments/)
  assert.equal(invalid.trace[0].status, "failed")
  assert.equal(invalid.calls(pair).length, 0)
})

function verifyTypes() {
  const missing = pipeline("missing", () => undefined)
  missing() satisfies Task<undefined>
  child(missing) satisfies Task<null>
  child(pipeline("empty", async () => {})) satisfies Task<null>
  child(pipeline("explicit", () => null)) satisfies Task<null>
  const optional = pipeline("optional", (text?: string) => text)
  child(optional) satisfies Task<string | null>
  // @ts-expect-error a child can return null even when its inline result is undefined
  child(optional) satisfies Task<string | undefined>
  // @ts-expect-error undefined is not delivered across the child boundary
  child(missing) satisfies Task<undefined>
}
