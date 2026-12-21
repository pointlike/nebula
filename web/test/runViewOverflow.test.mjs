import assert from "node:assert/strict"
import test from "node:test"
import { overflowStart } from "../src/runViewOverflow.ts"

test("all views fit at the exact boundary without reserving More", () => {
  const tabs = [81.5, 57, 74, 52.5]
  for (const selected of tabs.keys()) {
    assert.equal(overflowStart(tabs, selected, 274, 62, 3), tabs.length)
    assert.ok(overflowStart(tabs, selected, 273.9, 62, 3) < tabs.length)
  }
})

test("a selected view past the cutoff displaces the last tab that would otherwise fit", () => {
  const tabs = [86, 59, 72, 54, 95, 62, 75]
  // More, Developer, Graph and the long Related runs label fit exactly.
  assert.equal(overflowStart(tabs, 4, 305, 59, 3), 2)
  assert.equal(overflowStart(tabs, 4, 304, 59, 3), 1)
  // Switching to the shorter All logs can free space for Timeline.
  assert.equal(overflowStart(tabs, 5, 347, 59, 3), 3)
  assert.equal(overflowStart(tabs, 4, 347, 59, 3), 2)
})

test("narrow widths retain the selection even when no other tab fits", () => {
  const tabs = [80, 57, 72, 50]
  assert.equal(overflowStart(tabs, 0, 130, 29, 2), 1)
  assert.equal(overflowStart(tabs, 3, 130, 29, 2), 0)
  assert.equal(overflowStart(tabs, 3, 161, 29, 2), 1)
})
