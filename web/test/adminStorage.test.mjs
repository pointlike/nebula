import assert from "node:assert/strict"
import test from "node:test"
import { dryRun, estimate, pipelineName, rank, settings, usage } from "../src/admin/storage.ts"

const files = [
  { name: "Artifacts", bytes: 530, reclaimable: 20 },
  { name: "Cache", bytes: 30, reclaimable: 10 },
  { name: "Temporary", bytes: 5, reclaimable: 5 },
]
const payload = [
  { name: "Run history", bytes: 150, reclaimable: 30 },
  { name: "Logs", bytes: 450, reclaimable: 170 },
  { name: "Automation", bytes: 20, reclaimable: 0 },
]
const report = {
  engine: "sqlite", databaseBytes: 1200, freeBytes: 250, walBytes: 150, pins: 4, runs: 655,
  categories: [...payload, ...files], retention: { runs: "30d" },
  pipelines: Array.from({ length: 100 }, (_, i) => ({ project: "build", pipeline: `p${i}`, runs: 5, bytes: 6 })),
}

test("physical file sizes exclude reusable pages and logical payload; total runs exceed the top 100", () => {
  const view = usage(report)
  assert.equal(view.physical, 1200 + 150 + 565)
  assert.equal(view.payload.bytes, 620)
  assert.equal(view.payload.reclaimable, 200)
  assert.equal(view.store.reclaimable, 35)
  assert.equal(view.runs, 655)
})

test("database engine determines measurement scope even without explanatory notes", () => {
  const pg = usage({ ...report, engine: "postgres", categories: payload })
  assert.equal(pg.physical, report.databaseBytes)
  assert.equal(pg.segments.length, 1)
  assert.equal(pg.store.rows.length, 0)
  const sqlite = usage({ ...report, walBytes: 0, freeBytes: 0, categories: payload, notes: ["No PostgreSQL objects."] })
  assert.equal(sqlite.segments.length, 2)
  assert.equal(sqlite.store.rows.length, 0)
})

test("the plan counts repeated file estimates and limitations once, separate from database bytes", () => {
  const summary = { runs: 5, logs: 27, previews: 7, revisions: 3, bundles: 1, applied: false, files, notes: ["Deferred"] }
  const plan = estimate({ report: { ...report, notes: ["Deferred"] }, summary })
  assert.equal(plan.payload.reclaimable, 200)
  assert.equal(plan.store.reclaimable, 35)
  assert.deepEqual(plan.notes, ["Deferred"])
  assert.equal(plan.pins, 4)
  assert.throws(() => estimate({ report, summary: { ...summary, applied: true } }), /dry run/)
})

test("category previews keep measured zeroes distinct from excluded store files", () => {
  const measured = files.map(row => ({ ...row, reclaimable: 0 }))
  const scan = { ...report, categories: [...payload, ...measured] }
  const summary = { runs: 1, logs: 2, previews: 3, revisions: 0, bundles: 0, applied: false }
  const preview = estimate({ report: scan, summary })
  assert.deepEqual(preview.store.rows, measured)
  assert.equal(preview.store.reclaimable, 0)
  assert.deepEqual(preview.payload.rows.map(row => row.name), ["Logs", "Run history", "Automation"])
  const pg = estimate({ report: { ...scan, engine: "postgres" }, summary: { ...summary, files } })
  assert.deepEqual(pg.store.rows, [])
  assert.equal(pg.payload.reclaimable, preview.payload.reclaimable)
})

test("only policy fields reach the plan; unsupported and blank rules stay disabled", () => {
  const input = {
    runs: " 45d ", logs: " ", previews: "1h20m", revisions: "5d", unusedArtifacts: "7d",
    keepLast: "0", apply: "true", db: "override",
  }
  const policy = settings(input, false)
  assert.deepEqual(policy, { runs: "45d", previews: "1h20m", revisions: "5d", keepLast: 0 })
  for (const keepLast of ["-1", "3.5", "1e2", "9007199254740993"]) {
    assert.throws(() => settings({ ...input, keepLast }, true), /Keep last/)
  }
  const pg = dryRun(policy, usage({ ...report, engine: "postgres" }).postgres)
  assert.equal(pg.command, "nebula prune --postgres --config policy.json")
  assert.deepEqual(JSON.parse(pg.config), { retention: policy })
  const local = dryRun(settings(input, true), false)
  assert.equal(local.command, "nebula prune --db runs.db --artifacts objects --config policy.json")
  assert.deepEqual(JSON.parse(local.config), { retention: { ...policy, unusedArtifacts: "7d" } })
  assert.equal(dryRun(policy, false).command, "nebula prune --db runs.db --config policy.json")
})

test("ranking keeps local runs, breaks size ties by project and leaves the scan intact", () => {
  const local = { project: "", pipeline: "", runs: 15, bytes: 50 }
  const a = { project: "a", pipeline: "build", runs: 5, bytes: 85 }
  const b = { project: "b", pipeline: "build", runs: 7, bytes: 85 }
  const rows = Object.freeze([b, local, a])
  assert.deepEqual(rank(rows, "bytes").map(pipelineName), ["a/build", "b/build", "Local runs"])
  assert.deepEqual(rank(rows, "smallest"), [local, a, b])
  assert.deepEqual(rank([b, a], "name"), [a, b])
  assert.deepEqual(rank(rows, "runs"), [local, b, a])
})
