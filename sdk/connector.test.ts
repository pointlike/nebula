import assert from "node:assert/strict"
import { once } from "node:events"
import { createServer } from "node:http"
import { text } from "node:stream/consumers"
import { test } from "node:test"
import { setImmediate } from "node:timers/promises"
import {
  connect, ConnectorError, fakeConnector, type Emit, type Receipt, type SourceEvent,
} from "@nebula/sdk/connector"

interface Events {
  "release.published": { version: string }
  "release.removed": { reason: string }
}

const path = "/v1/sources/releases/events"
const options = { url: `https://example.test${path}`, token: "secret-token" }
const event = { id: "release-184", type: "release.published", data: { version: "6.17" } } as const
const accepted: Receipt = { receiptId: "r1", status: "accepted" }

function failure(expected: Partial<ConnectorError>) {
  return (error: unknown) => {
    assert.ok(error instanceof ConnectorError)
    assert.equal(error.cause, undefined)
    assert.doesNotMatch(`${error.stack} ${JSON.stringify(error)}`, /secret/)
    for (const key of Object.keys(expected) as (keyof ConnectorError)[]) assert.equal(error[key], expected[key])
    return true
  }
}

test("lost receipt after commit retries the exact authenticated JSON and returns the original receipt", async t => {
  const source = fakeConnector<Events>()
  const requests: unknown[] = []
  const receipts: Receipt[] = []
  const server = createServer(async (req, res) => {
    const body = await text(req)
    requests.push({
      method: req.method, url: req.url, body,
      auth: req.headers.authorization, contentType: req.headers["content-type"],
    })
    const receipt = await source.emit(JSON.parse(body))
    receipts.push(receipt)
    if (receipts.length === 1) return res.destroy()
    res.writeHead(202, { "Content-Type": "application/json" }).end(JSON.stringify(receipt))
  })
  server.listen(0, "127.0.0.1")
  await once(server, "listening")
  t.after(() => server.close())
  const address = server.address()
  assert.ok(address && typeof address !== "string")
  const { emit } = connect({ ...options, url: `http://127.0.0.1:${address.port}${path}` })
  let serializations = 0
  const input = {
    id: 'release-"λ"', type: event.type, data: { toJSON: () => ({ version: String(++serializations) }) },
    pipeline: "ignored", toJSON() { throw new Error("never serialize the outer object") },
  }
  const pending = emit(input)
  input.id = "changed"
  const result = await pending
  const original = { id: 'release-"λ"', type: event.type, data: { version: "1" } }
  const request = {
    method: "POST", url: path, body: JSON.stringify(original),
    auth: `Bearer ${options.token}`, contentType: "application/json",
  }
  assert.deepEqual(requests, [request, request])
  assert.equal(serializations, 1)
  assert.deepEqual(source.events, [original])
  assert.deepEqual(result, { receiptId: receipts[0].receiptId, status: "duplicate" })
})

test("a producer advances its cursor only after every receipt and can retry the entire page", async () => {
  const source = fakeConnector<Events>()
  const page: SourceEvent<Events>[] = [
    event,
    { id: "release-185", type: "release.removed", data: { reason: "replaced" } },
    { ...event, id: "release-186" },
  ]
  let cursor = 0
  async function publishPage(emit: Emit<Events>) {
    const receipts = []
    for (const row of page) receipts.push(await emit(row))
    cursor += page.length
    return receipts
  }
  let first: Receipt | undefined
  await assert.rejects(publishPage(async row => {
    if (row.id === page[1].id) throw new ConnectorError("http", "Paused", 503, 1000)
    return first = await source.emit(row)
  }), failure({ status: 503, retryable: true }))
  assert.equal(cursor, 0)
  assert.deepEqual(source.events, [event])
  const receipts = await publishPage(source.emit)
  assert.equal(cursor, 3)
  assert.deepEqual(receipts[0], { receiptId: first!.receiptId, status: "duplicate" })
  assert.deepEqual(receipts.map(r => r.status), ["duplicate", "accepted", "accepted"])
  assert.deepEqual(source.events, page)
})

test("fake source snapshots JSON, isolates sources and detects conflicting data or type", async () => {
  const source = fakeConnector()
  const input: SourceEvent<Events> = { ...event, data: { ...event.data } }
  await source.emit(input)
  input.data.version = "changed"
  assert.deepEqual(source.events, [event])
  const conflict = failure({ code: "http", status: 409, retryable: false })
  await assert.rejects(source.emit(input), conflict)
  await assert.rejects(source.emit({ ...event, type: "other" }), conflict)
  assert.equal((await fakeConnector().emit(input)).status, "accepted")
})

test("source URLs, credentials and retry bounds are checked before any I/O", () => {
  const invalid = failure({ code: "invalid_config", retryable: false })
  for (const host of ["localhost", "127.0.0.1:8080", "127.0.0.2", "[::1]"]) {
    connect({ ...options, url: new URL(`http://${host}${path}`) })
  }
  for (const url of [
    "secret", "https://example.test", `http://example.test${path}`, `ftp://localhost${path}`,
    `http://127.0.0.1.example.test${path}`, `http://localhost.example.test${path}`,
    `https://user:secret@example.test${path}`, `${options.url}?token=secret`, `${options.url}#secret`,
    `${options.url}/extra`, "https://example.test/v1/sources/a%2Fb/events",
  ]) assert.throws(() => connect({ ...options, url }), invalid)
  for (const token of ["", "  ", "secret\nheader", "Bearer secret"]) {
    assert.throws(() => connect({ ...options, token }), invalid)
  }
  for (const maxAttempts of [0, 1.5, 11, Infinity]) assert.throws(() => connect({ ...options, maxAttempts }), invalid)
  for (const timeoutMs of [0, -1, NaN, 2 ** 31]) assert.throws(() => connect({ ...options, timeoutMs }), invalid)
})

test("event ID and envelope limits count UTF-8 bytes; invalid data never reaches the transport", async () => {
  const bodies: string[] = []
  const { emit } = connect({
    ...options,
    async fetch(_, init) {
      bodies.push(String(init.body))
      return Response.json(accepted, { status: 202 })
    },
  })
  const boundary = { id: "🚀".repeat(64), type: "0._-" + "Z".repeat(96), data: "" }
  const remaining = 1024 * 1024 - Buffer.byteLength(JSON.stringify(boundary))
  boundary.data = "é".repeat(Math.floor(remaining / 2)) + "x".repeat(remaining % 2)
  assert.deepEqual(await emit(boundary), accepted)
  assert.equal(Buffer.byteLength(bodies[0]), 1024 * 1024)
  const invalid = failure({ code: "invalid_event", retryable: false })
  await assert.rejects(emit({ ...boundary, data: boundary.data + "x" }), invalid)
  for (const id of ["", " \t\n", "\u0085", "\uD800", boundary.id + "x"]) {
    await assert.rejects(emit({ ...event, id }), invalid)
  }
  for (const type of ["", "_first", "a/b", "a\n", "a:b", "é", "a".repeat(101)]) {
    await assert.rejects(emit({ ...event, type }), invalid)
  }
  const cycle: unknown[] = []
  cycle.push(cycle)
  for (const data of [
    undefined, 1n, Symbol(), cycle, () => {}, { toJSON: () => undefined },
    { toJSON() { throw new Error("secret data") } },
  ]) await assert.rejects(emit({ ...event, data }), invalid)
  await assert.rejects(emit({ ...event, get data() { throw new Error("secret data") } }), invalid)
  assert.equal(bodies.length, 1)
})

test("only 202 and a complete receipt acknowledge an event; HTTP failures do not expose bodies", async () => {
  for (const status of [200, 201, 204, 301, 307, 400, 401, 403, 404, 409, 413, 422]) {
    const redirects: (RequestRedirect | undefined)[] = []
    const { emit } = connect({
      ...options,
      async fetch(_, init) {
        redirects.push(init.redirect)
        const body = status === 204 ? null : JSON.stringify({ ...accepted, detail: "secret data" })
        return new Response(body, { status, statusText: "secret reason", headers: { "Retry-After": "0" } })
      },
    })
    await assert.rejects(emit(event), failure({ code: "http", status, retryable: false, retryAfterMs: undefined }))
    assert.deepEqual(redirects, ["manual"])
  }
  const invalidUtf8 = Buffer.from('{"receiptId":"\xff","status":"accepted"}', "latin1")
  for (const body of [
    invalidUtf8,
    JSON.stringify({ ...accepted, padding: "x".repeat(4096) }),
    "", "secret response", "null", "[]", "{}", '{"receiptId":"r1"}', '{"status":"accepted"}',
    '{"receiptId":1,"status":"duplicate"}', '{"receiptId":" ","status":"accepted"}',
    '{"receiptId":"r1","status":"pending"}',
  ]) {
    const { emit } = connect({ ...options, fetch: async () => new Response(body, { status: 202 }) })
    await assert.rejects(emit(event), failure({ code: "invalid_receipt", status: 202, retryable: false }))
  }
})

test("transient HTTP retries are bounded and longer backpressure goes back to the producer", async () => {
  const statuses = [408, 500, 429, 503]
  const { emit } = connect({
    ...options, maxAttempts: 4,
    async fetch() {
      return new Response("secret", { status: statuses.shift(), headers: { "Retry-After": "0" } })
    },
  })
  await assert.rejects(emit(event), failure({ status: 503, retryable: true, retryAfterMs: 0 }))
  assert.deepEqual(statuses, [])
  for (const value of ["120", new Date(Date.now() + 120_000).toUTCString()]) {
    let attempts = 0
    const client = connect({
      ...options,
      async fetch() {
        attempts++
        return new Response(null, { status: 429, headers: { "Retry-After": value } })
      },
    })
    await assert.rejects(client.emit(event), error => {
      assert.ok(error instanceof ConnectorError && error.status === 429 && error.retryable)
      assert.ok(error.retryAfterMs! > 110_000 && error.retryAfterMs! <= 120_000)
      return true
    })
    assert.equal(attempts, 1)
  }
})

test("a broken receipt stream is retryable; transport details stay private", async () => {
  let attempts = 0
  const { emit } = connect({
    ...options, maxAttempts: 2,
    async fetch() {
      if (++attempts > 1) throw new Error("secret request")
      const body = new ReadableStream({ start(controller) { controller.error(new Error("secret response")) } })
      return new Response(body, { status: 202 })
    },
  })
  await assert.rejects(emit(event), failure({ code: "network", retryable: true }))
  assert.equal(attempts, 2)
})

test("deadlines cover hanging receipt bodies and abort the transport", async () => {
  let request: AbortSignal | undefined
  const { emit } = connect({
    ...options, maxAttempts: 1, timeoutMs: 10,
    async fetch(_, init) {
      request = init.signal!
      return new Response(new ReadableStream(), { status: 202 })
    },
  })
  await assert.rejects(emit(event), failure({ code: "timeout", retryable: true }))
  assert.equal(request?.aborted, true)
})

test("cancellation before, during and between requests stops retries", async () => {
  for (const phase of ["before", "during", "between"]) {
    const controller = new AbortController()
    const requests: AbortSignal[] = []
    const { emit } = connect({
      ...options,
      async fetch(_, init) {
        requests.push(init.signal!)
        if (phase === "during") return new Promise<Response>(() => {})
        return new Response(null, { status: 503, headers: { "Retry-After": "30" } })
      },
    })
    if (phase === "before") controller.abort("secret reason")
    const pending = assert.rejects(emit(event, { signal: controller.signal }), failure({ code: "aborted", retryable: false }))
    await setImmediate()
    controller.abort("secret reason")
    await pending
    assert.equal(requests.length, phase === "before" ? 0 : 1)
    if (phase === "during") assert.equal(requests[0].aborted, true)
  }
})

function verifyTypes() {
  const { emit } = connect<Events>(options)
  const fake: Emit<Events> = fakeConnector<Events>().emit
  const receipt: Promise<Receipt> = emit(event)
  fake({ id: "r", type: "release.removed", data: { reason: "old" } })
  connect(options).emit({ id: "free", type: "user.defined", data: null })
  // @ts-expect-error unknown event type
  emit({ id: "r", type: "release", data: event.data })
  // @ts-expect-error payload belongs to another event type
  emit({ id: "r", type: "release.removed", data: event.data })
  // @ts-expect-error fake emit has the same payload constraints
  fake({ ...event, data: { version: 617 } })
  // @ts-expect-error caller must supply a stable ID
  emit({ type: event.type, data: event.data })
  return receipt
}
