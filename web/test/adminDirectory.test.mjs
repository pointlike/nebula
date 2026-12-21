import assert from "node:assert/strict"
import test from "node:test"
import { accessRows, directoryIndex, removalImpact } from "../src/admin/identityIndex.ts"
import { grantIndex } from "../src/admin/rights.ts"

const alice = "user:alice", ci = "service:ci", release = "team:release", eng = "team:engineering"
const grant = (subject, role, scope) => ({ subject, role, scope })
const catalog = {
  pipelines: ["build", "deploy", "test"].map(pipeline => ({ project: "app", pipeline, state: "active" })),
}
const state = {
  accounts: [{ name: alice, disabled: false }, { name: ci, disabled: true }],
  teams: [release, eng, "team:empty"],
  members: [{ name: alice, team: release }, { name: alice, team: eng }, { name: ci, team: release }],
  agents: [{ id: "linux", pool: "build" }, { id: "mac", pool: "build" }],
  boundaries: [{ scope: "app/deploy", runAs: ci, revision: "a".repeat(64) }],
  tokens: [{ name: alice, session: true }],
  grants: [
    grant(release, "runner", "app"), grant(release, "use", "pool:build"),
    grant(release, "use", "pool:prod"), grant(release, "use", "secret:key"),
    grant(eng, "runner", "app/test"), grant(eng, "use", "pool:prod"),
    grant(alice, "operator", "app/build"), grant(alice, "use", "agent:linux"),
    grant(alice, "viewer", "*"), grant(alice, "manage", "pool:build"),
  ],
}

test("directory rows count direct grants, link both types of members and keep disabled execution identities", () => {
  const users = directoryIndex(state, "accounts")
  const teams = directoryIndex(state, "teams")
  const services = directoryIndex(state, "services")
  assert.equal(users.size, 1)
  assert.equal(users.get(alice).direct, 4)
  assert.equal(users.get(alice).inherited, 6)
  assert.deepEqual([...users.get(alice).roles], ["operator", "use", "viewer", "manage", "runner"])
  assert.deepEqual([...teams.get(release).roles], ["runner", "use"])
  assert.equal(services.get(ci).inherited, 4)
  assert.equal(teams.get(release).inherited, 0)
  assert.deepEqual(users.get(alice).members, [release, eng])
  assert.deepEqual(users.get(alice).tokens, state.tokens)
  assert.deepEqual(teams.get(release).members, [alice, ci])
  assert.deepEqual(teams.get("team:empty").members, [])
  assert.deepEqual(services.get(ci).pins, state.boundaries)
  assert.equal(services.get(ci).account.disabled, true)
})

test("removal distinguishes project launch grants from retained direct and other-team rights", () => {
  const impact = removalImpact(grantIndex(state)(alice), release, state, catalog)
  const at = scope => impact.rows.find(row => row.scope === scope)
  assert.deepEqual(impact.launch, { lost: 1, kept: 2 })
  assert.deepEqual(at("app/deploy"), { scope: "app/deploy", lost: ["run"], kept: ["view"] })
  assert.deepEqual(at("app/build").lost, [])
  assert.deepEqual(at("app/test").lost, [])
  assert.deepEqual(impact.pools, { lost: 1, kept: 1 })
  assert.deepEqual(at("pool:build").lost, ["use"])
  assert.deepEqual(at("agent:linux").lost, [])
  assert.deepEqual(at("agent:mac").lost, ["use"])
  assert.deepEqual(at("secret:key").lost, ["use"])
})

test("delegated pipelines report pinned rights and an independent admin retains access", () => {
  const team = [grant(release, "maintainer", "*"), grant(release, "publish", "app"), grant(release, "use", "resource:bot")]
  const rows = accessRows(team, state, catalog)
  const deploy = rows.find(row => row.scope === "app/deploy")
  assert.equal(deploy.pin.runAs, ci)
  assert.deepEqual(deploy.actions, ["view", "run", "operate", "sources"])
  assert.ok(rows.find(row => row.scope === "app").actions.includes("maintain"))
  const impact = removalImpact([...team, grant(alice, "admin", "*")], release, state, catalog)
  assert.deepEqual(impact.launch, { lost: 0, kept: 3 })
  assert.ok(impact.rows.every(row => !row.lost.length))
})

test("unregistered workers and scopes still appear with an unavailable catalog", () => {
  const rows = removalImpact([grant(release, "use", "agent:new"), grant(release, "runner", "future")], release, {}).rows
  assert.deepEqual(rows.map(row => row.scope), ["future", "agent:new"])
})
