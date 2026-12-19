import assert from "node:assert/strict"
import test from "node:test"
import { bucketAxis, drawing, indexAt, sampleAxis } from "../src/insights/chartData.ts"

const seconds = times => times.map(t => ({ at: t * 1e6 }))

test("a short final bucket keeps its true width and half-open hit boundaries", () => {
  const axis = bucketAxis({ from: 30, to: 55 }, [{ from: 30, to: 40 }, { from: 40, to: 50 }, { from: 50, to: 55 }])
  assert.deepEqual(axis.points.map(p => [p.left, p.x, p.right]), [[0, 20, 40], [40, 60, 80], [80, 90, 100]])
  assert.deepEqual([25, 30, 39, 40, 49, 50, 55, 60].map(t => indexAt(axis, t)), [0, 0, 0, 1, 1, 2, 2, 2])
})

test("system points use real time, clip the first interval and leave gaps in both fill and stroke", () => {
  const range = { from: 2e6, to: 52e6 }
  const axis = sampleAxis(range, seconds([0, 5, 10, 25, 30, 50]), 5e6)
  assert.deepEqual(axis.points.map(p => p.x), [0, 6, 16, 46, 56, 96])
  assert.equal(axis.points[0].at, 0)
  assert.equal(axis.points[0].from, range.from)
  assert.equal(axis.points.at(-1).to, range.to)
  assert.equal(indexAt(axis, 17e6), 2)
  assert.equal(indexAt(axis, 18e6), 3)
  const { layers, area } = drawing({}, [{ values: [0, 1, 0, 4, 3, 0] }], axis.points)
  assert.equal(layers[0].path.match(/M/g).length, 2)
  assert.equal(layers[0].dots, "M96 100h0")
  assert.equal(area.match(/Z/g).length, 3)
})

test("the reported interval distinguishes irregular timestamps from missing groups", () => {
  const range = { from: 0, to: 100e6 }
  const rows = seconds([10, 15, 40, 60])
  const axis = sampleAxis(range, rows, 15e6)
  assert.deepEqual(axis.points.map(p => p.gap), [false, false, false, true])
  assert.deepEqual(axis.points.map(p => p.to), [15e6, 30e6, 45e6, 75e6])
  const finer = sampleAxis(range, rows, 5e6)
  assert.deepEqual(finer.points.map(p => p.gap), [false, false, true, true])
  assert.deepEqual(finer.points.map(p => p.to), [15e6, 20e6, 45e6, 65e6])
})

test("no readings and a single recorded zero are distinct; missing values break a percentile line", () => {
  const range = { from: 0, to: 100e6 }
  assert.equal(indexAt(sampleAxis(range, [], 5e6), 0), -1)
  const one = sampleAxis(range, seconds([35]), 5e6)
  assert.equal(indexAt(one, 90e6), 0)
  const zero = drawing({}, [{ values: [0] }], one.points)
  assert.equal(zero.layers[0].dots, "M35 100h0")
  assert.equal(zero.y(0), 100)
  const buckets = bucketAxis({ from: 0, to: 5 }, [0, 1, 2, 3, 4].map(from => ({ from, to: from + 1 })))
  const data = drawing({ unit: "percent" }, [{ values: [0, 50, undefined, 75, 100] }], buckets.points)
  assert.equal(data.layers[0].path, "M10 100L30 50M70 25L90 0")
  assert.equal(data.area.match(/Z/g).length, 2)
})

test("outcome stacks scale to visible totals, not the tallest individual series", () => {
  const range = { from: 0, to: 100e6 }
  const { points } = bucketAxis(range, [range])
  const lines = [{ values: [6] }, { values: [4] }]
  const both = drawing({ stacked: true }, lines, points)
  const one = drawing({ stacked: true }, lines.slice(1), points)
  assert.ok(both.y(10) >= 0)
  assert.ok(one.y(4) >= 0 && one.y(10) < 0)
})
