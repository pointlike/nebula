import assert from "node:assert/strict"
import test from "node:test"
import { developerLogs, excerpt, rememberExcerpt } from "../src/runOutput.ts"

const step = { id: 209, kind: "step", status: "failed" }
const access = { allowed: true, linked: false, loaded: false }

test("Developer reads one attempt and reuses an explicitly opened journal", () => {
  assert.equal(developerLogs(step, access), "invocation=209&attempt=1")
  assert.equal(developerLogs({ ...step, attempts: 3 }, access), "invocation=209&attempt=3")
  assert.equal(developerLogs(step, { ...access, linked: true }), "journal")
  assert.equal(developerLogs(step, { ...access, loaded: true }), "journal")
})

test("log access gates previews, existing journal data and deep links", () => {
  for (const linked of [true, false]) for (const loaded of [true, false]) {
    assert.equal(developerLogs(step, { allowed: false, linked, loaded }), false)
    assert.equal(developerLogs(undefined, { allowed: true, linked, loaded }), false)
  }
})

test("non-handler invocations, reused steps and unstarted work open on details", () => {
  for (const kind of ["pipeline", "join", "child", "timer", "signal"]) {
    assert.equal(developerLogs({ ...step, kind }, access), false)
  }
  assert.equal(developerLogs({ ...step, reusedFrom: 12 }, access), false)
  assert.equal(developerLogs({ ...step, status: "blocked" }, access), false)
  assert.equal(developerLogs({ ...step, status: "canceled", attempts: 1 }, access), "invocation=209&attempt=1")
})

test("bounded snapshots replace earlier tails without appending duplicate lines", () => {
  const write = { id: step.id, at: 100, stream: "stdout", text: "working\rcomplete\n" }
  const key = developerLogs(step, access)
  const first = excerpt({ logs: [write], truncated: false }, 4)
  assert.equal(first.lines[0].text, "complete")
  const old = rememberExcerpt(new Map(), key, first)
  const next = rememberExcerpt(old, key, excerpt({ logs: [write], truncated: true }, 7))
  assert.equal(old.get(key).cursor, 4)
  assert.equal(next.get(key).cursor, 7)
  assert.equal(next.get(key).lines.length, 1)
  assert.equal(next.get(key).truncated, true)
  let recent = next
  const empty = excerpt({ logs: null, truncated: true }, 8)
  assert.deepEqual(empty.lines, [])
  for (let id = 1; id <= 200; id++) recent = rememberExcerpt(recent, developerLogs({ ...step, id }, access), empty)
  assert.equal(recent.has(key), false)
  assert.equal(recent.size, 6)
})