import assert from "node:assert/strict"
import test from "node:test"
import { canToggle, credentialCounts, credentials, expiry, noFilters } from "../src/admin/accountState.ts"

const now = 1765000000000000
const day = 86_400_000_000
const token = { id: "a", name: "user:alex", label: "browser", session: false, expires: now + day + 1 }
const current = { ...token, id: "b", label: "cli", session: true, expires: now + day }
const rows = [
  token, current, { ...current, id: "c", name: "user:alex2", expires: now + 1 },
  { ...token, id: "d", name: "service:alex", expires: now },
]

test("credentials use the server's session flag, exact account and current browser ID, never labels", () => {
  const select = filters => credentials(rows, { ...noFilters, ...filters }, now, current.id)
  assert.deepEqual(select({ owner: "user:alex", type: "token" }), [token])
  assert.deepEqual(select({ owner: "user:alex", type: "session", status: "soon" }), [current])
  assert.deepEqual(select({ status: "current" }), [current])
  assert.deepEqual(select({ status: "others" }), [rows[2]])
  assert.deepEqual(select({ type: "token", status: "current" }), [])
  assert.deepEqual(credentials(rows, { ...noFilters, status: "current" }, now), [])
})

test("expiry boundaries use Unix microseconds and exclude elapsed rows from the next 24 hours", () => {
  assert.deepEqual(credentialCounts(rows, now), { tokens: 2, sessions: 2, soon: 2, expired: 1 })
  assert.equal(expiry(current, now), "soon")
  assert.equal(expiry(token, now), "later")
  assert.deepEqual(credentials(rows, { ...noFilters, status: "soon" }, now + 1), [token, current])
  assert.deepEqual(credentials(rows, { ...noFilters, status: "expired" }, now + day), rows.slice(1))
})

test("use alone can't change admission; independent management requires a live enabled agent", () => {
  const agent = { online: true, canUse: false, canManage: true, draining: true }
  assert.ok(canToggle(agent))
  assert.ok(!canToggle({ ...agent, canManage: false, canUse: true }))
  assert.ok(!canToggle({ ...agent, disabled: true }))
  assert.ok(!canToggle({ ...agent, online: false }))
})
