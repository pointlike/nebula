import assert from "node:assert/strict"
import test from "node:test"
import { choices, example, fixture, testBody } from "../src/automation/fixtures.ts"

const hook = { id: "hook", kind: "webhook", pipeline: "build", keepPayload: false }
const source = { id: "source", kind: "webhook", eventHeader: "X-Kind", header: "X-Sig", headers: ["X-Org", "X-Optional"] }
const delivery = { id: "d", triggerId: hook.id, kind: "webhook", status: "submitted", receivedAt: 123, replayable: true }
const event = { receiptId: "receipt", id: "sender-id", sourceId: source.id, receivedAt: 123, retained: true,
  payload: { type: "ready", data: { text: "saved" } } }

test("history offers only completed, retained payloads, using receipt IDs for sources", () => {
  const pending = { ...delivery, id: "pending", status: "pending" }
  const expired = { ...delivery, id: "expired", replayable: false }
  const schedule = { ...delivery, id: "timer", scheduledAt: 123 }
  assert.deepEqual(choices([pending, expired, schedule, delivery]).map(x => x.id), ["d"])

  const receipt = { ...event, status: "processed", deliveries: [expired, delivery] }
  assert.deepEqual(choices([
    { ...receipt, status: "pending", deliveries: [pending, delivery] },
    { ...receipt, status: "ignored", deliveries: [] },
    { ...receipt, deliveries: [expired] }, receipt,
  ]), [{ id: event.receiptId, label: event.id, at: event.receivedAt }])
})

test("a delivery link verifies the exact route without using a sibling or receipt payload", () => {
  const subscription = { ...hook, kind: "subscription" }
  const row = { ...delivery, kind: "subscription", payload: event.payload }
  const read = overrides => fixture(subscription, "d", { event, deliveries: [{ ...row, ...overrides }, row] })
  assert.equal(read({}).payload, event.payload)
  for (const change of [{ id: "other" }, { triggerId: "other" }, { replayable: false }, { status: "pending" }, { payload: undefined }]) {
    assert.equal(read(change), undefined)
  }
  assert.deepEqual(testBody(subscription, read({}).payload, true, new FormData()), { payload: event.payload })
})

test("retained direct hooks undo exactly one normalization layer, preserving falsy JSON", () => {
  for (const body of [null, 0, false, { body: "nested" }]) {
    const saved = fixture(hook, "d", { deliveries: [{ ...delivery, payload: { body } }] })
    assert.deepEqual(testBody(hook, saved.payload, true, new FormData()), { payload: body })
  }
  assert.equal(fixture(hook, "d", { deliveries: [{ ...delivery, payload: {} }] }), undefined)
})

test("raw source requests carry only selected webhook metadata; retained events bypass the decoder", () => {
  const fields = new FormData()
  for (const [k, v] of Object.entries({
    event: "push", "header:x-org": "team", "header:x-optional": "", "header:x-extra": "unused",
    "header:x-sig": "secret", "header:authorization": "token",
  })) fields.set(k, v)
  const raw = { ref: "main" }
  const webhook = { ...source, headers: [...source.headers, "Authorization", "X-Sig"] }
  assert.deepEqual(testBody(webhook, raw, false, fields),
    { payload: { body: raw, event: "push", headers: { "x-org": "team" } } })
  const feed = { id: source.id, kind: "external" }
  assert.deepEqual(testBody(feed, event.payload, false, fields), { payload: event.payload })
  for (const item of [feed, webhook]) {
    const saved = fixture(item, event.receiptId, { event, deliveries: [delivery] })
    assert.deepEqual(testBody(item, saved.payload, true, fields), { normalized: true, payload: event.payload })
  }
})

test("a receipt link cannot load another source's event, an unretained event, or pending work", () => {
  const read = (change, deliveries = []) => fixture(source, event.receiptId, { event: { ...event, ...change }, deliveries })
  for (const change of [{ receiptId: "other" }, { sourceId: "other" }, { retained: false }, { payload: undefined }]) {
    assert.equal(read(change), undefined)
  }
  assert.equal(read({}, [{ ...delivery, status: "pending" }]), undefined)
})

test("examples follow published event names, signal addresses, Git refs and completion sources", () => {
  const sub = { id: "subscription", kind: "subscription", event: "ready" }
  const external = { kind: "external", subscriptions: [sub.id] }
  assert.deepEqual(example(external, [sub]), example(sub, []))
  const signal = example({ ...external, signals: { reviewed: { signal: "review", pipeline: "build" } } }, [sub])
  assert.equal(signal.type, "reviewed")
  assert.ok(signal.data.runId && signal.data.key && "data" in signal.data)
  const tag = example({ kind: "gitlab", event: "tag", tags: ["version-*"] }, [])
  assert.match(tag.tag, /^version-.+/)
  assert.equal(tag.branch, "")
  const pr = example({ kind: "github", event: "pull_request", branches: ["release/*"] }, [])
  assert.match(pr.branch, /^release\/.+/)
  assert.equal(pr.head.sha.length, 40)
  const { run } = example({ kind: "completion", project: "shop", source: "build" }, [])
  assert.equal(`${run.project}/${run.pipeline}`, "shop/build")
  assert.equal(run.status, "passed")
})
