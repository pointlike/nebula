import { createMemo, createSignal, For, Match, onCleanup, onSettled, Show, Switch } from "solid-js"
import {
  Activity, Archive, ArrowRight, ArrowUpRight, Boxes, ChevronRight, Clock3, Database, Eye, FileClock,
  FlaskConical, GitBranch, HardDrive, History, Info, Layers3, Pin, RotateCcw, ScrollText,
  ShieldCheck, Terminal, Workflow, Zap,
} from "@lucide/solid"
import { AdminTable, tableFilter } from "./AdminUI"
import { AdminInspector, AdminPage } from "./admin/Layout"
import {
  dryRun, estimate, pipelineName, rank, rules, settings, usage,
  type Category, type Pipeline, type Plan, type Settings, type StorageReport,
} from "./admin/storage"
import { href, post } from "./catalog"
import { Meter } from "./cluster/ui"
import { createRunRequest, Refresh, RequestStatus } from "./insights/runRequest"
import { CopyButton, runHref, size } from "./model"
import "./storage.css"

type Scan = ReturnType<typeof usage> & { report: StorageReport; scanned: Date }
const cleanup = "#@storage?view=cleanup"
const categories = "#@storage?view=categories"
const pins = "#@storage?view=pins"
const pipelines = "#@storage?view=pipelines"
const inspect = (name: string) => `#@storage?${new URLSearchParams({ inspect: name })}`
const protection = "A pin protects the entire run tree, including logs and previews. Active, waiting, recoverable and indeterminate runs are also protected."
const reuse = "Removing records can free pages for reuse without shrinking the database."

function Bytes(p: { value: number }) {
  const exact = () => `${p.value.toLocaleString()} bytes`
  return <data value={p.value} title={exact()} aria-label={exact()}>{size(p.value)}</data>
}

function Notes(p: { notes?: string[] }) {
  return <For each={p.notes}>{note => <p class="st-note"><Info aria-hidden="true" />{note}</p>}</For>
}

function Physical(p: { scan: Scan }) {
  const s = p.scan
  return <section class="st-physical">
    <div class="st-heading">
      <h2><HardDrive />Physical storage</h2>
      <strong><Bytes value={s.physical} /></strong>
    </div>
    <div class="st-bar" aria-hidden="true">
      <For each={s.segments}>{item => <i style={{ "--fill": item.color, flex: item.bytes }} />}</For>
    </div>
    <div class="st-legend">
      <For each={s.segments}>{item => <span title={item.name === "WAL file" ? "Write-ahead log" : undefined}>
        <i style={{ "--fill": item.color }} />{item.name}<strong><Bytes value={item.bytes} /></strong>
      </span>}</For>
    </div>
    <div class="st-meta">
      <p>
        <a href={pipelines}>{s.runs.toLocaleString()} recorded {s.runs === 1 ? "run" : "runs"}</a>
        <Show when={!s.postgres}> · <Bytes value={s.report.freeBytes} /> reusable inside SQLite</Show>
        <Show when={s.store.rows.length}> · <a href={inspect("Artifact store")}><Bytes value={s.store.reclaimable} /> in reclaimable files</a></Show>
      </p>
      <span role="status">Last scan <time datetime={s.scanned.toISOString()}>{s.scanned.toLocaleString()}</time></span>
    </div>
  </section>
}

const descriptions: Record<string, { icon: typeof Database; detail: string; rules: (keyof Settings)[] }> = {
  "Database payload": {
    icon: Database, detail: "Logical data across all database categories. This excludes indexes and row overhead. Shared data such as bundles is outside the pipeline ranking.",
    rules: ["runs", "logs", "previews", "revisions"],
  },
  "Run history": {
    icon: History, detail: "Events, parameters, signals, progress, launch failures and queued work. Retiring a run removes its history, logs, previews and analytics together. Its ID stays reserved.",
    rules: ["runs"],
  },
  Checkpoints: {
    icon: Boxes, detail: "Private values and pending child outcomes used for replay. Checkpoints stay with their runs until the whole tree can be retired.",
    rules: ["runs"],
  },
  Logs: {
    icon: ScrollText, detail: "Stored log batches. They can expire before their run or be removed with it. Keeping the last runs does not keep their logs.",
    rules: ["logs", "runs"],
  },
  Previews: {
    icon: Eye, detail: "Saved value previews can expire independently of run history. The private checkpoints needed for replay stay with the run.",
    rules: ["previews", "runs"],
  },
  Telemetry: {
    icon: Activity, detail: "Execution statistics and shared system samples. Only statistics attached to retiring runs count toward this estimate.",
    rules: ["runs"],
  },
  Revisions: {
    icon: GitBranch, detail: "Published code and metadata. Current revisions and those referenced by runs, trigger pins or pending and replayable deliveries stay available. Bundles are eligible only after their last reference is removed.",
    rules: ["revisions"],
  },
  Automation: {
    icon: Zap, detail: "Trigger programs, configuration, delivery payloads and source events. Delivery history has its own retention setting outside these cleanup rules.",
    rules: [],
  },
  "Artifact store": {
    icon: HardDrive, detail: "Local archives, cache entries and temporary files. Collection requires a dedicated, Nebula-owned store. A busy store, outstanding submissions or new references can defer collection.",
    rules: ["unusedArtifacts"],
  },
  Artifacts: {
    icon: Archive, detail: "Shared archives are counted once. Only unreferenced archives older than the cutoff are eligible. References outside Nebula do not protect files.",
    rules: ["unusedArtifacts"],
  },
  Cache: {
    icon: Layers3, detail: "Cached results older than the cutoff are candidates for removal. Fresh cache entries protect their referenced outputs.",
    rules: ["unusedArtifacts"],
  },
  Temporary: {
    icon: FileClock, detail: "Recognized temporary files and workspaces are eligible based on their modification time. Unrecognized files are left alone.",
    rules: ["unusedArtifacts"],
  },
}

function CategoryRows(p: { label: string; rows: Category[]; policy: Settings; selected?: string }) {
  return <Show when={p.rows.length}>
    <div class="st-categories">
      <div class="st-head"><span>{p.label}</span><span>Retention</span><span>Size</span><span>Reclaimable</span></div>
      <For each={p.rows}>{row => {
        const { icon: Icon, rules } = descriptions[row.name]
        const withRun = rules.length > 1 && p.policy.runs
        const age = rules.length ? p.policy[rules[0]] || (withRun ? "With run" : "Off") : "—"
        return <div class="st-row">
          <Show when={p.selected !== undefined} fallback={<strong>{row.name}</strong>}>
            <a href={inspect(row.name)} aria-current={p.selected === row.name ? "true" : undefined}
              aria-label={`${row.name}: retention ${age}, ${size(row.bytes)}, ${size(row.reclaimable)} reclaimable`}>
              <Icon />{row.name}<ChevronRight />
            </a>
          </Show>
          <span data-label="Retention">{age}</span>
          <span data-label="Size"><Bytes value={row.bytes} /></span>
          <span class="st-share" data-label="Reclaimable"><Meter used={row.reclaimable} total={row.bytes} tone="green" />
            <Bytes value={row.reclaimable} /></span>
        </div>
      }}</For>
    </div>
  </Show>
}

function Categories(p: { data: Pick<Scan, "payload" | "store">; policy: Settings; selected?: string }) {
  return <div class="st-groups">
    <CategoryRows label="Database payload" rows={p.data.payload.rows} policy={p.policy} selected={p.selected} />
    <CategoryRows label="Store files" rows={p.data.store.rows} policy={p.policy} selected={p.selected} />
  </div>
}

function RuleList(p: { policy: Settings; keys?: (keyof Settings)[] }) {
  return <dl class="st-list">
    <For each={rules.filter(([key]) => !p.keys || p.keys.includes(key))}>{([key, name]) =>
      <div><dt>{name}</dt><dd>{p.policy[key] || <span class="hint">Off</span>}</dd></div>
    }</For>
    <Show when={!p.keys || p.keys.includes("runs")}>
      <div><dt>Keep last per pipeline</dt><dd>{(p.policy.keepLast || 0).toLocaleString()}</dd></div>
    </Show>
  </dl>
}

function pipelineLink(row: Pipeline, coordinator: boolean) {
  if (!row.project || !row.pipeline) return "#@runs"
  if (coordinator) return href(row)
  return `#@insights?${new URLSearchParams({ project: row.project, pipeline: row.pipeline })}`
}

function ByCategory(p: { scan: Scan; selected: string }) {
  const { payload, store, report: { retention } } = p.scan
  const enabled = rules.some(([key]) => retention[key])
  return <>
    <div class="st-totals">
      <For each={[{ name: "Database payload", group: payload }, { name: "Artifact store", group: store }]}>{item =>
        <a href={inspect(item.name)} aria-current={p.selected === item.name ? "true" : undefined}>
          {item.name}
          <Show when={item.group.rows.length} fallback="Not measured">
            <strong><Bytes value={item.group.bytes} /></strong>
            <span>(<Bytes value={item.group.reclaimable} /> reclaimable)</span>
          </Show>
          <ChevronRight />
        </a>
      }</For>
    </div>
    <Categories data={p.scan} policy={retention} selected={p.selected} />
    <Show when={!payload.rows.length && !store.rows.length}><p>No storage categories reported.</p></Show>
    <p class="st-foot">Bars show each category’s reclaimable share. {reuse}</p>
    <details class="st-policy">
      <summary>Retention policy · {enabled ? "Configured" : "Off"} · Keep last {(retention.keepLast || 0).toLocaleString()} per pipeline</summary>
      <RuleList policy={retention} />
      <p class="hint">Keep last protects recent completed runs. Logs and previews can still expire separately, or with a retiring run.</p>
    </details>
  </>
}

function PinList(p: { report: StorageReport; compact?: boolean }) {
  const ids = p.report.pinnedRuns || []
  return <div class="ad-list st-pins">
    <Show when={p.report.pins > ids.length}>
      <p class="hint">{ids.length ? `Showing the first ${ids.length} pinned run IDs in this scan.` : "This scan did not include pinned run IDs."}</p>
    </Show>
    <Show when={ids.length || !p.report.pins}>
      <AdminTable compact={p.compact} label="Pinned runs" unit="pinned run" columns={["Run ID"]} rows={ids} searchText={id => id} empty="No pinned runs.">
        {id => <td><a class="ad-open" href={runHref(id)}><Pin /><code>{id}</code><ArrowUpRight /></a></td>}
      </AdminTable>
    </Show>
  </div>
}

function Ranking(p: { report: StorageReport; coordinator: boolean }) {
  const filter = tableFilter()
  const [sort, change] = createSignal("bytes")
  const rows = p.report.pipelines
  const ranked = createMemo(() => rank(rows, sort()))
  const max = rows.reduce((n, r) => Math.max(n, r.bytes), 0)
  return <section class="ad-list st-ranking">
    <AdminTable label="Pipelines" unit="pipeline" rows={ranked()} columns={["Pipeline", "Runs", "DB payload"]}
      filter={filter} searchText={pipelineName} empty="No runs recorded." placeholder="Search projects or pipelines…"
      tools={<select aria-label="Sort pipelines" value={sort()} onChange={e => { change(e.currentTarget.value); filter.move(0) }}>
        <option value="bytes">Largest payload</option>
        <option value="smallest">Smallest payload</option>
        <option value="runs">Most runs</option>
        <option value="name">Name A–Z</option>
      </select>}>{row => <>
        <td><a class="ad-open" title={`${row.bytes.toLocaleString()} bytes`} href={pipelineLink(row, p.coordinator)}><Workflow />{pipelineName(row)}</a></td>
        <td data-label="Runs">{row.runs.toLocaleString()}</td>
        <td data-label="DB payload"><div class="st-share">
          <Meter used={row.bytes} total={max} /><Bytes value={row.bytes} /><ArrowUpRight />
        </div></td>
      </>}</AdminTable>
    <p class="st-foot">{rows.length === 100 && "Top 100 groups by database payload. "}
      Bars compare run payload with the largest pipeline. Shared database records and artifact files are excluded.</p>
  </section>
}

function Details(p: { scan: Scan; name: string; coordinator: boolean; simulator: string }) {
  const { report, payload, store } = p.scan
  const name = p.name
  const category = name === "Database payload" ? payload : name === "Artifact store" ? store
    : report.categories.find(c => c.name === name)
  const info = descriptions[name]
  const file = info?.rules.includes("unusedArtifacts")
  return <div class="st-details">
    <Show when={category && info} fallback={<>
      <strong>{report.pins.toLocaleString()} pinned</strong>
      <p>{protection}</p>
      <p>Keep last applies to the newest completed root runs per pipeline. Local runs form one group. Only a pin also protects logs and previews from their own age limits.</p>
      <Show when={report.pinnedRuns?.length}>
        <h2><Pin />Pinned run IDs</h2>
        <PinList report={report} compact />
      </Show>
    </>}>
      <strong>{file ? "Store files" : "Logical payload"}</strong>
      <p>{info.detail}</p>
      <Show when={(!file || store.rows.length > 0) && category} fallback={<p>Artifact files were excluded from this scan.</p>}>
        {c => <>
          <dl class="st-list">
            <div><dt>Size</dt><dd><Bytes value={c().bytes} /></dd></div>
            <div><dt>Reclaimable</dt><dd><Bytes value={c().reclaimable} /></dd></div>
            <div><dt>Would remain</dt><dd><Bytes value={Math.max(0, c().bytes - c().reclaimable)} /></dd></div>
          </dl>
          <Meter used={c().reclaimable} total={c().bytes} tone="green" />
          <p class="hint">{file ? "File age starts at last modification." : reuse}</p>
        </>}
      </Show>
      <Show when={info.rules.length}>
        <h2><Clock3 />Current rules</h2>
        <RuleList policy={report.retention} keys={info.rules} />
      </Show>
      <Show when={info.rules.includes("runs")}><p>{protection}</p></Show>
    </Show>
    <div class="st-links">
      <a class="launch-link" href={p.simulator}>Simulate cleanup <ArrowRight /></a>
      <Switch fallback={<a class="link" href="#@runs">View runs <ArrowUpRight /></a>}>
        <Match when={name === "Database payload"}><a class="link" href={pipelines}>Usage by pipeline <ArrowUpRight /></a></Match>
        <Match when={name === "Telemetry"}><a class="link" href="#@insights/system">System insights <ArrowUpRight /></a></Match>
        <Match when={p.coordinator && name === "Revisions"}><a class="link" href="#@pipelines">Pipelines <ArrowUpRight /></a></Match>
        <Match when={p.coordinator && name === "Automation"}><a class="link" href="#@triggers">Triggers <ArrowUpRight /></a></Match>
      </Switch>
    </div>
  </div>
}

function Command(p: { policy: Settings; postgres: boolean }) {
  const { config, command } = dryRun(p.policy, p.postgres)
  return <section class="st-cli">
    <h2><Terminal />Repeat this dry run</h2>
    <p>Save the configuration as <code>policy.json</code>. {p.postgres
      ? "Stop all coordinators and set NEBULA_POSTGRES_URL for offline PostgreSQL maintenance."
      : `Replace runs.db${p.policy.unusedArtifacts ? " and objects" : ""} with your local ${p.policy.unusedArtifacts ? "paths" : "database path"}.`}</p>
    <div class="command"><pre>{config}</pre><CopyButton what="policy JSON" value={config} /></div>
    <div class="command"><code>{command}</code><CopyButton what="dry-run command" value={command} /></div>
    <p class="hint">The CLI previews by default. Candidates depend on the time and data at the next scan.</p>
  </section>
}

function Result(p: { plan: ReturnType<typeof estimate>; policy: Settings }) {
  const { payload, store, postgres, summary, pins, notes } = p.plan
  let summaryRow!: HTMLDListElement
  onSettled(() => summaryRow.scrollIntoView({ block: "nearest" }))
  return <>
    <p role="status">Dry run complete. Nothing changed. Pinned runs protected: {pins.toLocaleString()}.</p>
    <dl class="st-facts" ref={summaryRow}>
      <div><dt>Runs to retire</dt><dd>{summary.runs.toLocaleString()}</dd></div>
      <div><dt>Reclaimable DB payload</dt><dd><Bytes value={payload.reclaimable} /></dd></div>
      <div><dt>Reclaimable files</dt><dd>{store.rows.length ? <Bytes value={store.reclaimable} /> : "Not measured"}</dd></div>
    </dl>
    <p>Eligible for removal: {summary.logs.toLocaleString()} log {summary.logs === 1 ? "batch" : "batches"},{" "}
      {summary.previews.toLocaleString()} {summary.previews === 1 ? "preview" : "previews"},{" "}
      {summary.revisions.toLocaleString()} {summary.revisions === 1 ? "revision" : "revisions"} and{" "}
      {summary.bundles.toLocaleString()} {summary.bundles === 1 ? "bundle" : "bundles"}.</p>
    <Notes notes={notes} />
    <Categories data={p.plan} policy={p.policy} />
    <p class="hint">{reuse} Log and preview counts include those removed with runs.
      Files and revisions released by this pass can only be collected on a later pass.</p>
    <Command postgres={postgres} policy={p.policy} />
  </>
}

function Cleanup(p: { scan: Scan }) {
  const { report, store, postgres } = p.scan
  const includeFiles = store.rows.length > 0
  const initial: Record<string, string> = { ...report.retention, keepLast: String(report.retention.keepLast ?? 0) }
  const [draft, setDraft] = createSignal(initial)
  const [result, setResult] = createSignal<{ plan: ReturnType<typeof estimate>; policy: Settings }>()
  const [error, fail] = createSignal("")
  const [busy, setBusy] = createSignal(false)
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  function edit(next: Record<string, string>) {
    setDraft(next)
    fail("")
    setResult(undefined)
  }
  async function simulate(e: SubmitEvent) {
    e.preventDefault()
    if (busy()) return
    setBusy(true)
    fail("")
    setResult(undefined)
    try {
      const policy = settings(draft(), includeFiles)
      if (!rules.some(([key]) => policy[key])) throw new Error("Enter at least one retention age to preview cleanup.")
      const plan = await post<Plan>("/api/storage/plan", policy, controller.signal)
      if (!controller.signal.aborted) setResult({ plan: estimate(plan), policy })
    } catch (e) {
      if (!controller.signal.aborted) fail((e as Error).message)
    } finally {
      if (!controller.signal.aborted) setBusy(false)
    }
  }
  return <div class="st-cleanup">
    <form onSubmit={simulate}>
      <h2><Clock3 />Retention rules</h2>
      <p>Start with the current policy. Enter whole days (30d) or a duration of at least 1s (36h, 15m). Leave an age blank to turn its rule off.</p>
      <fieldset disabled={busy()} aria-label="Cleanup rules">
        <For each={rules}>{([key, name]) => {
          const disabled = key === "unusedArtifacts" && !includeFiles
          return <label>{name}
            <input name={key} autocomplete="off" spellcheck={false} disabled={disabled}
              placeholder={disabled ? "Unavailable" : "Off"} value={disabled ? "" : draft()[key] || ""}
              onInput={e => edit({ ...draft(), [key]: e.currentTarget.value })} />
          </label>
        }}</For>
        <label>Keep last
          <input name="keepLast" inputmode="numeric" placeholder="0" autocomplete="off" value={draft().keepLast}
            onInput={e => edit({ ...draft(), keepLast: e.currentTarget.value })} />
        </label>
      </fieldset>
      <Show when={!includeFiles}>
        <p class="hint">{postgres ? "Shared artifacts require offline PostgreSQL maintenance with --s3-config."
          : "Unused artifacts are unavailable without a scanned artifact store."}</p>
      </Show>
      <p class="hint">Run, log and preview ages start at completion. Keep last preserves the newest completed root runs per pipeline. Their logs and previews can still expire.</p>
      <div class="st-actions">
        <button class="primary" type="submit" disabled={busy()}><FlaskConical />{busy() ? "Previewing…" : "Preview cleanup"}</button>
        <button type="button" disabled={busy()} onClick={() => edit(initial)}><RotateCcw />Reset to current</button>
      </div>
      <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
    </form>
    <section class="st-result">
      <h2><ShieldCheck />Cleanup preview</h2>
      <Show when={result()} keyed fallback={<>
        <p>Dry run only. Nothing will be deleted or saved. Pinned runs: {report.pins.toLocaleString()}. {protection}</p>
        <p role="status">{busy() ? "Checking eligible records and files…" : "Preview the rules to see eligible records and files."}</p>
        <p class="hint">Retiring a run includes all of its logs, previews, checkpoints and execution statistics.</p>
        <Notes notes={report.notes} />
      </>}>{result => <Result {...result} />}</Show>
    </section>
  </div>
}

export default function Storage(p: { hash: string; coordinator: boolean }) {
  const request = createRunRequest<StorageReport>(() => "/api/storage")
  const scan = createMemo(() => {
    const report = request.data
    return report && { ...usage(report), report, scanned: new Date() }
  })
  const params = createMemo(() => new URLSearchParams(p.hash.split("?", 2)[1]))
  const view = createMemo(() => {
    const key = params().get("view")
    if (key === "cleanup" || key === "categories" || key === "pins") return key
    // Existing inspection links predate the category and pinned run tabs.
    const name = params().get("inspect")
    return !name ? "pipelines" : name === "Pinned runs" ? "pins" : "categories"
  })
  const selected = createMemo(() => {
    const name = params().get("inspect"), s = scan()
    if (!name || view() === "cleanup" || !s) return ""
    if (["Pinned runs", "Database payload", "Artifact store"].includes(name)) return name
    return s.payload.rows.some(row => row.name === name) || s.store.rows.some(row => row.name === name) ? name : ""
  })
  const tabHref = (tab: string | null) => tab === "pins" ? pins : tab === "categories" ? categories : pipelines
  const simulator = () => view() === "pipelines" ? cleanup : `${cleanup}&from=${view()}`
  return <AdminPage title="Storage" actions={
    <Show when={view() !== "cleanup"} fallback={
      <a class="launch-link header-action" href={tabHref(params().get("from"))} title="Back to usage" aria-label="Back to usage">
        <Database /><span>Back to usage</span>
      </a>
    }>
      <Refresh request={request} />
      <a class="primary header-action" href={simulator()} title="Simulate cleanup" aria-label="Simulate cleanup">
        <FlaskConical /><span>Simulate cleanup</span>
      </a>
    </Show>
  } inspector={
    <AdminInspector open={selected()} title={selected()} icon={descriptions[selected()]?.icon ?? Pin}
      close={() => location.replace(tabHref(view()))}>
      <Show when={scan()} keyed>{s => <Details scan={s} name={selected()} coordinator={p.coordinator} simulator={simulator()} />}</Show>
    </AdminInspector>
  }>
    <RequestStatus request={request} loading="Scanning storage…" />
    <Show when={scan()} keyed>{s =>
      <Show when={view() !== "cleanup"} fallback={<Cleanup scan={s} />}>
        <Physical scan={s} />
        <Notes notes={s.report.notes} />
        <nav class="subnav st-tabs" aria-label="Storage usage">
          <a href={pipelines} aria-current={view() === "pipelines" ? "page" : undefined}>By pipeline</a>
          <a href={categories} aria-current={view() === "categories" ? "page" : undefined}>By category</a>
          <a href={pins} aria-current={view() === "pins" ? "page" : undefined}>Pinned runs · {s.report.pins.toLocaleString()}</a>
        </nav>
        <Switch fallback={<Ranking report={s.report} coordinator={p.coordinator} />}>
          <Match when={view() === "categories"}><ByCategory scan={s} selected={selected()} /></Match>
          <Match when={view() === "pins"}>
            <PinList report={s.report} />
            <p class="st-foot">{protection} <a class="link" href={inspect("Pinned runs")}>Pin details <ArrowRight /></a></p>
          </Match>
        </Switch>
      </Show>
    }</Show>
  </AdminPage>
}
