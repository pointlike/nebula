import assert from "node:assert/strict"
import test from "node:test"
import {
  auditEntities, auditHref, auditRoute, isSubject, localTime, resultTone, searchParams,
} from "../src/admin/auditLog.ts"

test("audit navigation preserves literal filters and the page, keeping selection out of the API query", () => {
  const values = {
    q: "50%_ & ?", actor: "user:a+b", action: "POST /api/access", target: "x/y", result: "40",
    from: "1765432100000000", to: "1765432200000000",
  }
  const filters = new URLSearchParams(values)
  const older = auditRoute(auditHref(filters, { before: "4321" }))
  const open = auditRoute(auditHref(older.params, { event: "4300" }) + "&unused=ignore")
  assert.equal(open.event, 4300)
  assert.equal(open.base, auditHref(filters))
  assert.deepEqual(Object.fromEntries(open.params), { ...values, before: "4321" })
  assert.equal(auditHref(open.params), auditHref(older.params))
  assert.equal(auditHref(open.params, { before: "" }), open.base)
})

test("editing a search resets the cursor without rounding microsecond bounds or shifting wall time", () => {
  const from = "1765432100123456", to = "1765432200999999"
  const previous = new URLSearchParams({ before: "234", from, to })
  const values = { actor: " user:alice ", from: localTime(from), to: localTime(to) }
  assert.deepEqual(Object.fromEntries(searchParams(values, previous)), { actor: "user:alice", from, to })
  const date = new Date(2026, 8, 15, 13, 30)
  const changed = searchParams({ ...values, to: "2026-09-15T13:30" }, previous)
  assert.equal(changed.get("to"), String(date.getTime() * 1000))
  assert.equal(localTime(changed.get("to")), "2026-09-15T13:30")
  assert.equal(auditRoute(auditHref(changed)).error, "")
  for (const bad of ["from=3&to=3", "from=4&to=3", "to=0", "from=-10", "to=NaN", "before=1.5"]) {
    assert.ok(auditRoute("@access/audit?" + bad).error, bad)
  }
})

test("quick ranges resolve to fixed microsecond bounds while preserving text filters", () => {
  const now = 1765432100123
  for (const range of ["1", "24"]) {
    const params = searchParams({ actor: "user:alice", range }, new URLSearchParams("before=500"), now)
    assert.deepEqual(Object.fromEntries(params), {
      actor: "user:alice", from: String((now - Number(range) * 3_600_000) * 1000), to: String(now * 1000),
    })
    assert.equal(auditRoute(auditHref(params)).error, "")
  }
})

test("audit targets distinguish delegated, standalone and rejected launches", () => {
  const launch = target => auditEntities({ action: "launch", target })
  assert.deepEqual(launch("app/deploy run-1 as service:publisher"), [
    { kind: "Pipeline", name: "app/deploy" }, { kind: "Run", name: "run-1" }, { kind: "Identity", name: "service:publisher" },
  ])
  assert.deepEqual(launch("hello as system:admin"), [{ kind: "Run", name: "hello" }])
  assert.deepEqual(launch("app/deploy"), [{ kind: "Pipeline", name: "app/deploy" }])
  assert.equal(isSubject("system:automation"), false)
  assert.equal(isSubject("anonymous"), false)
})

test("structured targets expose only recognized entities, including bulk actions", () => {
  const entities = (action, target) => auditEntities({ action, target }).map(e => `${e.kind} ${e.name}`)
  assert.deepEqual(entities("grant", "team:release use secret:key"), ["Identity team:release", "Binding secret:key"])
  assert.deepEqual(entities("remove", "team:release user:alice"), ["Identity team:release", "Identity user:alice"])
  assert.deepEqual(entities("boundary", "app/deploy    service:publish abcdef"), [
    "Identity service:publish", "Boundary app/deploy", "Pipeline app/deploy",
  ])
  assert.deepEqual(entities("POST /api/pipelines/{project}/{pipeline}/run", "/api/pipelines/app/build/run"), ["Pipeline app/build"])
  assert.deepEqual(entities("publish", "app/build ab, app/test cd"), ["Pipeline app/build", "Pipeline app/test"])
  assert.deepEqual(entities("drain", "local,worker-2"), ["Agent local", "Agent worker-2"])
  assert.deepEqual(entities("grant", "https://example.org/a user:x/../b"), [])
  assert.deepEqual(entities("login", "password"), [])
})

test("HTTP outcomes and coordinator verdicts use the same result badges", () => {
  for (const value of ["ok", "accepted", "200", "204"]) assert.equal(resultTone(value), "green")
  for (const value of ["denied", "failed", "401", "503"]) assert.equal(resultTone(value), "red")
  assert.equal(resultTone("unknown"), "neutral")
})
