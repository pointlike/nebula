import assert from "node:assert/strict"
import test from "node:test"
import { durationPlot, runtime } from "../src/pipelineDuration.ts"
import { pipelineFilters, pipelineRunsHref } from "../src/pipelineFilters.ts"

const points = Array.from({ length: 32 }, (_, i) => ({
  id: `run-${i}`, startedAt: 60e6 - i * 1000, endedAt: 60e6, status: i < 8 ? "passed" : "canceled",
}))

test("duration bars preserve the newest results and legend at narrow widths", () => {
  const plot = durationPlot(points, 208)
  assert.deepEqual(plot.points.map(r => r.id), points.slice(0, 8).map(r => r.id).reverse())
  assert.deepEqual(plot.outcomes, ["passed"])
  assert.deepEqual(plot.labels.map(t => t.at), [0, 7])
  assert.deepEqual(durationPlot(points, 160).labels.map(t => t.at), [5])
  assert.equal(runtime(plot.points.at(-1)), 0)
  const wide = durationPlot(points, 1800)
  assert.deepEqual(wide.outcomes, ["passed", "canceled"])
  assert.equal(wide.points.length, 32)
  assert.equal(wide.labels[0].at, 0)
  assert.equal(wide.labels.at(-1).at, 31)
  assert.equal(new Set(wide.labels.map(t => t.text)).size, 10)
})

test("axis labels stay separated even when only some columns can be labeled", () => {
  for (const width of [200, 320, 565, 820, 1024, 1280, 2000]) {
    for (let n = 1; n <= 32; n++) {
      const plot = durationPlot(points.slice(0, n), width)
      const centers = plot.labels.map(({ at }) =>
        Math.min(width - 44, Math.max(44, (at + .5) * width / plot.points.length)))
      for (let i = 1; i < centers.length; i++) assert.ok(centers[i] - centers[i - 1] >= 88)
    }
  }
})

test("duration scale covers zero through hours and duplicate timestamps share a label", () => {
  for (const us of [0, 1, 353, 1000, 1e6, 61e6, 7 * 3600e6]) {
    const run = { ...points[0], endedAt: points[0].startedAt + us }
    const plot = durationPlot([run, { ...run, id: "another" }], 900)
    assert.ok(plot.step > 0 && plot.step * 4 >= us)
    assert.equal(plot.labels.length, 1)
  }
})

test("pipeline run links round-trip search and status without changing catalog scope", () => {
  const path = "#@pipelines/shop/test"
  assert.equal(pipelineRunsHref(path), `${path}/runs`)
  const digest = "a".repeat(64)
  assert.equal(pipelineRunsHref(path, digest), `${path}/runs?q=${digest}`)
  const q = "build?#12 / +"
  assert.deepEqual(pipelineFilters(pipelineRunsHref(path, ` ${q} `, "active")), { q, phase: "active" })
  assert.deepEqual(pipelineFilters(`${path}/runs?phase=bad&history=1`), { q: "", phase: "" })
})
