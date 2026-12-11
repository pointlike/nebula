import assert from "node:assert/strict"
import { test } from "node:test"
import { input, pipeline } from "@nebula/sdk"
import { git, interval, onCompletion, onSuccess, project, schedule, webhook } from "@nebula/sdk/project"
import { previewSchedule, simulateTrigger } from "@nebula/sdk/testing"
import automation from "../examples/automation/nebula.ts"

const build = pipeline("build", () => { throw new Error("body") }, {
  inputs: {
    revision: input.string(),
    mode: input.enum(["quick", "full"], { default: "full" }),
    label: input.string({ optional: true }),
    count: input.number({ default: 1, min: 1 }),
  },
  concurrency: { group: () => { throw new Error("group selector") } },
})
const sync = pipeline("sync", () => {})
const defaults = pipeline("defaults", args => args, { inputs: { debug: input.boolean({ default: false }) } })

test("simulation isolates the event fixture and snapshots static parameters", () => {
  const params = { revision: "main" }
  const rule = webhook(build, {
    secretEnv: "KEY", input: params,
    when: e => { e.body.push("next"); return e.body.length === 2 },
  })
  params.revision = "changed"
  const event = { body: ["initial"] }
  for (let i = 0; i < 2; i++) {
    assert.deepEqual(simulateTrigger(rule, event), {
      status: "matched", input: { revision: "main", mode: "full", count: 1 },
    })
  }
  assert.deepEqual(event.body, ["initial"])
})

test("schedules use the target's input schema, never call the pipeline, and expose timing for preview", () => {
  const nightly = schedule("0 2 * * *", build, { input: { revision: "main" } })
  assert.deepEqual(simulateTrigger(nightly), {
    status: "matched", input: { revision: "main", mode: "full", count: 1 },
  })
  assert.deepEqual(simulateTrigger(interval("5m", defaults)), { status: "matched", input: { debug: false } })
  assert.deepEqual(simulateTrigger(interval("5m", sync)), { status: "matched", input: null })
  const bad = simulateTrigger(interval("5m", build, { input: { revision: "main", count: 0 } }))
  assert.equal(bad.status, "invalid")
  assert.match(bad.error, /count/)
  const [next] = previewSchedule(nightly, { from: "2025-11-30T00:00:00Z", count: 1 })
  assert.equal(next.toISOString(), "2025-11-30T02:00:00.000Z")
})

test("webhook filters precede mappers, raw JSON defaults and failed conversions are observable", () => {
  const raw = webhook(build, { secretEnv: "SECRET" })
  const event = { body: { revision: "main" } }
  const result = simulateTrigger(raw, event)
  assert.equal(result.status, "matched")
  assert.equal(result.input.revision, "main")
  assert.deepEqual(event.body, { revision: "main" })
  for (const body of [null, {}, false, { revision: 1 }, { revision: "main", extra: true }]) {
    assert.equal(simulateTrigger(raw, { body }).status, "invalid")
  }
  let calls = 0
  const filter = webhook(build, {
    authentication: "hmac", secretEnv: "KEY", keepPayload: true,
    when: e => e.body.go === true,
    input: e => {
      calls++
      if (e.body.fail) throw new Error("invalid payload")
      return { revision: e.body.ref, mode: "quick" }
    },
  })
  assert.deepEqual(simulateTrigger(filter, { body: {} }), { status: "filtered" })
  assert.equal(calls, 0)
  assert.deepEqual(simulateTrigger(filter, { body: { go: true, ref: "dev" } }), {
    status: "matched", input: { revision: "dev", mode: "quick", count: 1 },
  })
  const bad = simulateTrigger(filter, { body: { go: true, fail: true } })
  assert.equal(bad.status, "invalid")
  assert.match(bad.error, /invalid payload/)
})

test("Git filters match literal text and stars across path separators on the normalized ref", () => {
  const rule = git.push(build, {
    provider: "gitlab", secretEnv: "KEY", repository: "org/repo", keepPayload: true,
    branches: ["main", "release/*/v*?", "aa*aa"], input: e => ({ revision: e.commit.sha }),
  })
  assert.equal(rule.spec.keepPayload, true)
  const base = { event: "push", repository: "org/repo", branch: "main", commit: { sha: "abc" } }
  for (const branch of ["main", "release/abc/def/v2?", "aaaa"]) {
    const result = simulateTrigger(rule, { ...base, branch })
    assert.equal(result.status, "matched")
    assert.equal(result.input.revision, "abc")
  }
  for (const change of [{ repository: "bad" }, { branch: "release/abc/v1" }, { branch: "aaa" }, { event: "tag" }]) {
    assert.deepEqual(simulateTrigger(rule, { ...base, ...change }), { status: "filtered" })
  }
  assert.deepEqual(simulateTrigger(automation.triggers.release, { repository: "org/repo", tag: "v1.0" }), {
    status: "matched", input: { revision: "v1.0" },
  })
  assert.deepEqual(simulateTrigger(automation.triggers.review, { ...base, event: "pull_request", head: { sha: "def" } }), {
    status: "matched", input: { revision: "def" },
  })
})

test("success and completion distinguish canceled runs, definitions reject undeclared entries and unchecked options", () => {
  const { index, report } = automation.triggers
  assert.equal(onCompletion(build, sync, { keepPayload: true }).spec.keepPayload, true)
  const canceled = { run: { id: "run1", status: "canceled" } }
  assert.deepEqual(simulateTrigger(index, canceled), { status: "filtered" })
  assert.deepEqual(simulateTrigger(report, canceled), { status: "matched", input: { run: "run1", status: "canceled" } })
  assert.throws(() => project({ name: "app", pipelines: { sync }, triggers: { index } }), /undeclared/)
  assert.throws(() => project({ name: "app", pipelines: { sync, other: sync } }), /Duplicate/)
  assert.throws(() => webhook(sync, { secretEnv: "KEY", secret: "plain" } as never), /Unknown option/)
  assert.throws(() => interval("1h", sync, { when: () => true } as never), /Unknown option/)
})

function verifyTypes() {
  const config = { secretEnv: "KEY" }
  const typed = pipeline("typed", (args: { branch: string }) => args)
  interval("1h", typed, { input: { branch: "main" } })
  onCompletion(build, typed, { input: e => ({ branch: e.run.pipeline }) })
  onSuccess(build, defaults)
  // @ts-expect-error a required callable parameter needs an input
  interval("1h", typed)
  // @ts-expect-error missing revision
  schedule("0 0 * * *", build, { timezone: "UTC" })
  // @ts-expect-error unknown option in a static input
  schedule("0 0 * * *", build, { input: { revision: "v", typo: 5 } })
  // @ts-expect-error task dependencies are not JSON inputs
  interval("1h", typed, { input: typed({ branch: "main" }) })
  // @ts-expect-error mapper must return a string revision
  webhook(build, { ...config, input: () => ({ revision: 123 }) })
  // @ts-expect-error mapping is required for build, unlike raw webhooks
  git.push(build, { ...config, branches: ["main"] })
  // @ts-expect-error invalid enum member
  git.tag(build, { ...config, input: e => ({ revision: e.tag, mode: "bad" }) })
  // @ts-expect-error wrong ref filter
  git.pullRequest(defaults, { ...config, tags: ["main"] })
  // @ts-expect-error event is a run completion, not a push
  onCompletion(sync, build, { input: e => ({ revision: e.commit.sha }) })
  // @ts-expect-error required parameter
  onSuccess(sync, build)
  // @ts-expect-error defaulted inputs are still checked
  onCompletion(build, defaults, { input: { debug: "false" } })
  // @ts-expect-error filters are synchronous
  webhook(sync, { ...config, when: async () => true })
}
