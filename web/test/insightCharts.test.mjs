import assert from "node:assert/strict"
import test from "node:test"
import { bucketAxis, drawing, indexAt, sampleAxis } from "../src/insights/chartData.ts"
import { change, display, findingGroups, findingValues, highest, trendPlot } from "../src/insights/overviewData.ts"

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

test("health metrics preserve zeros and distinguish percentage points from relative changes", () => {
  const prior = { count: 40, passed: 0, failed: 1, p95Us: 1e6, p95QueueUs: 0, cacheHits: 1, cacheMisses: 3 }
  const now = { count: 50, passed: 1, failed: 1, p95Us: 2e6, p50Us: 0, queueUs: 10e6, cacheHits: 0, cacheMisses: 3 }
  assert.deepEqual(change("runs", now, prior), { text: "+25%", tone: "mute" })
  assert.deepEqual(change("duration", now, prior), { text: "+100%", tone: "red" })
  assert.deepEqual(change("success", now, prior), { text: "+50 pp", tone: "green" })
  assert.deepEqual(change("cache", now, prior), { text: "−25 pp", tone: "red" })
  assert.equal(change("queue", { ...now, p95QueueUs: 10 }, prior), undefined)
  assert.equal(change("firstPass", now, prior), undefined)
  assert.equal(display("median", now), "0s")
  assert.equal(display("queue", now), "—")
  assert.equal(display("queue", prior), "0s")
  assert.equal(display("cache", now), "0%")
  assert.equal(display("firstPass", { count: 1, firstPassRate: .765 }), "76.5%")
})

test("Overview compares matching bucket indices and never fills in missing prior intervals", () => {
  const series = [8, 0, 9].map((count, from) => ({ count, p95Us: from, from, to: from + 1 }))
  const previousSeries = [{ count: 2, p95Us: 2 }, { count: 1, p95Us: 0 }]
  const plot = trendPlot("duration", { series, previousSeries })
  assert.deepEqual(plot.lines.map(l => l.values), [[0, undefined, 2], [2, 0, undefined]])
  assert.equal(plot.lines[1].dashed, true)
  const { points } = bucketAxis({ from: 0, to: 3 }, series)
  const { layers } = drawing(plot, plot.lines, points)
  assert.equal(layers[1].dots.match(/M/g).length, 2)
  assert.equal(layers[1].path, "")
  assert.equal(trendPlot("runs", { series }).lines.length, 1)
  assert.deepEqual(trendPlot("runs", { series }).lines[0].values, [8, 0, 9])
  assert.deepEqual(trendPlot("queue", { series }).lines[0].values, [undefined, undefined, undefined])
})

test("the fitted trend scale contains both periods and keeps sparse or flat data finite", () => {
  for (const [metric, values] of [
    ["success", [99.2, 99.3, 100]], ["success", [0, 0]], ["runs", [0, 10, 4]],
    ["duration", [61e6, 62e6, 60e6]], ["duration", [0]], ["duration", [undefined]],
  ]) {
    const plot = trendPlot(metric, { series: [] })
    const { points } = bucketAxis({ from: 0, to: 2 }, [{ from: 0, to: 1 }, { from: 1, to: 2 }])
    const { ticks, y, layers } = drawing(plot, [{ values: values.slice(0, 2) }, { values: values.slice(2) }], points)
    assert.ok(ticks.length >= 2 && ticks.length <= 6)
    assert.equal(new Set(ticks.map(n => plot.format(n))).size, ticks.length)
    for (const value of values) if (value != null) assert.ok(y(value) >= 0 && y(value) <= 100)
    for (const line of layers) assert.doesNotMatch(line.path + line.dots, /NaN|Infinity/)
    if (metric === "success" && values[0] > 99) assert.ok(ticks.at(-1) >= 99)
  }
})

test("the findings preview spans pipelines and includes an improvement without losing other findings", () => {
  const regressions = ["a", "a", "b", "c", "d", "e"].map((project, i) => ({
    project, pipeline: "ci", kind: i === 1 ? "retries" : "duration",
  }))
  const improvement = { project: "c", pipeline: "build", kind: "improvement" }
  const list = [...regressions, improvement]
  const groups = findingGroups(list)
  assert.deepEqual(groups.All.slice(0, 5).map(f => f.project), ["a", "b", "c", "d", "c"])
  assert.equal(groups.All[4], improvement)
  assert.deepEqual(new Set(groups.All), new Set(list))
  assert.equal(groups.All.length, list.length)
  assert.deepEqual(groups.Regressions, regressions)
  assert.deepEqual(groups.Improvements, [improvement])
  assert.deepEqual(findingGroups([]).All, [])
})

test("finding sparklines use oldest-first observations across cohorts, including binary outcomes", () => {
  const cohort = (...values) => ({ samples: values.map(value => ({ value })) })
  const recent = cohort(5, 0, 3)
  assert.deepEqual(findingValues({ recent, previous: cohort(2, 1) }), [1, 2, 3, 0, 5])
  assert.deepEqual(recent.samples.map(s => s.value), [5, 0, 3])
  assert.deepEqual(findingValues({ recent: cohort(1, 0, 0) }), [0, 0, 1])
})

test("evidence sorting preserves server order for ties and ranks timed zeros above untimed rows", () => {
  const rows = [{}, { p95Us: 0 }, { p95Us: 5 }, { p95Us: 5 }]
  const ordered = highest(rows, r => r.p95Us)
  assert.deepEqual(ordered, [rows[2], rows[3], rows[1], rows[0]])
  assert.equal(ordered[0], rows[2])
  assert.equal(rows[0].p95Us, undefined)
})
