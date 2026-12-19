import type { Identity } from "../catalog"

export const rules = [
  ["runs", "Runs"], ["logs", "Logs"], ["previews", "Previews"],
  ["revisions", "Revisions"], ["unusedArtifacts", "Unused artifacts"],
] as const

type Duration = typeof rules[number][0]
export type Settings = Partial<Record<Duration, string>> & { keepLast?: number }
export type Category = { name: string; bytes: number; reclaimable: number }
export type Pipeline = Identity & { runs: number; bytes: number }
export type StorageReport = {
  engine: "sqlite" | "postgres"; databaseBytes: number; walBytes: number; freeBytes: number
  categories: Category[]; pipelines: Pipeline[]; pins: number; pinnedRuns?: string[]; runs: number
  retention: Settings; notes?: string[]
}
export type Plan = {
  report: StorageReport
  summary: {
    runs: number; logs: number; previews: number; revisions: number; bundles: number
    applied: boolean; files?: Category[]; notes?: string[]
  }
}

const database = ["Run history", "Checkpoints", "Logs", "Previews", "Telemetry", "Revisions", "Automation"]
const colors: Record<string, string> = { Artifacts: "var(--green)", Cache: "var(--amber)", Temporary: "var(--bar)" }
const files = Object.keys(colors)

function group(categories: Category[], names: string[]) {
  const rows = categories.filter(c => names.includes(c.name)).sort((a, b) => b.bytes - a.bytes)
  return {
    rows, bytes: rows.reduce((sum, c) => sum + c.bytes, 0),
    reclaimable: rows.reduce((sum, c) => sum + c.reclaimable, 0),
  }
}

export function usage(report: StorageReport) {
  const postgres = report.engine === "postgres"
  const payload = group(report.categories, database)
  const store = group(postgres ? [] : report.categories, files)
  // Only disjoint files contribute to physical size. Reusable pages are
  // inside the database and payloads are another view of the same storage.
  const segments = [{ name: postgres ? "PostgreSQL database" : "SQLite database", bytes: report.databaseBytes, color: "var(--accent)" }]
  if (!postgres) segments.push({ name: "WAL file", bytes: report.walBytes, color: "var(--blue)" })
  for (const { name, bytes } of store.rows) segments.push({ name, bytes, color: colors[name] })
  const physical = segments.reduce((sum, item) => sum + item.bytes, 0)
  return { postgres, payload, store, segments, physical, runs: report.runs }
}

export function estimate({ report, summary }: Plan) {
  if (summary.applied !== false) throw new Error("The server did not confirm a dry run.")
  const { postgres, payload, store } = usage(report)
  // When the file rule is enabled, Summary repeats the scan's file rows.
  const candidates = !postgres && summary.files ? group(summary.files, files) : store
  const notes = [...new Set([...(report.notes || []), ...(summary.notes || [])])]
  return { postgres, payload, store: candidates, notes, pins: report.pins, summary }
}

export const pipelineName = (p: Pipeline) => [p.project, p.pipeline].filter(Boolean).join("/") || "Local runs"

export function rank(rows: Pipeline[], sort: string) {
  const byName = (a: Pipeline, b: Pipeline) => pipelineName(a).localeCompare(pipelineName(b))
  return [...rows].sort((a, b) => {
    if (sort === "name") return byName(a, b)
    if (sort === "runs") return b.runs - a.runs || b.bytes - a.bytes || byName(a, b)
    return (sort === "smallest" ? a.bytes - b.bytes : b.bytes - a.bytes) || byName(a, b)
  })
}

// Keep Go's duration parser authoritative. Only the integer needs conversion
// before submission; never coerce a fractional/negative count or send NaN.
export function settings(input: Record<string, string>, includeFiles: boolean): Settings {
  const policy: Settings = {}
  for (const [key] of rules) {
    if (key === "unusedArtifacts" && !includeFiles) continue
    const age = input[key]?.trim()
    if (age) policy[key] = age
  }
  const count = input.keepLast?.trim()
  if (count) {
    if (!/^\d+$/.test(count) || !Number.isSafeInteger(Number(count))) {
      throw new Error("Keep last must be a nonnegative whole number.")
    }
    policy.keepLast = Number(count)
  }
  return policy
}

// Never interpolate form values into shell text. policy.json is the complete
// --config document, whereas the planning API takes just its retention object.
export function dryRun(policy: Settings, postgres: boolean) {
  const target = postgres ? "--postgres" : "--db runs.db" + (policy.unusedArtifacts ? " --artifacts objects" : "")
  return {
    command: `nebula prune ${target} --config policy.json`,
    config: JSON.stringify({ retention: policy }, null, 2),
  }
}
