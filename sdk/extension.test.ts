import assert from "node:assert/strict"
import { test } from "node:test"
import { extension, pipeline, settled, step, type Task } from "@nebula/sdk"
import { assertCalls, assertDependsOn, mock, mockSequence, simulate, type Fixture } from "@nebula/sdk/testing"

function service(value: unknown) {
  if (typeof value !== "string" || !value.trim()) throw new TypeError("expected a service")
  return value.trim()
}

function receipt(value: unknown) {
  if (!value || typeof value !== "object" || !("id" in value) || typeof value.id !== "string") {
    throw new TypeError("expected a deployment ID")
  }
  return { id: value.id.trim() }
}

const deploy = extension<string, { id: string }>("acme.deploy", { input: service, output: receipt, retry: { attempts: 3 } })
const identify = extension<string, string, { id: string }>("acme.identify", {
  input: service,
  output: raw => receipt(raw).id,
})

test("extension fixtures and history use the wire response; tasks use the decoded value", async () => {
  const first: Fixture<typeof identify> = async (name, { attempt }) => ({ id: ` ${name}-${attempt} ` })
  const result = await simulate(settled([identify(" api "), identify("web")]), {
    overrides: [mockSequence(identify, first, { id: " svc " })],
  })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, [{ status: "passed", value: "api-1" }, { status: "passed", value: "svc" }])
  assert.deepEqual(result.calls(identify).map(call => call.output), [{ id: " api-1 " }, { id: " svc " }])
})

test("one lazy step decodes once around all attempts, with typed mocks keyed by handler", async () => {
  let inputs = 0, outputs = 0
  const publish = extension("acme.deploy", {
    input(raw) { inputs++; return service(raw) },
    output(raw) { outputs++; return receipt(raw) },
    concurrency: { group: name => name.toUpperCase(), limit: 1 },
    retry: { attempts: 2, delay: "3s" },
  })
  const lookup = step<() => string>("lookup")
  publish("")
  const shared = publish(lookup())
  const job = pipeline("job", async () => [(await shared).id, (await shared).id])
  assert.equal(inputs, 0)
  const result = await simulate(job(), { overrides: [
    mock(lookup, " api "),
    mock(deploy, (name, { attempt }) => {
      if (attempt === 1) throw Error("busy")
      return { id: ` ${name}-42 ` }
    }),
  ] })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, ["api-42", "api-42"])
  assert.equal(result.elapsedMs, 3000)
  assert.equal(inputs, 1)
  assert.equal(outputs, 1)
  assert.deepEqual(result.trace.map(row => row.name), ["job", "lookup", "acme.deploy"])
  assert.deepEqual(result.trace[2].scheduling?.concurrency, { group: "API", limit: 1 })
  assertDependsOn(result, publish, lookup, "data")
  assertCalls(result, publish, [["api"], ["api"]])
  assert.equal(result.calls(publish), result.calls(step("acme.deploy")))
})

test("invalid inputs fail without dispatch; rejected dependencies block consumers", async () => {
  const lookup = step<() => string>("lookup")
  const result = await simulate(settled([deploy(" "), deploy(lookup())]), {
    overrides: [mock(lookup, Error("not found"))],
  })
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output.map(item => item.status), ["failed", "failed"])
  assert.deepEqual(result.trace.filter(row => row.name === "acme.deploy").map(row => row.status), ["failed", "blocked"])
  assertCalls(result, deploy, 0)
})

test("bad response rejects the shared task without retrying an already successful effect", async () => {
  const consume = step<{ id: string }>("consume")
  const release = pipeline("release", async () => {
    const shared = deploy("api")
    const [a, b, downstream] = await settled([shared, shared, consume(shared)])
    if (a.status !== "failed" || b.status !== "failed" || a.error !== b.error || downstream.status !== "failed") {
      throw Error("expected a shared failure")
    }
    throw a.error
  })
  const result = await simulate(release(), { overrides: [mock("acme.deploy", { id: 42 })] })
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /expected a deployment ID/)
  assertCalls(result, deploy, 1)
  assert.equal(result.calls(deploy)[0].status, "passed")
  assert.deepEqual(result.calls(deploy)[0].output, { id: 42 })
  assertCalls(result, consume, 0)
  assert.deepEqual(result.trace.map(row => row.status), ["failed", "passed", "blocked", "passed"])
})

test("a single array stays one argument, including in mocks", async () => {
  const count = extension("acme.count", {
    input(value) {
      if (!Array.isArray(value)) throw TypeError("expected an array")
      return value.map(service)
    },
    output: Number,
  })
  const result = await simulate(count([" api ", "web"]), {
    overrides: [mock(count, (names, info) => names.length + info.attempt)],
  })
  assert.equal(result.status, "passed")
  assert.equal(result.output, 3)
  assertCalls(result, count, [[["api", "web"]]])
})

test("untyped callers must use namespaced handlers, one argument and synchronous decoders", async () => {
  const identity = (raw: unknown) => raw
  const asyncDecoder = (): unknown => Promise.reject(Error("async"))
  for (const name of ["deploy", "acme..deploy", "acme.deploy@1", "workspace.exec", "Nebula.test", "a." + "b".repeat(127)]) {
    assert.throws(() => extension(name, { input: identity, output: identity }), /namespaced/)
  }
  const send = extension("acme.send", { input: asyncDecoder, output: identity })
  const read = extension("acme.read", { input: identity, output: asyncDecoder })
  for (const task of [Reflect.apply(send, null, []), Reflect.apply(send, null, ["a", "b"])]) {
    const result = await simulate(task)
    assert.equal(result.status, "failed")
    assert.match(String(result.error), /one JSON argument/)
    assertCalls(result, send, 0)
  }
  for (const task of [send(null), read(null)]) {
    const result = await simulate(task, { overrides: [mock(read, null)] })
    assert.equal(result.status, "failed")
    assert.match(String(result.error), /synchronous/)
    assertCalls(result, send, 0)
  }
})

async function verifyTypes() {
  const task: Task<{ id: string }> = deploy("api")
  const result = await simulate(task)
  const serviceName: string = result.calls(deploy)[0].input
  const id: Task<string> = identify("api")
  const call = result.calls(identify)[0]
  if (call.status === "passed") {
    call.output.id satisfies string
    // @ts-expect-error a physical call does not contain the decoded string
    call.output satisfies string
  }
  mock(identify, { id: "svc" })
  mock(identify, name => ({ id: name.toUpperCase() }))
  // @ts-expect-error the raw fixture must be an object
  const bad: Fixture<typeof identify> = "svc"
  // @ts-expect-error the decoder needs an object, not its own result
  mock(identify, "svc")
  // @ts-expect-error callback fixtures also return wire data
  mock(identify, name => name)
  // @ts-expect-error every physical response must match the wire type
  mockSequence(identify, { id: "svc" }, async () => "svc")
  // @ts-expect-error declaring a wire type never narrows the decoder's input
  extension<string, string, { id: string }>("acme.identify", { input: service, output: (raw: { id: string }) => raw.id })
  const inferred = extension("acme.inferred", { input: service, output: raw => receipt(raw).id })
  inferred("api") satisfies Task<string>
  mock(inferred, (name, info) => ({ id: name.toUpperCase() + info.attempt }))
  // @ts-expect-error the wire shape cannot be inferred from a decoder's return type
  result.calls(inferred)[0].output satisfies string | undefined
  mock(deploy, (name, info) => ({ id: name.toUpperCase() + info.attempt }))
  const grouped = extension("acme.grouped", {
    input: service, output: receipt,
    concurrency: { group: (value: unknown) => String(value), limit: 1 },
  })
  // @ts-expect-error a generic grouping function must not widen the decoder's input
  grouped(42)
  // @ts-expect-error exactly one input is required
  deploy()
  // @ts-expect-error wrong input
  deploy(42)
  // @ts-expect-error wrong task type
  deploy(task)
  // @ts-expect-error wrong mock output
  mock(deploy, { id: 42 })
  // @ts-expect-error decoder must accept unknown
  extension("acme.deploy", { input: (s: string) => s, output: receipt })
  // @ts-expect-error decoding is synchronous
  extension("acme.deploy", { input: service, output: async raw => receipt(raw) })
  // @ts-expect-error the operator pins the handler version
  extension("acme.deploy", { input: service, output: receipt, version: "1" })
  return serviceName
}
