import assert from "node:assert/strict"
import test from "node:test"
import { commandText, dependencies, dependentsByStep, implicitHost, outputSummary, relatedStep, stepAt } from "../src/stepInfo.ts"

test("step links preserve off-page IDs, deduplicate edges and use only visible status", () => {
  const node = { id: 203, status: "pending", data: [17, 202], control: [17, 201] }
  const page = [{ id: 201, status: "running" }, { id: 202, status: "passed" }, node]
  assert.deepEqual(dependencies(node), [17, 202, 201])
  assert.equal(stepAt(page, 17), undefined)
  assert.equal(stepAt(page, 201), page[0])
  assert.equal(stepAt(page, 204), undefined)
  assert.deepEqual(relatedStep(node, page, 17), { id: 201, title: "Waiting for" })
  assert.equal(relatedStep({ ...node, data: [17], control: [] }, page, 17), undefined)
})

test("reverse links include each dependent once in invocation order and stay within the page", () => {
  const page = [
    { id: 201, data: [17] },
    { id: 202, data: [201], control: [17, 201] },
    { id: 203, control: [201, 202] },
  ]
  assert.deepEqual(dependentsByStep(page), new Map([[201, [202, 203]], [202, [203]]]))
  assert.deepEqual(dependentsByStep([]), new Map())
})

test("only failed prerequisites on the current page can be labeled as blockers", () => {
  const node = { id: 203, status: "blocked", control: [202] }
  const failed = { id: 201, status: "failed" }
  assert.deepEqual(relatedStep(node, [failed, { id: 202, status: "failed" }, node], 7), { id: 202, title: "Blocked by" })
  assert.deepEqual(relatedStep(node, [node], 7), { id: 7, title: "Inspect run issue" })
  assert.equal(relatedStep(node, [node], node.id), undefined)
  assert.equal(relatedStep(node, [node]), undefined)
})

test("implicit host execution requires an unredacted attempt for an applicable handler", () => {
  const step = { kind: "step", name: "compile", handler: "workspace.exec", attempts: 1 }
  assert.equal(implicitHost(step, true), true)
  assert.equal(implicitHost(step, false), false)
  assert.equal(implicitHost({ ...step, options: { resources: {} } }, false), true)
  assert.equal(implicitHost({ ...step, options: { environment: { name: "worker" } } }, true), false)
  assert.equal(implicitHost({ ...step, attempts: 0 }, true), false)
  assert.equal(implicitHost({ ...step, reusedFrom: 1 }, true), false)
  assert.equal(implicitHost({ ...step, handler: "hash" }, true), false)
})

test("command previews quote arguments and ignore missing or malformed argv", () => {
  assert.equal(commandText({ argv: ["make", "a b", "", "a\nb", "MODE=dev"] }), 'make "a b" "" "a\\nb" MODE=dev')
  for (const input of [null, {}, { argv: [] }, { argv: "run" }, { argv: ["cmd", { secret: true }] }]) {
    assert.equal(commandText(input), undefined)
  }
})

test("result summaries keep falsey scalars and avoid dumping large or nested values", () => {
  assert.equal(outputSummary(undefined), undefined)
  assert.equal(outputSummary(null), undefined)
  assert.equal(outputSummary(false), "false")
  assert.equal(outputSummary(0), "0")
  assert.equal(outputSummary(""), '""')
  assert.equal(outputSummary({ count: 0, ok: true }), "count: 0 · ok: true")
  assert.equal(outputSummary({ result: { nested: true } }), "1 field")
  assert.equal(outputSummary([1, 2]), "2 items")
  assert.equal(outputSummary("x".repeat(200)), "x".repeat(120) + "…")
})
