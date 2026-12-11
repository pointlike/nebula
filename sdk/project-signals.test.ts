import assert from "node:assert/strict"
import { test } from "node:test"
import { pipeline } from "@nebula/sdk"
import { signal } from "@nebula/sdk/events"
import { defineWebhookProvider, project, source, type SignalEvent } from "@nebula/sdk/project"
import { simulateEvent } from "@nebula/sdk/testing"

const release = pipeline("display name", () => { throw Error("pipeline ran") })
const done = signal("tests.completed", () => { throw Error("wait decoder ran") })
const credentials = { secretEnv: "TEST_KEY" }
const app = { name: "app", pipelines: { release } }

test("a signal and a subscription share one normalization, not mutable input", () => {
  let calls = 0
  const testing = source({
    ...credentials,
    events: {
      "tests.finished"(raw) {
        calls++
        if (typeof raw !== "string") throw TypeError("Expected a run")
        return { runId: raw, key: "v1", data: { passed: true } }
      },
      progress: () => 1,
    },
  })
  const definition = project({
    ...app, sources: { testing },
    signals: { results: testing.route("tests.finished", release, done) },
    triggers: {
      audit: testing.on("tests.finished", release, {
        input: event => { event.data.passed = false; return null },
      }),
    },
  })
  const result = simulateEvent(definition, "testing", { id: "producer", type: "tests.finished", data: "run1" })
  assert.equal(result.status, "accepted")
  assert.equal(calls, 1)
  assert.deepEqual(result.signals, {
    results: { pipeline: "release", signal: "tests.completed", runId: "run1", key: "v1", data: { passed: true } },
  })
  assert.deepEqual(result.triggers, { audit: { status: "matched", input: null } })
  assert.equal(simulateEvent(definition, "testing", { type: "tests.finished", data: 42 }).status, "invalid")
  assert.deepEqual(simulateEvent(definition, "testing", { type: "progress", data: {} }), {
    status: "accepted", event: { type: "progress", data: 1 }, triggers: {}, signals: {},
  })
})

test("only the configured source and normalized type can route a webhook", () => {
  const provider = defineWebhookProvider({
    name: "Tests", deliveryId: "X-Id", eventType: "X-Event", authentication: "hmac",
    normalize: ({ event, body }) => event === "ping" ? null : {
      type: "finished", data: { runId: String(body), key: event, data: null },
    },
  })
  const hooks = provider(credentials)
  const backup = provider({ secretEnv: "OTHER" })
  const definition = project({
    ...app, sources: { hooks, backup }, signals: { tests: hooks.route("finished", release, done) },
  })
  const fixture = { event: "v2", body: "run2" }
  const event = { type: "finished", data: { runId: "run2", key: "v2", data: null } }
  const expected = { status: "accepted", event, triggers: {} }
  assert.deepEqual(simulateEvent(definition, "hooks", fixture), {
    ...expected, signals: { tests: { pipeline: "release", signal: "tests.completed", ...event.data } },
  })
  assert.deepEqual(simulateEvent(definition, "backup", fixture), { ...expected, signals: {} })
  assert.deepEqual(simulateEvent(definition, "hooks", { ...fixture, event: "ping" }), { status: "ignored" })
  const plain = project({ ...app, sources: { hooks } })
  assert.deepEqual(simulateEvent(plain, "hooks", fixture), expected)
})

test("invalid signal data rejects the event before subscription callbacks", () => {
  const feed = source(credentials)
  let matched = 0
  const definition = project({
    ...app, sources: { feed }, signals: { results: feed.route("done", release, done) },
    triggers: { audit: feed.on("done", release, { when: () => { matched++; return true } }) },
  })
  const valid = { runId: "run", key: "é".repeat(128), data: "é".repeat(32767) }
  const simulate = (data: unknown) => simulateEvent(definition, "feed", { type: "done", data })
  for (const data of [
    null, [], {}, { runId: "run", key: "k" }, { ...valid, runId: 1 }, { ...valid, key: "\0" },
    { ...valid, key: valid.key + "x" }, { ...valid, runId: "  " }, { ...valid, data: valid.data + "x" },
    { ...valid, signal: "other" }, { ...valid, pipeline: "other" },
  ]) {
    assert.equal(simulate(data).status, "invalid")
  }
  assert.equal(matched, 0)
  assert.equal(simulate(valid).status, "accepted")
  assert.equal(matched, 1)
})

test("signal routes require declared targets and a unique source and event pair", () => {
  const feed = source({ ...credentials, events: ["done"] })
  const a = feed.route("done", release, done)
  const b = feed.route("done", release, signal("other", raw => raw))
  assert.throws(() => project({ ...app, signals: { a } }), /undeclared source/)
  assert.throws(() => project({ ...app, sources: { feed }, signals: { a, b } }), /Duplicate signal route/)
  const other = pipeline("display name", () => {})
  assert.throws(() => project({ ...app, sources: { feed }, signals: { a: feed.route("done", other, done) } }), /undeclared pipeline/)
  assert.throws(() => project({ ...app, sources: { feed }, signals: { "bad id": a } }), /Invalid ID/)
  assert.throws(() => feed.route("done", release, { signalName: "bad" } as never), /Expected a signal/)
})

function verifyTypes() {
  const feed = source<{
    ok: SignalEvent<{ count: number }>
    bad: { key: string }
    extra: SignalEvent & { signal: string }
  }>(credentials)
  const definition = project({
    ...app, sources: { feed }, signals: { results: feed.route("ok", release, done) },
  })
  const result = simulateEvent(definition, "feed", {})
  if (result.status === "accepted") {
    result.signals.results?.data.count.toFixed()
    // @ts-expect-error data comes from the source decoder, not a pipeline input
    result.signals.results?.data.ref
    // @ts-expect-error only project signal routes can appear
    result.signals.other
  }
  // @ts-expect-error known incompatible event data must be reshaped by the decoder
  feed.route("bad", release, done)
  // @ts-expect-error only code can select the signal
  feed.route("extra", release, done)
  // @ts-expect-error unknown event type
  feed.route("typo", release, done)
  // @ts-expect-error route takes a signal, not a string
  feed.route("ok", release, "tests.completed")
  // @ts-expect-error routes cannot be used as launch triggers
  project({ ...app, sources: { feed }, triggers: { wrong: feed.route("ok", release, done) } })
}
