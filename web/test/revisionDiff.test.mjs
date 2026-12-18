import assert from "node:assert/strict"
import test from "node:test"
import { changedFiles, diffLines, sourcePages } from "../src/revisionDiff.ts"

test("comparison distinguishes absent files, empty files and inherited properties", () => {
  const before = { same: "unchanged", constructor: "", a: "old" }
  const after = { same: "unchanged", ["__proto__"]: "", a: "new" }
  assert.deepEqual(changedFiles(before, after), [
    { path: "__proto__", before: undefined, after: "" },
    { path: "a", before: "old", after: "new" },
    { path: "constructor", before: "", after: undefined },
  ])
})

test("separate edits keep matching context and preserve both sources", () => {
  assert.deepEqual(diffLines("first\nold\nsame\nlast", "first\nnew\nsame\nmore\nlast"),
    ["  first", "- old", "+ new", "  same", "+ more", "  last"])
  const sources = [undefined, "", "\n", "a\nb\na\n", "a\na\nb", "b\r\nb\r\n", "a\n\n🙂\n"]
  for (const before of sources) for (const after of sources) {
    const lines = diffLines(before, after)
    const side = skip => lines.filter(line => line[0] !== skip).map(line => line.slice(2))
    assert.deepEqual(side("+"), before?.split("\n") ?? [])
    assert.deepEqual(side("-"), after?.split("\n") ?? [])
  }
})

test("large or newline-heavy files use bounded pages with no lost text", () => {
  for (const source of ["\n".repeat(100_000), "x".repeat(32_767) + "🙂".repeat(100_000), "a\r\n".repeat(60_000)]) {
    assert.equal(diffLines(source, ""), undefined)
    assert.equal(diffLines(undefined, source), undefined)
    const pages = sourcePages(source)
    assert.equal(pages.join(""), source)
    assert.ok(pages.every(page => page.length <= 32 * 1024 && page.isWellFormed() && !page.endsWith("\r")))
  }
})
