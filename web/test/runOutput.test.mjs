import assert from "node:assert/strict"
import test from "node:test"
import { defaultPanel, developerLogs, excerpt, journalBuffer, passedResult, rememberExcerpt } from "../src/runOutput.ts"

const step = { id: 209, kind: "step", status: "failed" }
const access = { allowed: true, linked: false, loaded: false }

test("passed runs select the final successful handler even when setup took longer", () => {
  const setup = { ...step, id: 2, name: "snapshot", status: "passed", durationUs: 60e6 }
  const report = { ...setup, id: 3, name: "Publish", durationUs: 100 }
  const wait = { ...setup, id: 4, kind: "timer" }
  assert.equal(passedResult([setup, report, wait, step]), report)
  assert.equal(passedResult([wait]), wait)
  assert.equal(passedResult([]), undefined)
})

test("completed empty logs open a visible result or overview and preserve links and live logs", () => {
  const done = { ...step, status: "passed" }
  for (const output of [false, 0, "", { tests: 71 }]) {
    assert.equal(defaultPanel(done, { output }, "empty", false), "Output")
    assert.equal(defaultPanel(done, { output }, "hidden", true), "Output")
    for (const logs of ["present", "loading"]) assert.equal(defaultPanel(done, { output }, logs, false), "Logs")
  }
  assert.equal(defaultPanel(done, undefined, "empty", true), "Logs")
  assert.equal(defaultPanel(done, undefined, "hidden", true), "Overview")
  assert.equal(defaultPanel(done, { outputHash: "digest" }, "empty", false), "Overview")
  assert.equal(defaultPanel(step, undefined, "empty", false), "Overview")
  assert.equal(defaultPanel({ ...step, status: "running" }, undefined, "empty", false), "Logs")
  assert.equal(defaultPanel({ ...step, kind: "signal", status: "waiting" }, undefined, "hidden", false), "Overview")
})

test("journal step lookup follows completed fragments without reindexing interleaved steps", () => {
  const append = journalBuffer()
  const write = (id, text, attempt = 1) => ({ id, at: 100, stream: "stdout", text, attempt })
  const first = append([write(1, "wor"), write(2, "note\n")])
  const second = append([write(1, "king\n"), write(2, "more\n"), write(1, "done\n", 2)])
  assert.deepEqual(first.forStep(1).map(l => l.text), ["wor"])
  assert.deepEqual(second.forStep(1).map(l => [l.text, l.number, l.attempt]), [["working", 1, 1], ["done", 2, 2]])
  assert.equal(second.forStep(2)[0], first.lines[1])
  assert.deepEqual(second.forStep(3), [])
  assert.equal(second.lines.length, 4)
})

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
