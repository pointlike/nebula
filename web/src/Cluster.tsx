import { createMemo, createSignal, For, Index, type JSX, onCleanup, onMount, Show } from "solid-js"
import { createStore, reconcile } from "solid-js/store"
import { Cpu, Layers3, ListOrdered, Network, Workflow } from "lucide-solid"
import { dateTime, duration, label, measured, request, type Resources, size, time, type Usage, UsageDisclosure } from "./model"
import { priorities } from "./catalog"
import "./cluster.css"

type Agent = {
  id: string; pool: string; os: string; arch: string; draining?: boolean; labels?: string[]
  container?: boolean; network?: boolean; containerOnly?: boolean
  capacity: Resources; used: Resources; reserved: Resources; running: number
}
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
  agents: Agent[]; queues: Queue[]; runs: Live[]; waiting: Work[]; active: Work[]; total?: number; usage?: Sample[]
  infrastructure?: Infrastructure
}
const attemptKey = (w: Work | Sample) => JSON.stringify([w.run, w.invocation, w.attempt, w.agent])
const cores = (r?: Resources) => (r?.cpuMillis || 0) / 1000
const gib = (n: number) => +(n / 2 ** 30).toFixed(2)
const link = (id: string) => `#${encodeURIComponent(id)}`

function Records(p: { title: string; count: number; children: JSX.Element }) {
  const [open, setOpen] = createSignal(false)
  return <details onToggle={e => setOpen(e.currentTarget.open)}>
    <summary>{p.title} <small>{p.count}</small></summary>
    <Show when={open()}><ul>{p.children}</ul></Show>
  </details>
}

function InfrastructurePanel(p: { data: Infrastructure; agents: Agent[]; queues: Queue[] }) {
  const draining = createMemo(() => p.agents.reduce((n, a) => a.draining ? n + 1 : n, 0))
  // Queue totals cover all attempts, even when the waiting list is truncated.
  const backlog = createMemo(() => {
    let largest: Queue | undefined
    for (const q of p.queues) if (q.waiting > (largest?.waiting ?? 0)) largest = q
    return largest
  })
  const traffic = () => p.data.storage !== "none" && p.data.transfers
  return <section aria-labelledby="infra-title">
    <h2 id="infra-title"><Network aria-hidden="true" /> Infrastructure</h2>
    <div class="infra-panel">
      <dl>
        <div>
          <dt>Leader</dt>
          <dd role="status">
            <strong classList={{ problem: !p.data.leader }}>{p.data.leader || (p.data.epoch ? "No leader" : "Unavailable")}</strong>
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
              <small role="status" classList={{ problem: t().failures > 0, healthy: t().failures === 0 }}>
                {t().failures} transfer {t().failures === 1 ? "failure" : "failures"}
              </small>
            }</Show>
          </dd>
          <Show when={traffic()}>{t =>
            <dd><span>{size(t().uploaded)} uploaded</span><span>{size(t().downloaded)} downloaded</span></dd>
          }</Show>
        </div>
        <div>
          <dt>Agent health</dt>
          <dd role="status" classList={{ problem: draining() === p.agents.length }}>
            <Show when={p.agents.length} fallback="No agents registered">
              {p.agents.length - draining()} accepting · {draining()} draining
            </Show>
          </dd>
        </div>
        <div>
          <dt>Recovery</dt>
          <dd role="status" classList={{ attention: p.data.recovering > 0 }}>
            {p.data.recovering} {p.data.recovering === 1 ? "attempt" : "attempts"} recovering
          </dd>
        </div>
        <div>
          <dt>Queue pressure{backlog() && " · largest backlog"}</dt>
          <dd>
            <Show when={backlog()} fallback={p.queues.length ? "No waiting attempts" : "No queues"}>
              {q => <><span>{q().name}: {q().waiting} waiting · {q().running || 0} running</span>
                <Show when={q().paused}><small>Paused</small></Show></>}
            </Show>
          </dd>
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
            <Index each={p.data.history} fallback={<li>No leadership history reported</li>}>{entry => <li>
              <strong>Epoch {entry().epoch} · {entry().leader}</strong>
              <span>{entry().at ? dateTime(entry().at) : "—"}</span>
            </li>}</Index>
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
  const [now, setNow] = createSignal(Date.now() * 1000)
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
    } catch (e) { if (!c.signal.aborted) setRefreshError((e as Error).message) }
  }
  onMount(() => {
    void refresh()
    const timer = setInterval(() => { if (!document.hidden) void refresh() }, 1500)
    onCleanup(() => { clearInterval(timer); pending?.abort() })
  })
  async function control(action: string, id: string, value?: string) {
    fail("")
    try {
      await request("/api/control", {
        method: "POST", headers: { "Content-Type": "application/json", "X-Nebula-Action": "schedule" },
        body: JSON.stringify({ action, id, value }),
      })
    } catch (e) { fail((e as Error).message) }
    await refresh()
  }
  return <section class="cluster scroll">
    <h1>Cluster</h1>
    <div class="metrics">
      <span>{data.agents.length} {data.agents.length === 1 ? "agent" : "agents"}</span>
      <span>{data.active.length} active</span>
      <span>{data.total ?? 0} queued</span>
      <a href="#@insights/system">System metrics</a>
    </div>
    <Show when={error()}><div class="error" role="alert">{error()}</div></Show>
    <Show when={refreshError()}><div class="error" role="status">Cluster data may be stale. {refreshError()}</div></Show>
    <Show when={data.infrastructure?.database && data.infrastructure}>{infra =>
      <InfrastructurePanel data={infra()} agents={data.agents} queues={data.queues} />
    }</Show>
    <h2><Cpu /> Agents <small>Allocated / capacity</small></h2>
    <div class="scroll"><table>
      <thead><tr><th>Agent</th><th>Pool</th><th>CPU</th><th>Memory (GiB)</th><th>Disk (GiB)</th><th>Tasks</th><th>Admission</th></tr></thead>
      <tbody><For each={data.agents}>{a => <tr>
        <td><strong>{a.id}</strong> <Show when={a.draining}><small>Draining</small></Show>
          <p>{[a.os, a.arch, ...a.labels || []].filter(Boolean).join(" · ")}</p>
          <Show when={a.container || a.containerOnly}>
            <p class="agent-capabilities">{a.containerOnly ? "Container only" : "Container"} · {a.network ? "Bridge network" : "No bridge"}</p>
          </Show>
        </td>
        <td>{a.pool}</td>
        <td>{cores(a.used)} / {cores(a.capacity)}
          <progress value={cores(a.used)} max={cores(a.capacity) || 1} aria-label={`${a.id} CPU`} />
          <Show when={cores(a.reserved)}><p>{cores(a.reserved)} reserved</p></Show></td>
        <td>{gib(a.used?.memory || 0)} / {a.capacity?.memory ? gib(a.capacity.memory) : "∞"}</td>
        <td>{gib(a.used.disk)} / {a.capacity.disk ? gib(a.capacity.disk) : "∞"}</td>
        <td>{a.running}</td>
        <td><button aria-label={`${a.draining ? "Resume" : "Drain"} agent ${a.id}`}
          onClick={() => control(a.draining ? "undrain" : "drain", a.id)}>{a.draining ? "Resume" : "Drain"}</button></td>
      </tr>}</For></tbody>
    </table></div>
    <h2><Layers3 /> Queues</h2>
    <div class="scroll"><table>
      <thead><tr><th>Queue</th><th>Weight</th><th>Active runs</th><th>Running</th><th>Waiting</th><th>Admission</th></tr></thead>
      <tbody><For each={data.queues}>{q => <tr>
        <td><strong>{q.name}</strong> <Show when={q.paused}><small>Paused</small></Show></td>
        <td>{q.weight}</td><td>{q.activeRuns || 0}</td><td>{q.running || 0}</td><td>{q.waiting || 0}</td>
        <td><button aria-label={`${q.paused ? "Resume" : "Pause"} queue ${q.name}`}
          onClick={() => control(q.paused ? "unpause" : "pause", q.name)}>{q.paused ? "Resume" : "Pause"}</button></td>
      </tr>}</For></tbody>
    </table></div>
    <h2><Workflow /> Active runs</h2>
    <Show when={data.runs.length} fallback={<p>No active runs</p>}>
      <div class="scroll"><table><thead><tr><th>Run</th><th>Queue</th><th>Group</th><th>Priority</th><th>Status</th></tr></thead>
        <tbody><For each={data.runs}>{r => <tr>
          <td><a href={link(r.id)}>{r.id}</a></td><td>{r.queue || "default"}</td><td>{r.group || "—"}</td>
          <td><select aria-label={`Priority for ${r.id}`} value={r.priority || "normal"} onChange={e => control("priority", r.id, e.currentTarget.value)}>
            <For each={priorities}>{p => <option value={p}>{label(p)}</option>}</For>
          </select></td>
          <td>{label(r.status)}
            <Show when={data.active.some(w => w.run === r.id && w.preemptible)}>
              <button onClick={() => control("preempt", r.id)}>Preempt</button>
            </Show>
            <button onClick={() => control("cancel", r.id)}>Cancel</button>
          </td>
        </tr>}</For></tbody>
      </table></div>
    </Show>
    <h2><ListOrdered /> Execution</h2>
    <Show when={data.waiting?.length || data.active?.length} fallback={<p>No ready or running attempts</p>}>
      <div class="scroll"><table><thead><tr><th>Run</th><th>Step</th><th>State</th><th>Request</th><th>Placement</th><th>Live usage</th><th>Elapsed</th></tr></thead>
        <tbody><For each={[...data.active, ...data.waiting]}>{w => <tr>
          <td><a href={link(w.run)}>{w.run}</a></td><td>{w.handler} #{w.invocation}<p>Attempt {w.attempt}</p></td>
          <td>{label(w.state)}
            <Show when={w.preemptions}><p>Preemptions: {w.preemptions}</p></Show>
            <Show when={w.state === "queued" && w.priority !== w.effectivePriority}>
              <p>Effective priority: {label(w.effectivePriority)}</p>
            </Show>
          </td>
          <td>{cores(w.options.resources)}{w.options.preferredCPUMillis ? `–${w.options.preferredCPUMillis / 1000}` : ""} CPU
            <Show when={w.options.resources.memory}>{n => <p>{Math.ceil(n() / 2 ** 20)} MiB memory</p>}</Show>
            <Show when={w.options.resources.disk}>{n => <p>{Math.ceil(n() / 2 ** 20)} MiB disk</p>}</Show>
            <Show when={w.options.concurrency?.group}>{key => <p>Permit: {key()}</p>}</Show>
          </td>
          <td><Show when={w.blocked} fallback={w.agent || w.reason}>{blocked => <details>
            <summary>{w.reason || "Queued"}</summary>
            <For each={Object.entries(blocked())}>{([agent, reason]) => <p>{agent}: {reason}</p>}</For>
          </details>}</Show></td>
          <td><Show when={samples().get(attemptKey(w))} fallback="—">{sample => {
            const u = () => sample().usage
            return <>
              CPU time {duration(measured(u().cpuUs, u().cpuSource))}
              <p>Memory {size(measured(u().memoryBytes, u().memorySource))}</p>
              <UsageDisclosure summary={`Sample at ${time(sample().at)}`} usage={u()} />
            </>
          }}</Show></td>
          <td>{duration(now() - w.since)}</td>
        </tr>}</For></tbody>
      </table></div>
      <Show when={(data.total ?? 0) > data.waiting.length}><p>Showing the first {data.waiting.length} queued attempts.</p></Show>
    </Show>
  </section>
}
