import assert from "node:assert/strict"
import test from "node:test"
import { logBuffer, logHref, runRoute } from "../src/logOutput.ts"
import { anchorRow, highlights, includes, indexOutput, lineHeight, offsets, rowAt } from "../logs/window.ts"

const write = (text, fields) => ({ id: 2, at: 100, stream: "stdout", text, ...fields })

test("interleaved streams keep the first timestamp and stable per-invocation numbers", () => {
  const append = logBuffer()
  const first = append([write("down"), write("note\n", { stream: "stderr" }), write("other", { id: 8 })])
  const next = append([
    write("loading\r", { at: 200 }), write("new attempt", { attempt: 2 }),
    write("done\r\n\nlast", { at: 300 }), write("limit reached", { stream: "system" }),
  ])
  assert.equal(first[0].text, "down")
  assert.equal(next[0].at, 100)
  assert.equal(next[0].progress, true)
  assert.equal(next[1], first[1])
  assert.deepEqual(next.map(l => [l.id, l.number, l.attempt, l.text]), [
    [2, 1, 1, "done"], [2, 2, 1, "note"], [8, 1, 1, "other"], [2, 3, 2, "new attempt"],
    [2, 4, 1, ""], [2, 5, 1, "last"], [2, 6, 1, "limit reached"],
  ])
})

test("arbitrary write and page boundaries preserve progress, ANSI color and CRLF", () => {
  const text = "loading 1%\rloading 50%\rloaded\r\n\x1b[1;32mbuilt\npassed\x1b[0m\nplain\n"
  const expected = logBuffer()([write(text)])
  assert.deepEqual(expected.map(l => [l.text, l.progress, l.tone]), [
    ["loaded", true, undefined], ["built", false, "success"], ["passed", false, "success"], ["plain", false, undefined],
  ])
  for (let split = 1; split < text.length; split++) {
    const append = logBuffer()
    append([write(text.slice(0, split))])
    assert.deepEqual(append([write(text.slice(split))]), expected)
  }
  assert.deepEqual(logBuffer()(Array.from(text, c => write(c))), expected)
  const [last] = logBuffer()([write("\x1b[31mretrying\r\x1b[32mready\x1b[0m\r\n")])
  assert.equal(last.tone, "success")
  assert.equal(last.text, "ready")
})

test("ordinary stderr and red ANSI text alone do not mark a diagnostic", () => {
  const rows = logBuffer()([
    write("normal\n\x1b[31mred\x1b[0m\n", { stream: "stderr" }),
    write("src/index.ts:24:2: error TS2322: wrong type\nAssertionError: expected 0\npanic: stopped\n"),
  ])
  assert.deepEqual(rows.map(l => l.tone), [undefined, "red", "error", "error", "error"])
})

test("the first error tracks its visible row as output arrives and folds open", () => {
  const append = logBuffer()
  const initial = append([write("ok\n".repeat(12))])
  assert.equal(indexOutput(initial, "", new Set()).cause, -1)
  const lines = append([write("error: disconnected\nerror: retry failed\n" + "cleaning up\n".repeat(50))])
  for (const [query, expected] of [["", 1], ["ok", 12]]) {
    const { rows, cause } = indexOutput(lines, query, new Set())
    assert.equal(cause, expected)
    assert.equal(rows[cause].line.number, 13)
  }
})

test("a link, search or explicit expansion exposes every occurrence without merging retries", () => {
  const lines = logBuffer()([write("ok ok\n".repeat(4)), write("ok ok\n", { attempt: 2 })])
  const folded = indexOutput(lines, "", new Set())
  assert.deepEqual(folded.rows.map(r => [r.line.number, r.count]), [[1, 4], [5, 1]])
  const link = { id: 2, from: 4, to: 2 }
  const linked = indexOutput(lines, "", new Set(), link)
  assert.deepEqual(linked.rows.filter(r => includes(link, r.line)).map(r => r.line.number), [2, 3, 4])
  assert.equal(anchorRow(folded.rows, lines[2]), 0)
  assert.equal(anchorRow(linked.rows, lines[2]), 2)
  assert.equal(indexOutput(lines, "", new Set(["2:1"])).rows.length, 5)
  const found = indexOutput(lines, "OK", new Set())
  assert.equal(found.hits.length, 10)
  assert.deepEqual(found.hits.at(-1), { row: 4, column: 3 })
})

test("a dense single line keeps every search hit with bounded highlighting", () => {
  const lines = logBuffer()([write("ok\n" + "ok".repeat(20000))])
  const { rows, hits } = indexOutput(lines, "ok", new Set())
  assert.equal(hits.length, 20001)
  for (const hit of [1, 10000, 20000]) {
    const visible = highlights(rows[1], hit)
    assert.ok(visible.length <= 512)
    assert.ok(visible.includes(hits[hit].column))
  }
})

test("wrapped and unwrapped windows locate the same line in a large write", () => {
  const lines = logBuffer()([write(Array.from({ length: 2000 }, (_, i) => `row ${i + 1}\n`).join(""))])
  const { rows } = indexOutput(lines, "", new Set())
  for (const width of [4, 80, Infinity]) {
    const y = offsets(rows, width)
    assert.equal(rows[rowAt(y, y[1699] - 1)].line.number, 1699)
    assert.equal(rows[rowAt(y, y[1699])].line.number, 1700)
    assert.equal(y[1700] - y[1699], (width === 4 ? 2 : 1) * lineHeight)
    assert.equal(rowAt(y, y.at(-1)), 1999)
  }
})

test("step, inspector and all-step links preserve their scope independently of the selection", () => {
  const range = { id: 202, from: 1703, to: 1700 }
  assert.deepEqual(runRoute("#run?invocation=202"), { invocation: 202 })
  for (const [scope, inspector] of [[202, true], [202, false], [undefined, false]]) {
    const href = logHref("run?1", scope, range, inspector)
    assert.ok(href.startsWith("#run%3F1?"))
    assert.deepEqual(runRoute(href), { invocation: 202, view: inspector ? "inspect" : "logs", range, scope })
  }
  assert.deepEqual(runRoute(logHref("run", undefined, undefined, false, 8)),
    { invocation: 8, view: "logs", range: undefined, scope: undefined })
  for (const invalid of ["0", "-2", "3-", "1-0", "9999999999999999999"]) {
    assert.equal(runRoute(`#run?view=logs&invocation=2&lines=${invalid}`).range, undefined)
  }
})
