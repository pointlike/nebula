import assert from "node:assert/strict"
import test from "node:test"
import { layout } from "../src/graphLayout.ts"

const step = (id, fields) => ({ id, kind: "step", name: `batch-${id}`, status: "passed", ...fields })
function fan(count) {
  const branches = Array.from({ length: count }, (_, i) => step(i + 2, { control: [1] }))
  return [step(1), ...branches, step(count + 2, { data: branches.map(s => s.id), control: [1] })]
}

test("folded cards retain each member's data and control connections", () => {
  const nodes = fan(8)
  const graph = layout(nodes, false, false, new Set())
  assert.equal(graph.cards.length, 3)
  assert.equal(graph.cards[1].label, "batch-2 … 9")
  for (let id = 2; id <= 9; id++) {
    assert.equal(graph.positions.get(id), graph.cards[1])
    assert.ok(graph.adjacent.get(id).data)
    assert.ok(graph.adjacent.get(id).control)
  }
  assert.equal(graph.paths.control.split("M").length - 1, 9)
  assert.equal(graph.paths.data.split("M").length - 1, 8)
  nodes[4].name = "another task"
  assert.equal(layout(nodes, false, false, new Set()).cards[1].label, "8 parallel steps")
})

test("expanded groups use a single desktop column or pairs on mobile, including odd batches", () => {
  for (const n of [3, 5, 6, 7, 8]) {
    const nodes = fan(n)
    for (const vertical of [false, true]) {
      const { cards, groups, width, height, adjacent } = layout(nodes, vertical, vertical, new Set(n > 5 ? [2] : []))
      const batch = cards.slice(1, -1), frame = groups[0]
      assert.equal(cards.length, nodes.length)
      assert.equal(new Set(batch.map(c => c.x)).size, vertical ? 2 : 1)
      assert.equal(new Set(batch.map(c => c.y)).size, vertical ? Math.ceil(n / 2) : n)
      if (vertical) {
        assert.equal(width, frame.width)
        assert.ok(frame.y + frame.height < cards.at(-1).y)
      }
      for (const c of batch) {
        assert.ok(c.x >= frame.x && c.x + c.width <= frame.x + frame.width)
        assert.ok(c.y > frame.y && c.y + c.height <= frame.y + frame.height)
        assert.ok(c.x + c.width <= width && c.y + c.height <= height)
        const edges = adjacent.get(c.node.id)
        assert.ok(edges.data && edges.control)
        assert.doesNotMatch(edges.data + edges.control, /NaN|undefined/)
      }
    }
  }
})

test("only sibling steps fold; off-page parents do not create phantom edges", () => {
  const nodes = Array.from({ length: 10 }, (_, i) =>
    step(201 + i, { parent: i < 6 ? 1 : 2, data: [105] }))
  nodes[6].kind = "signal"
  const graph = layout(nodes, true, true, new Set())
  assert.deepEqual(graph.cards.map(c => c.members?.length ?? 1), [6, 1, 3])
  assert.equal(graph.adjacent.size, 0)
  assert.deepEqual(graph.paths, { data: "", control: "" })
})
