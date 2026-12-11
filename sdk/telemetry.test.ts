import assert from "node:assert/strict"
import { test } from "node:test"
import { pipeline, step } from "@nebula/sdk"
import { counter, gauge, histogram, log } from "@nebula/sdk/telemetry"
import { mock, simulate, type Measurement, type LogEntry } from "@nebula/sdk/testing"
import budget from "../examples/telemetry/budget.ts"

test("the budget project records typed samples and log fields without handlers", async () => {
  const result = await simulate(budget({ target: "mobile", sizeKiB: 520 }))
  assert.equal(result.status, "passed")
  assert.deepEqual(result.output, { target: "mobile", result: "over", remaining: -8 })
  assert.deepEqual(result.trace.map(row => row.kind), ["pipeline"])
  const samples: Measurement[] = result.measurements
  assert.deepEqual(samples, [
    { kind: "counter", name: "bundle.checks", description: "Bundle size checks", value: 1, labels: { target: "mobile", result: "over" } },
    { kind: "histogram", name: "bundle.size_kib", value: 520, labels: { target: "mobile" } },
    { kind: "gauge", name: "bundle.headroom_kib", value: -8, labels: { target: "mobile" } },
  ])
  const entry: LogEntry = result.logs[0]
  assert.deepEqual(entry, {
    kind: "log", level: "warn", message: "Bundle exceeds budget",
    fields: { target: "mobile", sizeKiB: 520, limitKiB: 512 },
  })
})

test("a lazy handle delivers once per simulation, even across concurrent runs and awaits", async () => {
  const shared = counter("started").inc()
  const note = log.debug("start")
  const read = step<void, string>("read")
  const write = step<string>("write")
  const run = pipeline("job", async () => {
    counter("unused").add(-1)
    log.warn("unused")
    await Promise.all([shared, shared, note])
    const target = await read()
    const labels = { target }
    const fields = { target, cached: true, reason: null }
    await gauge("active", { labels: ["target"] }).set(0, labels)
    await log.info("ready", fields)
    await note
    labels.target = fields.target = "changed"
    await shared
    await write(target)
  })()
  function simulateWith(target: string) {
    return simulate(run, { overrides: [mock(read, target), mock(write, undefined)] })
  }
  const pair = await Promise.all([simulateWith("first"), simulateWith("second")])
  for (const [result, target] of [[pair[0], "first"], [pair[1], "second"], [await simulateWith("again"), "again"]] as const) {
    assert.equal(result.status, "passed")
    assert.deepEqual(result.measurements.map(m => [m.name, m.value, m.labels]), [["started", 1, {}], ["active", 0, { target }]])
    assert.deepEqual(result.logs.map(l => [l.level, l.fields]), [["debug", {}], ["info", { target, cached: true, reason: null }]])
    assert.deepEqual(result.trace.map(row => row.name), ["job", "read", "write"])
    assert.deepEqual(result.trace[2].control, [result.calls(read)[0].id])
  }
  await assert.rejects(async () => await shared, /simulate/)
})

test("telemetry validates schemas, values and wire size before recording", async () => {
  for (const name of ["", "not a name", "x".repeat(65)]) assert.throws(() => counter(name), /name/)
  assert.throws(() => gauge("load", { labels: ["a", "a"] }), /distinct/)
  assert.throws(() => histogram("size", { labels: ["bad key"] }), /label/)
  assert.throws(() => counter("done", { description: "x".repeat(257) }), /description/)
  const g = gauge("size", { labels: ["target"] })
  const invalid = [
    counter("n").add(-1), histogram("ms").record(NaN), gauge("n").set(Infinity),
    g.set(1, {} as never), g.set(1, { target: "x", extra: "y" } as never),
    g.set(1, { target: "x".repeat(129) }), g.set(1, { target: 1 } as never),
    log.error(""), log.warn("x".repeat(2049)), log.info("bad", { n: Infinity }),
    log.debug("bad", { nested: {} } as never),
    log.info("oversized", { a: "界".repeat(1000), b: "界".repeat(1000), c: "界".repeat(1000) }),
  ]
  const result = await simulate(pipeline("invalid", async () => {
    for (const item of invalid) await assert.rejects(async () => await item, /Invalid|Expected|limit/)
    await log.error("recovered")
  })())
  assert.equal(result.status, "passed")
  assert.deepEqual(result.measurements, [])
  assert.deepEqual(result.logs.map(l => l.message), ["recovered"])
})

test("the series budget counts distinct label sets across instruments, not samples", async () => {
  const result = await simulate(pipeline("series", async () => {
    const hits = counter("hits", { labels: ["route", "method"] })
    for (let i = 0; i < 256; i++) await hits.inc({ method: "get", route: String(i) })
    await hits.add(2, { route: "0", method: "get" })
    await gauge("another").set(1)
  })())
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /series limit/)
  assert.equal(result.measurements.length, 257)
})

function verifyTypes() {
  const builds = counter("builds", { labels: ["target", "status"] })
  const done: PromiseLike<void> = builds.add(3, { target: "arm", status: "ok" })
  // @ts-expect-error a labeled counter requires labels
  builds.inc()
  // @ts-expect-error inference preserves every declared label
  builds.add(2, { target: "arm" })
  // @ts-expect-error label values are strings
  gauge("active", { labels: ["queue"] }).set(0, { queue: 1 })
  // @ts-expect-error an unlabeled metric cannot introduce labels at the call site
  histogram("ms").observe(1, { target: "arm" })
  // @ts-expect-error unknown label
  histogram("ms", { labels: ["task"] }).record(1, { task: "x", extra: "y" })
  // @ts-expect-error no implicit string-to-number conversion
  gauge("n").set("1")
  // @ts-expect-error fields are JSON scalars
  log.info("work", { value: () => 1 })
  return done
}
