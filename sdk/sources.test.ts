import assert from "node:assert/strict"
import { test } from "node:test"
import { input, pipeline } from "@nebula/sdk"
import { fakeConnector } from "@nebula/sdk/connector"
import { defineWebhookProvider, project, source, type SourceEvent, type SourceEvents } from "@nebula/sdk/project"
import { simulateEvent, simulateSource, simulateTrigger } from "@nebula/sdk/testing"
import example from "../examples/sources/nebula.ts"

const build = pipeline("build", () => { throw new Error("pipeline ran") }, {
  inputs: { ref: input.string(), mode: input.enum(["full", "quick"], { default: "full" }) },
})
type Events = { push: { ref: string }, tag: { name: string } }
const key = { secretEnv: "KEY" }

test("one normalization fans out to isolated subscriptions for just the source and type", () => {
  let decoded = 0
  const repo = source({
    ...key,
    events: {
      push(data) {
        decoded++
        if (typeof data !== "string") throw new TypeError("Expected a branch")
        return { ref: data }
      },
      tag: name => ({ name: String(name) }),
    },
  })
  const other = source<Events>(key)
  const app = project({
    name: "app", pipelines: { build }, sources: { repo, other },
    triggers: {
      first: repo.on("push", build, { input: data => { data.ref = "changed"; return data } }),
      broken: repo.on("push", build, { input: () => { throw new Error("invalid mapping") } }),
      skipped: repo.on("push", build, { when: data => data.ref !== "main", input: () => { throw new Error() } }),
      direct: repo.on("push", build),
      constant: repo.on("push", build, { input: { ref: "fixed", mode: "quick" } }),
      tag: repo.on("tag", build, { input: data => ({ ref: data.name }) }),
      elsewhere: other.on("push", build),
    },
  })
  const result = simulateEvent(app, "repo", { type: "push", data: "main" })
  assert.equal(decoded, 1)
  assert.equal(result.status, "accepted")
  assert.deepEqual(result.event, { type: "push", data: { ref: "main" } })
  assert.deepEqual(result.triggers, {
    first: { status: "matched", input: { ref: "changed", mode: "full" } },
    broken: { status: "invalid", error: "Error: invalid mapping" },
    skipped: { status: "filtered" },
    direct: { status: "matched", input: { ref: "main", mode: "full" } },
    constant: { status: "matched", input: { ref: "fixed", mode: "quick" } },
  })
  assert.deepEqual(simulateTrigger(app.triggers.tag, result.event), { status: "filtered" })
  const bad = simulateEvent(app, "repo", { type: "push", data: 4 })
  assert.equal(bad.status, "invalid")
  assert.match(bad.error, /Expected a branch/)
  assert.equal(simulateSource(repo, { type: "unknown", data: 4 }).status, "invalid")
  assert.equal(decoded, 2)
})

test("JSON fixtures pass through or fail validation before routing", () => {
  const events: ("push" | "tag")[] = ["push"]
  const repo = source<Events>({ ...key, events })
  events.push("tag")
  assert.throws(() => repo.on("tag", build, { input: d => ({ ref: d.name }) }), /Unknown event/)
  const rule = repo.on("push", build, { when: data => data.ref !== "wip" })
  assert.deepEqual(simulateTrigger(rule, { type: "push", data: { ref: "dev" } }), {
    status: "matched", input: { ref: "dev", mode: "full" },
  })
  for (const fixture of [{ type: "push" }, { type: "tag", data: {} }, { type: "bad type", data: 1 }, null]) {
    assert.equal(simulateSource(repo, fixture).status, "invalid")
  }
  const untyped = source(key)
  for (const data of [0, false, null, "", [], {}]) {
    const event = { type: "event", data }
    assert.deepEqual(simulateSource(untyped, event), { status: "accepted", event })
  }
  for (const bad of [() => undefined, () => Promise.resolve(0), () => ({ n: NaN })]) {
    const invalid = source({ ...key, events: { push: bad } } as never)
    assert.equal(simulateSource(invalid, { type: "push", data: null }).status, "invalid")
  }
})

test("closed schemas check unknown events at runtime and accept explicit projections", () => {
  const event = { type: "push", data: { ref: "dev", id: 1 } }
  const untyped = source(key)
  const invalid = simulateTrigger(untyped.on("push", build), event)
  assert.equal(invalid.status, "invalid")
  assert.match(invalid.error, /Unknown input "id"/)
  const repo = source<{ push: typeof event.data }>(key)
  const projected = repo.on("push", build, { input: ({ ref }) => ({ ref }) })
  assert.deepEqual(simulateTrigger(projected, event), {
    status: "matched", input: { ref: "dev", mode: "full" },
  })
})

test("a provider sees a copy of the body and only selected lowercase headers", () => {
  const headers = ["X-Target"]
  const provider = defineWebhookProvider<Events>({
    name: "Hooks", authentication: { type: "token", header: "X-Token" },
    deliveryId: "X-ID", eventType: "X-Event", headers,
    normalize({ body, headers, event }) {
      assert.deepEqual(Object.keys(headers), ["x-target"])
      if (event === "ping") return null
      if (!Array.isArray(body)) throw new TypeError("Bad body")
      return { type: "push", data: { ref: `${headers["x-target"]}/${body.pop()}` } }
    },
  })
  headers.push("Authorization")
  const hooks = provider(key)
  const fixture = {
    event: "change", body: ["dev"],
    headers: { "X-TARGET": "org", "X-ID": "id", Authorization: "redacted", "x-token": "redacted" },
  }
  assert.deepEqual(simulateSource(hooks, fixture), {
    status: "accepted", event: { type: "push", data: { ref: "org/dev" } },
  })
  assert.deepEqual(fixture.body, ["dev"])
  assert.deepEqual(simulateSource(hooks, { ...fixture, event: "ping" }), { status: "ignored" })
  assert.equal(simulateSource(hooks, { ...fixture, body: false }).status, "invalid")
  assert.equal(simulateSource(hooks, { ...fixture, event: "" }).status, "invalid")
  assert.doesNotThrow(() => project({
    name: "app", pipelines: { build }, sources: { hooks, backup: provider({ secretEnv: "OTHER" }) },
  }))
})

test("project bindings and authentication settings reject invalid or overlapping identifiers", () => {
  const repo = source<Events>(key)
  const app = { name: "app", pipelines: { build } }
  assert.throws(() => project({ ...app, sources: { repo, alias: repo } }), /Duplicate source/)
  assert.throws(() => project({ ...app, sources: { "bad id": repo } }), /Invalid ID/)
  assert.throws(() => project({ ...app, triggers: { push: repo.on("push", build) } }), /undeclared source/)
  assert.throws(() => source({ ...key, secret: "plain" } as never), /Unknown option/)
  assert.throws(() => source({ ...key, events: ["a", "a"] }), /unique/)
  assert.throws(() => source({ ...key, events: [] }), /at least one/)
  for (const bad of [
    { headers: ["x-nebula-signature"] }, { headers: ["x-extra", "X-Extra"] },
    { deliveryId: "Authorization" }, { eventType: "cookie" }, { eventType: "x-id" },
    { authentication: { type: "token" } }, { authentication: { type: "hmac", prefix: "bad\n" } },
    { authentication: { type: "hmac", encoding: "bad" } },
    { authentication: { type: "hmac", timestamp: { header: "X-Time", toleranceSeconds: 0 } } },
    { authentication: { type: "hmac", timestamp: { header: "X-ID" } } },
    { authentication: { type: "token", header: "X-Token" }, headers: ["X-Token"] },
    { authentication: { type: "hmac", secret: "plain" } }, { secretEnv: "KEY" },
  ]) {
    assert.throws(() => defineWebhookProvider({
      name: "Hooks", authentication: "hmac", deliveryId: "X-ID", normalize: () => null, ...bad,
    } as never), TypeError)
  }
})

test("the sources example routes authenticated webhook and external fixtures", () => {
  const fixture = {
    event: "push", body: { after: "abc" }, headers: { "X-Forge-Repository": "org/repo" },
  }
  const push = simulateEvent(example, "repo", fixture)
  assert.equal(push.status, "accepted")
  assert.deepEqual(push.triggers, { push: { status: "matched", input: { revision: "abc" } } })
  const release = simulateEvent(example, "releases", { type: "release.published", data: { version: "6.17-rc1" } })
  assert.equal(release.status, "accepted")
  assert.deepEqual(release.triggers, {
    announce: { status: "matched", input: { version: "6.17-rc1" } }, stable: { status: "filtered" },
  })
})

test("a producer fixture routes through the project without exposing its ID as pipeline data", async () => {
  const producer = fakeConnector<SourceEvents<typeof example.sources.releases>>()
  await producer.emit({ id: "release-184", type: "release.published", data: { version: "6.17" } })
  const routed = simulateEvent(example, "releases", producer.events[0])
  assert.equal(routed.status, "accepted")
  assert.deepEqual(routed.triggers, {
    announce: { status: "matched", input: { version: "6.17" } },
    stable: { status: "matched", input: { revision: "v6.17" } },
  })
  assert.equal(producer.events[0].id, "release-184")
})

function verifyTypes() {
  const rich = source({ ...key, events: { push: raw => ({ ref: String(raw), id: 1 }) } })
  // @ts-expect-error closed inputs reject id even though ref matches
  rich.on("push", build)
  // @ts-expect-error filtering still forwards the whole event
  rich.on("push", build, { when: d => d.id > 0 })
  const open = pipeline("open", (data: { ref: string }) => data.ref)
  rich.on("push", open)
  const target = pipeline("targets", p => p, { inputs: {
    config: input.object({ ref: input.string(), debug: input.boolean({ default: false }) }),
    tags: input.array(input.object({ tag: input.string() }), { optional: true }),
  } })
  type Config = { ref: string }
  const events = source<{
    direct: { config: Config, tags?: readonly { tag: string }[] }
    nested: { config: Config & { id: number } }
    array: { config: Config, tags: { tag: string, extra?: string }[] }
    union: { config: Config } | { config: Config, extra: number }
  }>(key)
  events.on("direct", target)
  events.on("nested", target, { input: d => ({ config: { ref: d.config.ref } }) })
  // @ts-expect-error nested schema objects are closed
  events.on("nested", target)
  // @ts-expect-error objects in optional arrays are closed
  events.on("array", target)
  // @ts-expect-error all members of a union must fit
  events.on("union", target)
  const repo = source<Events>(key)
  repo.on("push", build, { when: d => d.ref.length > 0, input: d => ({ ref: d.ref, mode: "quick" }) })
  const inferred = source({ ...key, events: { push: raw => ({ ref: String(raw) }) } })
  const types: SourceEvents<typeof inferred> = { push: { ref: "main" } }
  inferred.on("push", build, { when: d => d.ref === "main" })
  const r = simulateSource(repo, {})
  if (r.status === "accepted" && r.event.type === "tag") r.event.data.name.toUpperCase()
  const result = simulateEvent(example, "repo", {})
  if (result.status === "accepted") {
    result.event.data.repository.toUpperCase()
    if (result.triggers.push?.status === "matched") {
      result.triggers.push.input.revision.toUpperCase()
      // @ts-expect-error a pipeline input, not a normalized event
      result.triggers.push.input.repository
    }
    // @ts-expect-error only project triggers can appear
    result.triggers.missing
  }
  // @ts-expect-error event name selects the payload type
  const wrong: SourceEvent<Events> = { type: "push", data: { name: "main" } }
  // @ts-expect-error this event is undeclared
  repo.on("pull", build)
  // @ts-expect-error a decoder map infers event names
  inferred.on("tag", build)
  // @ts-expect-error decoders must be synchronous
  source({ ...key, events: { push: async () => ({ ref: "dev" }) } })
  // @ts-expect-error a typed decoder must return the declared data
  source<Events>({ ...key, events: { push: () => ({ ref: 1 }), tag: () => ({ name: "v1" }) } })
  // @ts-expect-error selected from the decoder output
  inferred.on("push", build, { when: data => data.name === "main" })
  // @ts-expect-error the provider infers the event type
  example.sources.repo.on("tag", build)
  // @ts-expect-error the event payload is not the envelope
  repo.on("push", build, { when: d => d.data.ref === "main" })
  // @ts-expect-error tag data cannot pass through to a pipeline requiring ref
  repo.on("tag", build)
  // @ts-expect-error static input must match the target pipeline
  repo.on("push", build, { input: { ref: 1 } })
  // @ts-expect-error dynamic input must match the target pipeline
  repo.on("tag", build, { input: d => ({ ref: d.name, mode: "bad" }) })
  // @ts-expect-error filters are synchronous
  repo.on("tag", build, { when: async () => true })
  // @ts-expect-error the project declares no such source
  simulateEvent(example, "typo", {})
}
