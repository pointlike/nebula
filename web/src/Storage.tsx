import { For, Show } from "solid-js"
import { Info, Clock3, HardDrive, Layers3, Pin, Workflow } from "@lucide/solid"
import type { Identity } from "./catalog"
import { DataTable, Report } from "./InsightUI"
import { size } from "./model"
import "./insights.css"
import "./storage.css"

type Category = { name: string; bytes: number; reclaimable: number }
type Retention = {
  runs?: string; logs?: string; previews?: string; revisions?: string; unusedArtifacts?: string; keepLast?: number
}
type Snapshot = {
  databaseBytes: number; walBytes: number; freeBytes: number
  categories: Category[]; pipelines: (Identity & { runs: number; bytes: number })[]
  pins: number; retention: Retention; notes?: string[]
}

function Bytes(p: { value: number }) {
  const exact = () => `${p.value.toLocaleString()} bytes`
  return <data value={p.value} title={exact()} aria-label={exact()}>{size(p.value)}</data>
}

function DiskUsage(p: { data: Snapshot }) {
  const { databaseBytes, walBytes, freeBytes } = p.data
  const scanned = new Date()
  // Only sum distinct files. Free pages are already in the database, and
  // logical payloads and shared objects can overlap other categories.
  const files = [
    { name: "Database file", bytes: databaseBytes, color: "var(--accent)", hint: `${size(freeBytes)} reusable inside the file` },
    { name: "WAL file", bytes: walBytes, color: "var(--blue)", hint: "Write-ahead log" },
  ]
  const store = (p.data.categories || []).filter(c => ["Artifacts", "Cache", "Temporary"].includes(c.name))
  if (store.length) files.push({
    name: "Artifact store", bytes: store.reduce((sum, c) => sum + c.bytes, 0), color: "var(--green)",
    hint: `${size(store.reduce((sum, c) => sum + c.reclaimable, 0))} reclaimable`,
  })
  const total = files.reduce((sum, file) => sum + file.bytes, 0)
  return <section class="sheet disk-usage">
    <div class="disk-heading">
      <h2><HardDrive /><Bytes value={total} /> on disk</h2>
      <p>{store.length ? "Database, WAL and artifact store" : "Database and WAL files"}</p>
      <p role="status">Last scan <time datetime={scanned.toISOString()}>{scanned.toLocaleString()}</time></p>
    </div>
    <div class="disk-bar" aria-hidden="true">
      <For each={files}>{file => <i style={{ background: file.color, flex: file.bytes }} />}</For>
    </div>
    <dl>
      <For each={files}>{file => <div>
        <dt><i style={{ background: file.color }} />{file.name}</dt>
        <dd><Bytes value={file.bytes} /></dd>
        <dd class="hint">{file.hint}</dd>
      </div>}</For>
    </dl>
  </section>
}

function RetentionSummary(p: { policy: Retention; pins: number }) {
  const r = p.policy
  const rules = [
    ["Runs", r.runs], ["Logs", r.logs], ["Previews", r.previews], ["Revisions", r.revisions],
    ["Unused artifacts", r.unusedArtifacts], ["Keep last", r.keepLast?.toLocaleString()],
  ]
  return <section>
    <h2><Clock3 />Retention</h2>
    <dl class="sheet storage-rules">
      <For each={rules}>{([name, value]) => <div>
        <dt>{name}</dt><dd>{value || <span class="hint">Not set</span>}</dd>
      </div>}</For>
      <div><dt><Pin />Pins</dt><dd>{p.pins.toLocaleString()}</dd></div>
    </dl>
  </section>
}

function Breakdown(p: { data: Snapshot }) {
  const categories = [...p.data.categories || []].sort((a,b) => b.bytes - a.bytes)
  const pipelines = [...p.data.pipelines || []].sort((a,b) => b.bytes - a.bytes)
  return <>
    <For each={p.data.notes}>{note => <p class="storage-note"><Info /> {note}</p>}</For>
    <DiskUsage data={p.data} />
    <div class="storage-grid">
      <section>
        <h2><Layers3 />Usage by category</h2>
        <DataTable label="Usage by category" columns={["Category", "Size", "Reclaimable"]} rows={categories}
          empty="No storage categories reported.">{row => <>
          <td>{row.name}</td>
          <td><Bytes value={row.bytes} /></td>
          <td><div class="storage-reclaim">
            <span aria-hidden="true"><i style={{ width: `${row.bytes ? 100 * row.reclaimable / row.bytes : 0}%` }} /></span>
            <Bytes value={row.reclaimable} />
          </div></td>
        </>}</DataTable>
        <p class="hint">Each bar shows the reclaimable share of that category. Database categories show logical payload.
          Removing records can free pages for reuse without shrinking the database file.</p>
      </section>
      <RetentionSummary policy={p.data.retention} pins={p.data.pins} />
    </div>
    <section>
      <h2><Workflow />Usage by pipeline</h2>
      <Show when={pipelines.length}>
        <p>{pipelines.length === 100 && "Top 100 pipelines by database payload. "}Artifact files are excluded.</p>
      </Show>
      <DataTable label="Usage by pipeline" rows={pipelines} columns={["Pipeline", "Runs", "DB payload"]}
        limit={10} empty="No runs recorded.">{row => <>
        <td>{[row.project, row.pipeline].filter(Boolean).join("/") || "Local runs"}</td>
        <td>{row.runs.toLocaleString()}</td>
        <td><Bytes value={row.bytes} /></td>
      </>}</DataTable>
    </section>
  </>
}

export default function Storage() {
  return <div class="catalog scroll"><div class="catalog-body insights storage">
    <Report<Snapshot> url={() => "/api/storage"} loadingText="Scanning storage…" tools={<h1>Storage</h1>}>
      {data => <Breakdown data={data} />}
    </Report>
  </div></div>
}
