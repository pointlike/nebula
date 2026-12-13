import type { JSX } from "@solidjs/web"
import { createMemo, createSignal, For, onSettled, Show, createStore, reconcile } from "solid-js"
import { Activity, ArrowDown, Layers3, ListOrdered, Network, Workflow } from "@lucide/solid"
import { dateTime, duration, label, measured, request, type Resources, size, time, type Usage, UsageDisclosure } from "./model"
import { post, priorities } from "./catalog"
import "./cluster.css"
import FleetPanel from "./FleetPanel"
import type { AgentState } from "./fleet"

type Queue = { name: string; weight: number; paused?: boolean; activeRuns: number; running: number; waiting: number }
type Live = { id: string; queue: string; priority: string; status: string; group?: string }
type Work = {
  run: string; invocation: number; attempt: number; handler: string; state: string
  agent?: string; reason?: string; since: number; blocked?: Record<string, string>
  priority: string; effectivePriority: string; preemptible?: boolean; preemptions?: number
  options: { resources: Resources; preferredCPUMillis?: number; concurrency?: { group?: string } }
}
type Sample = { run: string; invocation: number; attempt: number; agent: string; at: number; usage: Usage }
type Infrastructure = {
  database: "postgres" | "sqlite"; databaseMicros: number; storage: "s3" | "local" | "none"
  leader: string; epoch: number; expires?: number; recovering: number
  replicas?: { id: string; lastSeen: number }[]
  history?: { leader: string; epoch: number; at: number }[]
  transfers: { uploaded: number; downloaded: number; failures: number }
}
type State = {
  agents: AgentState[]; queues: Queue[]; runs: Live[]; waiting: Work[]; active: Work[]; total?: number; usage?: Sample[]
  infrastructure?: Infrastructure
}
const attemptKey = (w: Work | Sample) => JSON.stringify([w.run, w.invocation, w.attempt, w.agent])
const cores = (r?: Resources) => (r?.cpuMillis || 0) / 1000
const link = (id: string) => `#${encodeURIComponent(id)}`

function Records(p: { title: string; count?: number; children: JSX.Element }) {
  const [open, setOpen] = createSignal(false)
  return <details onToggle={e => setOpen(e.currentTarget.open)}>
    <summary>{p.title} <Show when={p.count != null}><small>{p.count}</small></Show></summary>
    <Show when={open()}><ul>{p.children}</ul></Show>
  </details>
}

function Overview(p: { data: State }) {
  const paused = createMemo(() => p.data.queues.filter(q => q.paused).length)
  const draining = createMemo(() => p.data.agents.reduce((n, a) => a.draining ? n + 1 : n, 0))
  // Queue totals cover all attempts, even when the waiting list is truncated.
  const backlog = createMemo(() => {
    let largest: Queue | undefined
    for (const q of p.data.queues) if (q.waiting > (largest?.waiting ?? 0)) largest = q
    return largest
  })
  function jump(id: string) {
    const heading = document.getElementById(id)
    heading?.focus({ preventScroll: true })
    heading?.scrollIntoView({ block: "start" })
  }
  return <div class="sheet cluster-overview">
    <button onClick={() => jump("agents-title")}>
      <span>Registered agents <ArrowDown /></span>
      <strong class={draining() === p.data.agents.length ? "problem" : ""}>{p.data.agents.length}</strong>
      <span>{p.data.agents.length - draining()} accepting · {draining()} draining</span>
    </button>
    <button onClick={() => jump("queues-title")}>
      <span>Queues <ArrowDown /></span>
      <strong>{p.data.queues.length}</strong>
      <span class={paused() ? "attention" : ""}>{paused()} paused</span>
    </button>
    <button onClick={() => jump("runs-title")}>
      <span>Active runs <ArrowDown /></span>
      <strong>{p.data.runs.length}</strong>
      <span>{p.data.active.length} active {p.data.active.length === 1 ? "attempt" : "attempts"}
        <Show when={p.data.infrastructure}>{infra =>
          <> · <span class={infra().recovering ? "attention" : ""}>{infra().recovering}&nbsp;recovering</span></>
        }</Show>
      </span>
    </button>
    <button onClick={() => jump("execution-title")}>
      <span>Queued attempts <ArrowDown /></span>
      <strong>{p.data.total ?? 0}</strong>
      <span><Show when={backlog()} fallback="No waiting attempts">
        {q => <>Largest backlog: {q().name} ({q().waiting}){q().paused && " · Paused"}</>}
      </Show></span>
    </button>
  </div>
}

function InfrastructurePanel(p: { data: Infrastructure }) {
  const traffic = () => p.data.storage !== "none" && p.data.transfers
  return <section aria-labelledby="infra-title">
    <h2 id="infra-title"><Network aria-hidden="true" /> Infrastructure</h2>
    <div class="sheet infra-panel">
      <dl>
        <div>
          <dt>Leader</dt>
          <dd aria-live="polite">
            <strong class={!p.data.leader ? "problem" : ""}>{p.data.leader || (p.data.epoch ? "No leader" : "Unavailable")}</strong>
            <Show when={p.data.epoch}><small class="epoch">Epoch {p.data.epoch}</small></Show>
          </dd>
          <Show when={p.data.expires}>{at => <dd>Lease expiry {dateTime(at())}</dd>}</Show>
        </div>
        <div>
          <dt>Database</dt>
          <dd><strong>{p.data.database === "postgres" ? "PostgreSQL" : "SQLite"}</strong></dd>
          <Show when={p.data.database === "postgres"}>
            <dd>Renewal latency {duration(p.data.databaseMicros)}</dd>
          </Show>
        </div>
        <div>
          <dt>Archive{traffic() && (p.data.database === "postgres" ? " · since leadership" : " · since startup")}</dt>
          <dd>
            <strong>{{ s3: "S3", local: "Local", none: "Not configured" }[p.data.storage]}</strong>
            <Show when={traffic()}>{t =>
              <small role="status" class={t().failures ? "problem" : "healthy"}>
                {t().failures} transfer {t().failures === 1 ? "failure" : "failures"}
              </small>
            }</Show>
          </dd>
          <Show when={traffic()}>{t =>
            <dd><span>{size(t().uploaded)} uploaded</span><span>{size(t().downloaded)} downloaded</span></dd>
          }</Show>
        </div>
      </dl>
      <Show when={p.data.database === "postgres" || p.data.replicas?.length || p.data.history?.length}>
        <div class="infra-records">
          <Records title="Replicas" count={p.data.replicas?.length ?? 0}>
            <For each={p.data.replicas} fallback={<li>No replicas reported</li>}>{r => <li>
              <strong>{r.id} <Show when={r.id === p.data.leader}><small class="epoch">Leader</small></Show></strong>
              <span>Last seen {r.lastSeen ? dateTime(r.lastSeen) : "—"}</span>
            </li>}</For>
          </Records>
          <Records title="Failover history" count={p.data.history?.length ?? 0}>
            <For keyed={false} each={p.data.history} fallback={<li>No leadership history reported</li>}>{entry => <li>
              <strong>Epoch {entry().epoch} · {entry().leader}</strong>
              <span>{entry().at ? dateTime(entry().at) : "—"}</span>
            </li>}</For>
          </Records>
        </div>
      </Show>
    </div>
  </section>
}

export default function Cluster() {
  const [data, set] = createStore<State>({ agents: [], queues: [], runs: [], waiting: [], active: [] })
  const [error, fail] = createSignal("")
  const [refreshError, setRefreshError] = createSignal("")
  const [now, setNow] = createSignal(0)
  const samples = createMemo(() => new Map(data.usage?.map(s => [attemptKey(s),s])))
  let pending: AbortController | undefined
  async function refresh() {
    pending?.abort()
    const c = pending = new AbortController()
    try {
      const current = await request<State>("/api/cluster?limit=200", { signal: c.signal })
      if (!c.signal.aborted) {
        set(reconcile(current))
        setNow(Date.now() * 1000)
        setRefreshError("")
      }
    } catch (e) {
      if (!c.signal.aborted) setRefreshError((e as Error).message)
    } finally {
      if (pending === c) pending = undefined
    }
  }
  onSettled(() => {
    void refresh()
    const timer = setInterval(() => { if (!document.hidden && !pending) void refresh() }, 1500)
    return () => { clearInterval(timer); pending?.abort() }
  })
  async function control(action: string, id: string, value?: string) {
    fail("")
    try {
      await post("/api/control", { action, id, value })
    } catch (e) { fail((e as Error).message) }
    await refresh()
  }
  return <div class="catalog scroll"><div class="catalog-body cluster">
    <div class="catalog-title">
      <h1>Cluster</h1>
      <a class="launch-link" href="#@insights/system"><Activity />System metrics</a>
    </div>
    <Show when={error()}><div class="error" role="alert">{error()}</div></Show>
    <Show when={refreshError()}><div class="error" role="status">
      {now() ? "Cluster data may be stale." : "Cluster unavailable. Retrying…"} {refreshError()}
    </div></Show>
    <Show when={now()} fallback={<Show when={!refreshError()}><p role="status">Loading cluster…</p></Show>}>
      <Overview data={data} />
      <Show when={data.infrastructure?.database && data.infrastructure}>{infra =>
        <InfrastructurePanel data={infra()} />
      }</Show>
    </Show>
    <FleetPanel registered={data.agents} />
    <Show when={now()}>
      <h2 tabindex="-1" id="queues-title"><Layers3 /> Queues</h2>
      <Show when={data.queues.length} fallback={<p class="sheet">No queues configured.</p>}>
        <div class="sheet cluster-list cluster-queues"><table aria-labelledby="queues-title">
          <thead><tr><th>Queue</th><th>Weight</th><th>Active runs</th><th>Running</th><th>Waiting</th><th>Admission</th></tr></thead>
          <tbody><For each={data.queues}>{q => <tr>
            <td><strong>{q.name}</strong> <Show when={q.paused}><small>Paused</small></Show></td>
            <td data-label="Weight">{q.weight}</td><td data-label="Active runs">{q.activeRuns || 0}</td>
            <td data-label="Running">{q.running || 0}</td><td data-label="Waiting">{q.waiting || 0}</td>
            <td><button aria-label={`${q.paused ? "Resume" : "Pause"} queue ${q.name}`}
              onClick={() => control(q.paused ? "unpause" : "pause", q.name)}>{q.paused ? "Resume" : "Pause"}</button></td>
          </tr>}</For></tbody>
        </table></div>
      </Show>
      <h2 tabindex="-1" id="runs-title"><Workflow /> Active runs</h2>
      <Show when={data.runs.length} fallback={<p class="sheet">No active runs.</p>}>
        <div class="sheet cluster-list"><table aria-labelledby="runs-title"><thead><tr><th>Run</th><th>Queue</th><th>Group</th><th>Priority</th><th>Status</th><th>Actions</th></tr></thead>
          <tbody><For each={data.runs}>{r => <tr>
            <td><a href={link(r.id)}>{r.id}</a></td><td data-label="Queue">{r.queue || "default"}</td><td data-label="Group">{r.group || "—"}</td>
            <td data-label="Priority"><select aria-label={`Priority for ${r.id}`} value={r.priority || "normal"} onChange={e => control("priority", r.id, e.currentTarget.value)}>
              <For each={priorities}>{p => <option value={p}>{label(p)}</option>}</For>
            </select></td>
            <td data-label="Status">{label(r.status)}</td>
            <td><div class="cluster-actions">
              <Show when={data.active.some(w => w.run === r.id && w.preemptible)}>
                <button aria-label={`Preempt run ${r.id}`} onClick={() => control("preempt", r.id)}>Preempt</button>
              </Show>
              <button class="cluster-danger" aria-label={`Cancel run ${r.id}`} onClick={() => control("cancel", r.id)}>Cancel</button>
            </div></td>
          </tr>}</For></tbody>
        </table></div>
      </Show>
      <h2 tabindex="-1" id="execution-title"><ListOrdered /> Execution</h2>
      <Show when={data.waiting?.length || data.active?.length} fallback={<p class="sheet">No ready or running attempts.</p>}>
        <div class="sheet cluster-list"><table aria-labelledby="execution-title"><thead><tr><th>Run</th><th>Step</th><th>State</th><th>Request</th><th>Placement</th><th>Live usage</th><th>Elapsed</th></tr></thead>
          <tbody><For each={[...data.active, ...data.waiting]}>{w => <tr>
            <td><a href={link(w.run)}>{w.run}</a></td><td data-label="Step">{w.handler} #{w.invocation}<p>Attempt {w.attempt}</p></td>
            <td data-label="State">{label(w.state)}
              <Show when={w.preemptions}><p>Preemptions: {w.preemptions}</p></Show>
              <Show when={w.state === "queued" && w.priority !== w.effectivePriority}>
                <p>Effective priority: {label(w.effectivePriority)}</p>
              </Show>
            </td>
            <td data-label="Request">{cores(w.options.resources)}{w.options.preferredCPUMillis ? `–${w.options.preferredCPUMillis / 1000}` : ""} CPU
              <Show when={w.options.resources.memory}>{n => <p>{Math.ceil(n() / 2 ** 20)} MiB memory</p>}</Show>
              <Show when={w.options.resources.disk}>{n => <p>{Math.ceil(n() / 2 ** 20)} MiB disk</p>}</Show>
              <Show when={w.options.concurrency?.group}>{key => <p>Permit: {key()}</p>}</Show>
            </td>
            <td data-label="Placement"><Show when={w.blocked} fallback={w.agent || w.reason}>{blocked =>
              <Records title={w.reason || "Queued"}>
                <For each={Object.entries(blocked())}>{([agent, reason]) => <li>{agent}: {reason}</li>}</For>
              </Records>
            }</Show></td>
            <td data-label="Live usage"><Show when={samples().get(attemptKey(w))} fallback="—">{sample => {
              const u = () => sample().usage
              return <>
                CPU time {duration(measured(u().cpuUs, u().cpuSource))}
                <p>Memory {size(measured(u().memoryBytes, u().memorySource))}</p>
                <UsageDisclosure summary={`Sample at ${time(sample().at)}`} usage={u()} />
              </>
            }}</Show></td>
            <td data-label="Elapsed">{duration(now() - w.since)}</td>
          </tr>}</For></tbody>
        </table></div>
        <Show when={(data.total ?? 0) > data.waiting.length}><p>Showing {data.waiting.length} of {data.total} queued attempts.</p></Show>
      </Show>
    </Show>
  </div></div>
}
