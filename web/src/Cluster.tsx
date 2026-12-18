import type { JSX } from "@solidjs/web"
import { createMemo, createSignal, For, lazy, onSettled, Show, createStore, reconcile } from "solid-js"
import { Activity, ArrowDown, Cpu, Layers3, ListOrdered, Network, Workflow } from "@lucide/solid"
import { createAction, dateTime, duration, label, measured, request, type Resources, runHref, runPhase, type RunState, size, time, type Usage, UsageDisclosure } from "./model"
import { RunBadge } from "./RunPhase"
import { post, priorities } from "./catalog"
import "./cluster.css"
import type { AgentState } from "./fleet"

const FleetPanel = lazy(() => import("./FleetPanel"))

type Queue = { name: string; weight: number; paused?: boolean; activeRuns: number; running: number; waiting: number }
type Live = RunState & { id: string; queue: string; priority: string; group?: string }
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

function Records(p: { title: string; count?: number; children: JSX.Element }) {
  const [open, setOpen] = createSignal(false)
  return <details onToggle={e => setOpen(e.currentTarget.open)}>
    <summary>{p.title} <Show when={p.count != null}><small>{p.count}</small></Show></summary>
    <Show when={open()}><ul>{p.children}</ul></Show>
  </details>
}

function jump(id: string) {
  const heading = document.getElementById(id)
  heading?.focus({ preventScroll: true })
  heading?.scrollIntoView({ block: "start" })
}

function AgentsOverview(p: { data: State }) {
  const draining = createMemo(() => p.data.agents.reduce((n, a) => a.draining ? n + 1 : n, 0))
  const infra = () => p.data.infrastructure
  return <section aria-labelledby="infra-title">
    <h2 id="infra-title"><Network aria-hidden="true" /> Infrastructure
      <Show when={infra()?.recovering}>{n => <small class="attention">{n()} recovering</small>}</Show>
    </h2>
    <div class="sheet infra-panel">
      <dl>
        <div class="infra-agents">
          <dt><button onClick={() => jump("agents-title")}>Registered agents <ArrowDown aria-hidden="true" /></button></dt>
          <dd><strong class={draining() === p.data.agents.length ? "problem" : ""}>{p.data.agents.length}</strong></dd>
          <dd>{p.data.agents.length - draining()} accepting · {draining()} draining</dd>
        </div>
        <Show when={infra()?.database && infra()}>{data => <InfrastructureFields data={data()} />}</Show>
      </dl>
      <Show when={infra()}>{data => <InfrastructureRecords data={data()} />}</Show>
    </div>
  </section>
}

function InfrastructureFields(p: { data: Infrastructure }) {
  const traffic = () => p.data.storage !== "none" && p.data.transfers
  return <>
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
  </>
}

function InfrastructureRecords(p: { data: Infrastructure }) {
  return <Show when={p.data.database === "postgres" || p.data.replicas?.length || p.data.history?.length}>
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
}

function QueueOverview(p: { data: State }) {
  const paused = createMemo(() => p.data.queues.filter(q => q.paused).length)
  const phases = createMemo(() => {
    let queued = 0, running = 0, waiting = 0
    for (const run of p.data.runs) {
      switch (runPhase(run)) {
        case "queued": queued++; break
        case "running": running++; break
        case "waiting": waiting++; break
      }
    }
    return `${queued} queued · ${running} running · ${waiting} waiting`
  })
  // Queue totals cover all attempts, even when the waiting list is truncated.
  const backlog = createMemo(() => {
    let largest: Queue | undefined
    for (const q of p.data.queues) if (q.waiting > (largest?.waiting ?? 0)) largest = q
    return largest
  })
  return <div class="sheet cluster-overview">
    <button onClick={() => jump("queues-title")}>
      <span>Queues <ArrowDown aria-hidden="true" /></span>
      <strong>{p.data.queues.length}</strong>
      <span class={paused() ? "attention" : ""}>{paused()} paused</span>
    </button>
    <button onClick={() => jump("runs-title")}>
      <span>Active runs <ArrowDown aria-hidden="true" /></span>
      <strong>{p.data.runs.length}</strong>
      <span>{phases()}
        <Show when={p.data.infrastructure?.recovering}>{n =>
          <> · <span class="attention">{n()}&nbsp;recovering</span></>
        }</Show>
      </span>
    </button>
    <button onClick={() => jump("execution-title")}>
      <span>Queued attempts <ArrowDown aria-hidden="true" /></span>
      <strong>{p.data.queues.reduce((sum, q) => sum + q.waiting, 0)}</strong>
      <span><Show when={backlog()} fallback="No waiting attempts">
        {q => <>Largest backlog: {q().name} ({q().waiting}){q().paused && " · Paused"}</>}
      </Show></span>
    </button>
  </div>
}

function Queues(p: {
  data: State; now: number; busy: boolean
  control: (action: string, id: string, value?: string) => void
}) {
  const { data } = p
  // Keep the focused control in the tab order while createAction serializes changes.
  const disabled = () => p.busy ? "true" : undefined
  const samples = createMemo(() => new Map(data.usage?.map(s => [attemptKey(s), s])))
  const preemptible = createMemo(() => new Set(data.active.filter(w => w.preemptible).map(w => w.run)))
  return <>
    <QueueOverview data={data} />
    <h2 tabindex="-1" id="queues-title"><Layers3 /> Queue admission</h2>
    <Show when={data.queues.length} fallback={<p class="sheet">No queues configured.</p>}>
      <div class="sheet cluster-list cluster-queues"><table aria-labelledby="queues-title">
        <thead><tr><th>Queue</th><th>Weight</th><th>Active runs</th><th>Running attempts</th><th>Queued attempts</th><th>Admission</th></tr></thead>
        <tbody><For each={data.queues}>{q => <tr>
          <td><strong>{q.name}</strong> <Show when={q.paused}><small>Paused</small></Show></td>
          <td data-label="Weight">{q.weight}</td><td data-label="Active runs">{q.activeRuns || 0}</td>
          <td data-label="Running attempts">{q.running || 0}</td><td data-label="Queued attempts">{q.waiting || 0}</td>
          <td><button aria-disabled={disabled()} aria-label={`${q.paused ? "Resume" : "Pause"} queue ${q.name}`}
            onClick={() => p.control(q.paused ? "unpause" : "pause", q.name)}>{q.paused ? "Resume" : "Pause"}</button></td>
        </tr>}</For></tbody>
      </table></div>
    </Show>
    <h2 tabindex="-1" id="runs-title"><Workflow /> Active runs</h2>
    <Show when={data.runs.length} fallback={<p class="sheet">No active runs.</p>}>
      <div class="sheet cluster-list"><table aria-labelledby="runs-title"><thead><tr><th>Run</th><th>Queue</th><th>Group</th><th>Priority</th><th>Phase</th><th>Actions</th></tr></thead>
        <tbody><For each={data.runs}>{r => <tr>
          <td><a href={runHref(r.id)}>{r.id}</a></td><td data-label="Queue">{r.queue || "default"}</td><td data-label="Group">{r.group || "—"}</td>
          <td data-label="Priority"><select aria-disabled={disabled()} aria-label={`Priority for ${r.id}`}
            value={r.priority || "normal"} onChange={e => p.control("priority", r.id, e.currentTarget.value)}>
            <For each={priorities}>{priority => <option disabled={p.busy} value={priority}>{label(priority)}</option>}</For>
          </select></td>
          <td data-label="Phase"><RunBadge run={r} /></td>
          <td><div class="cluster-actions">
            <Show when={preemptible().has(r.id)}>
              <button aria-disabled={disabled()} aria-label={`Preempt run ${r.id}`} onClick={() => p.control("preempt", r.id)}>Preempt</button>
            </Show>
            <button aria-disabled={disabled()} class="cluster-danger" aria-label={`Cancel run ${r.id}`} onClick={() => p.control("cancel", r.id)}>Cancel</button>
          </div></td>
        </tr>}</For></tbody>
      </table></div>
    </Show>
    <h2 tabindex="-1" id="execution-title"><ListOrdered /> Execution <small>{data.active.length} active {data.active.length === 1 ? "attempt" : "attempts"}</small></h2>
    <Show when={data.waiting?.length || data.active?.length} fallback={<p class="sheet">No ready or running attempts.</p>}>
      <div class="sheet cluster-list"><table aria-labelledby="execution-title"><thead><tr><th>Run</th><th>Step</th><th>State</th><th>Request</th><th>Placement</th><th>Live usage</th><th>Elapsed</th></tr></thead>
        <tbody><For each={[...data.active, ...data.waiting]}>{w => <tr>
          <td><a href={runHref(w.run)}>{w.run}</a></td><td data-label="Step">{w.handler} #{w.invocation}<p>Attempt {w.attempt}</p></td>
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
          <td data-label="Elapsed">{duration(p.now - w.since)}</td>
        </tr>}</For></tbody>
      </table></div>
      <Show when={(data.total ?? 0) > data.waiting.length}><p>Showing {data.waiting.length} of {data.total} queued attempts.</p></Show>
    </Show>
  </>
}

function ClusterPage(p: { queues?: boolean }) {
  const { queues } = p
  // Zero is unbounded. Use the smallest limit on Agents to skip most placement explanations.
  const url = `/api/cluster?limit=${queues ? 200 : 1}`
  const [data, set] = createStore<State>({ agents: [], queues: [], runs: [], waiting: [], active: [] })
  const [error, fail] = createSignal("")
  const [now, setNow] = createSignal(0)
  const change = createAction()
  let pending: AbortController | undefined

  async function refresh() {
    const c = pending = new AbortController()
    try {
      const current = await request<State>(url, { signal: c.signal })
      if (!c.signal.aborted) {
        set(reconcile(current))
        setNow(Date.now() * 1000)
        fail("")
      }
    } catch (e) {
      if (!c.signal.aborted) fail((e as Error).message)
    } finally {
      if (pending === c) pending = undefined
    }
  }
  function poll() {
    if (!document.hidden && !pending) void refresh()
  }
  onSettled(() => {
    poll()
    const timer = setInterval(poll, queues ? 1500 : 4000)
    document.addEventListener("visibilitychange", poll)
    return () => {
      clearInterval(timer)
      document.removeEventListener("visibilitychange", poll)
      pending?.abort()
    }
  })
  function control(action: string, id: string, value?: string) {
    return change.run(async () => {
      pending?.abort()
      const c = pending = new AbortController()
      try { await post("/api/control", { action, id, value }, c.signal) }
      finally { if (!c.signal.aborted) await refresh() }
    })
  }

  return <div class="catalog scroll"><div class="catalog-body cluster">
    <div class="catalog-title">
      <h1>{queues ? "Queues" : "Agents"}</h1>
      <div class="cluster-actions">
        <Show when={queues} fallback={<a class="launch-link" href="#@cluster/queues"><Layers3 />Queues</a>}>
          <a class="launch-link" href="#@cluster"><Cpu />Agents</a>
        </Show>
        <a class="launch-link" href="#@insights/system"><Activity />System metrics</a>
      </div>
    </div>
    <Show when={change.error()}><div class="error" role="alert">{change.error()}</div></Show>
    <Show when={error()}><div class="error" role="status">
      {now() ? "Cluster data may be stale." : "Cluster unavailable. Retrying…"} {error()}
    </div></Show>
    <Show when={now()} fallback={<Show when={!error()}><p role="status">Loading cluster…</p></Show>}>
      <Show when={queues} fallback={<AgentsOverview data={data} />}>
        <Queues data={data} now={now()} control={control} busy={change.busy()} />
      </Show>
    </Show>
    <Show when={!queues}><FleetPanel registered={data.agents} /></Show>
  </div></div>
}

export default function Cluster(p: { queues?: boolean }) {
  // A new destination owns a fresh scroll container and cancels the last one's requests.
  return <Show when={p.queues} fallback={<ClusterPage />}><ClusterPage queues /></Show>
}
