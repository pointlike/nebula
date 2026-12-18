import { createEffect, createMemo, createSignal, For, onSettled, Show } from "solid-js"
import {
  ArrowRight, Check, ChevronDown, ChevronRight, CircleCheck, CircleDashed, CirclePause, CircleX, Clock3,
  Folder, GitFork, ListFilter, Play, Search, Server, ShieldCheck, Terminal, UserRound, Workflow, X, Zap,
} from "@lucide/solid"
import { canRun, href, key, title, type Catalog, type Pipeline } from "./catalog"
import { createPager, Pager, type Cursor } from "./history"
import { dateTime, deadline, duration, elapsed, label, request, type Run, runHref, runPhase, Status, time } from "./model"
import { runNote } from "./RunPhase"
import { createQuery } from "./query"
import "./overview.css"

type Props = { catalog: Catalog; runs: Run[]; admin: boolean; local: boolean; now: number }
type RunLabel = { source?: keyof typeof sources; signal?: string; passed?: number; failed?: number; failedStep?: string }
type Snapshot = {
  at: number; runs: Run[]; labels?: Record<string, RunLabel>; next?: Cursor
  running: number; queued: number; waiting: number; executing: number; oldest?: number
  signals: number; blocked: number; interrupted: number
  signal?: Run; blocker?: Run; interruption?: Run; failures?: Run[]
  fleet?: { agents: number; slots: number; used: number }
}
type Bucket = { passed: number; failed: number; canceled: number }
type Activity = { from: number; to: number; series: Bucket[] }
const phases = ["running", "queued", "waiting"] as const
const icons = { running: CircleDashed, queued: Clock3, waiting: CirclePause }
const statuses = ["active", ...phases, "passed", "failed", "canceled", "interrupted"]
const periods = [[6, "Last 6 hours"], [24, "Last 24 hours"], [168, "Last 7 days"]] as const
const sources = { manual: UserRound, schedule: Clock3, pipeline: Workflow, submission: Terminal, trigger: Zap, child: GitFork }
const count = (n: number, noun: string) => `${n} ${noun}${n === 1 ? "" : "s"}`

function age(us: number) {
  const seconds = Math.max(0, Math.floor(us / 1e6))
  if (seconds < 60) return `${seconds}s`
  if (seconds < 3600) return `${Math.floor(seconds / 60)}m`
  return seconds < 86400 ? `${Math.floor(seconds / 3600)}h` : `${Math.floor(seconds / 86400)}d`
}

// The shell's SSE feed invalidates this view on meaningful transitions, not
// log and heartbeat writes. Coalesce bursts and periodically catch changes
// outside the shell's first page, including idle fleet membership changes.
function liveQuery<T>(url: () => string, changes: () => string, interval: number, minDelay = 500) {
  let dirty = false, refreshed = 0
  const query = createQuery(url, async path => {
    dirty = false
    refreshed = Date.now()
    return { path, data: await request<T>(path) }
  })
  createEffect(changes, (_, previous) => { if (previous !== undefined) dirty = true })
  onSettled(() => {
    const refresh = () => {
      if (!document.hidden && !query.loading && Date.now() - refreshed >= (dirty ? minDelay : interval)) void query.refetch()
    }
    const timer = setInterval(refresh, 500)
    document.addEventListener("visibilitychange", refresh)
    return () => { clearInterval(timer); document.removeEventListener("visibilitychange", refresh) }
  })
  return {
    result: () => !query.error && query.data?.path === url() ? query.data.data : undefined,
    latest: () => !query.error ? query.data : undefined,
    failed: () => !!query.error,
    retry: () => void query.refetch(),
  }
}

function PipelineName(p: { run: Run }) {
  return <span class="home-name">
    <Show when={p.run.project}><span>{p.run.project}</span><i>/</i></Show>
    <strong>{p.run.pipeline || p.run.name || p.run.id}</strong>
  </span>
}

function Launcher(p: { pipelines: Pipeline[]; close: () => void }) {
  let dialog!: HTMLDialogElement
  const [query, search] = createSignal("")
  const matches = createMemo(() => {
    const q = query().trim().toLowerCase()
    return p.pipelines.filter(pipe => `${key(pipe)} ${title(pipe)}`.toLowerCase().includes(q))
  })
  onSettled(() => {
    dialog.showModal()
    return () => dialog.close()
  })
  return <dialog ref={dialog} class="shell-dialog home-launch" aria-labelledby="launch-title"
    onCancel={p.close} onClick={e => { if (e.target === dialog) p.close() }}>
    <div class="shell-finder">
      <div class="finder-head"><h2 id="launch-title">Run pipeline</h2>
        <button class="icon" aria-label="Close" onClick={p.close}><X /></button>
      </div>
      <div class="finder-tools"><label class="search"><Search />
        <input autofocus type="search" aria-label="Find a pipeline" placeholder="Find a pipeline…"
          value={query()} onInput={e => search(e.currentTarget.value)}
          onKeyDown={e => {
            if (e.key === "Enter" && matches().length && !e.isComposing) location.hash = href(matches()[0]) + "/run"
          }} />
      </label></div>
      <div class="finder-list">
        <For each={matches().slice(0, 50)} fallback={<p class="missing">No matching pipelines.</p>}>{pipe =>
          <a href={href(pipe) + "/run"}><Play /><div><strong>{key(pipe)}</strong><span>{title(pipe)}</span></div><ChevronRight /></a>
        }</For>
      </div>
      <Show when={matches().length > 50}><p>Showing the first 50. Narrow your search to see more.</p></Show>
    </div>
  </dialog>
}

function Pulse(p: { data: Snapshot; project: string; phase: string; filter: (v: string) => void; now: number }) {
  function description(phase: typeof phases[number]) {
    const d = p.data
    if (phase === "running") return d.executing ? `${count(d.executing, "step")} executing` : "No active steps"
    if (phase === "queued") return d.oldest ? `Oldest ${duration(Math.max(0, p.now - d.oldest))}` : "Queue clear"
    return d.signals ? `${d.signals} awaiting signal` : d.waiting ? "Suspended runs" : "No pending waits"
  }
  return <section class="sheet home-pulse" aria-label="Current activity" data-fleet={p.data.fleet ? "" : undefined}>
    <For each={phases}>{phase => {
      const Icon = icons[phase]
      return <button aria-pressed={p.phase === phase ? "true" : "false"} onClick={() => p.filter(p.phase === phase ? "" : phase)}
        title={`Filter recent runs by ${phase} status`}>
        <span class={`home-tile ${phase}`}><Icon /></span>
        <span><span class="home-metric"><b>{p.data[phase]}</b>{label(phase)}</span><small>{description(phase)}</small></span>
      </button>
    }}</For>
    <Show when={p.data.fleet}>{fleet => {
      const segments = () => Math.min(fleet().slots, 36)
      return <a class="home-fleet" href="#@cluster" title={`All projects · Slots include reserved offers · ${dateTime(p.data.at)}`}>
        <span class="home-fleet-title"><Server />{count(fleet().agents, "agent")} online <ChevronRight /></span>
        <Show when={segments()}>
          <span class="home-segments" aria-hidden="true"><For each={Array.from({ length: segments() }, (_, i) => i)}>
            {i => <i class={i < Math.round(segments() * fleet().used / fleet().slots) ? "used" : ""} />}
          </For></span>
        </Show>
        <small>{fleet().slots ? p.project ? `${fleet().used}/${fleet().slots} slots` : `${fleet().used} of ${fleet().slots} slots in use`
          : count(fleet().used, "active lease")}{p.project && " · All projects"}</small>
      </a>
    }}</Show>
  </section>
}

function failureNote(info?: RunLabel) {
  if (info?.failedStep) return `${info.failedStep} failed`
  return info?.failed ? `${count(info.failed, "step")} failed` : "Run failed"
}

function Attention(p: { data: Snapshot; admin: boolean; now: number }) {
  const [expanded, expand] = createSignal(false)
  const items = createMemo(() => {
    const d = p.data
    const entries: { run: Run; action: string; note: string; queues?: boolean }[] = []
    const [failure, ...older] = d.failures || []
    const failed = (run: Run) => ({ run, action: "Investigate", note: failureNote(d.labels?.[run.id]) })
    if (failure) entries.push(failed(failure))
    if (d.interruption) entries.push({ run: d.interruption, action: "Investigate",
      note: d.interrupted > 1 ? `${d.interrupted} interrupted runs` : "Run interrupted" })
    if (d.signal) {
      const name = d.labels?.[d.signal.id]?.signal
      entries.push({ run: d.signal, action: "Review", note: name ? `Waiting for “${name}”` : "Waiting for a signal" })
    }
    if (d.blocker) entries.push({ run: d.blocker, action: p.admin ? "View queues" : "Inspect",
      note: (runNote(d.blocker) || "Waiting for capacity") + (d.blocked > 1 ? ` · ${d.blocked} blocked runs` : ""), queues: p.admin })
    return entries.concat(older.map(failed))
  })
  return <section class="sheet home-attention">
    <h2 title="Latest three pipeline failures in 24 hours, latest interruption, next signal deadline and oldest blocked run">Needs attention <small>{items().length}</small>
      <Show when={items().length > 3}><button class="link" onClick={() => expand(!expanded())}>
        {expanded() ? "Show fewer" : "Show all"}
      </button></Show>
    </h2>
    <For each={items().slice(0, expanded() ? undefined : 3)} keyed={entry => entry.run.id}
      fallback={<div class="home-clear"><span class="home-tile passed"><Check /></span><b>All clear</b>
        <span>No recent pipeline failures or runs needing attention.</span></div>}>{item => {
      const r = () => item().run
      const phase = () => runPhase(r())
      const Icon = () => phase() === "waiting" ? CirclePause : phase() === "queued" ? Clock3 : CircleX
      const detail = () => {
        const run = r()
        if (run.endedAt) return `${age(p.now - run.endedAt)} ago`
        if (run.reason === "signal") {
          const at = deadline(run.wakeAt)
          return at ? `Due ${at > p.now + 86400e6 ? dateTime(at) : time(at)}` : ""
        }
        if (run.phaseSince) return `${age(p.now - run.phaseSince)} waiting`
      }
      const subtitle = createMemo(() => {
        const suffix = detail()
        return suffix ? `${item().note} · ${suffix}` : item().note
      })
      return <a class="home-alert" href={item().queues ? "#@cluster/queues" : runHref(r().id)} title={`${r().id} · ${subtitle()}`}>
        <span class={`home-tile ${phase()}`}><Show when={Icon()} keyed>{Glyph => <Glyph />}</Show></span>
        <span><PipelineName run={r()} /><small>{subtitle()}</small></span>
        <span class="home-jump"><span>{item().action}</span><ArrowRight /></span>
      </a>
    }}</For>
  </section>
}

function Chart(p: { project: string; runs: Run[] }) {
  const [hours, setHours] = createSignal(24)
  const [hover, setHover] = createSignal<number>()
  const query = liveQuery<Activity>(
    () => `/api/overview/activity?${new URLSearchParams({ hours: String(hours()), project: p.project })}`,
    () => p.runs.filter(r => r.endedAt).map(r => r.id).join("\n"), 60_000, 3000)
  const total = (b: Bucket) => b.passed + b.failed + b.canceled
  const bars = createMemo(() => query.result()?.series || [])
  const sum = createMemo(() => bars().reduce((s, b) => ({
    passed: s.passed + b.passed, failed: s.failed + b.failed, canceled: s.canceled + b.canceled,
  }), { passed: 0, failed: 0, canceled: 0 }))
  const peak = () => Math.max(1, ...bars().map(total))
  const rate = () => sum().passed / (sum().passed + sum().failed)
  const stamp = (fraction: number) => {
    const d = query.result()!
    const date = new Date((d.from + (d.to - d.from) * fraction) / 1000)
    return hours() === 168 ? date.toLocaleDateString(undefined, { weekday: "short" }) :
      date.toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit" })
  }
  const describe = (i: number, b: Bucket) =>
    `${stamp(i / bars().length)}–${stamp((i + 1) / bars().length)} · ${b.passed} passed · ${b.failed} failed` +
    (b.canceled ? ` · ${b.canceled} canceled` : "")
  return <section class="sheet home-chart">
    <div class="home-row"><h2 title="Top-level catalog runs by completion time">Run activity</h2>
      <label class="home-picker">{periods.find(([h]) => h === hours())![1]}<ChevronDown />
        <select aria-label="Activity time range" value={hours()} onChange={e => { setHours(+e.currentTarget.value); setHover() }}>
          <For each={periods}>{([h, name]) => <option value={h}>{name}</option>}</For>
        </select>
      </label>
    </div>
    <Show when={!query.failed()} fallback={<p>Activity unavailable. <button class="link" onClick={query.retry}>Retry</button></p>}>
      <Show when={query.result()} fallback={<p>Loading activity…</p>}>
        <div class="home-totals"><strong>{total(sum()).toLocaleString()}</strong> completed
          <Show when={Number.isFinite(rate())}>
            <span title="Passed out of passed and failed pipeline runs"><CircleCheck />{+(rate() * 100).toFixed(1)}% passed</span>
          </Show>
        </div>
        <Show when={total(sum())} fallback={<div class="home-clear">No pipeline runs completed in this period.</div>}>
          <div class="home-plot" onMouseLeave={() => setHover()}>
            <For each={bars()} keyed={false}>{(b, i) => <div class="home-bar" role="img" aria-label={describe(i, b())}
              tabindex={hover() === i || hover() == null && i === 0 ? 0 : -1}
              onMouseEnter={() => setHover(i)} onFocus={() => setHover(i)} onBlur={() => setHover()}
              onKeyDown={e => {
                if (e.key === "ArrowRight") (e.currentTarget.nextElementSibling as HTMLElement)?.focus()
                if (e.key === "ArrowLeft") (e.currentTarget.previousElementSibling as HTMLElement)?.focus()
              }}>
              <span style={{ height: `${100 * total(b()) / peak()}%` }}>
                <Show when={b().failed}><i style={{ height: `${100 * b().failed / total(b())}%` }} /></Show>
                <Show when={b().canceled}><i class="canceled" style={{ height: `${100 * b().canceled / total(b())}%` }} /></Show>
              </span>
            </div>}</For>
            <Show when={hover() != null && bars()[hover()!]}>{b =>
              <div class="home-tip" style={{ left: `clamp(115px, ${100 * (hover()! + .5) / bars().length}%, 100% - 115px)` }}>
                {describe(hover()!, b())}
              </div>
            }</Show>
          </div>
          <div class="home-axis"><For each={hours() === 168 ? [0, 1/7, 2/7, 3/7, 4/7, 5/7, 6/7, 1] : [0, .25, .5, .75, 1]}>
            {fraction => <span>{stamp(fraction)}</span>}
          </For></div>
        </Show>
      </Show>
    </Show>
  </section>
}

function LocalAccess() {
  const key = "nebula.keepLocal"
  const [hidden, hide] = createSignal(() => {
    try { return localStorage.getItem(key) === "yes" } catch { return false }
  })
  function dismiss() {
    hide(true)
    try { localStorage.setItem(key, "yes") } catch { /* Optional preference. */ }
  }
  return <Show when={!hidden()}>
    <section class="sheet local-access">
      <span class="glyph"><ShieldCheck /></span>
      <div>
        <h2>Trusted local mode</h2>
        <p>Anyone who can reach this coordinator has administrator access. Set up sign-in to manage users and teams.</p>
      </div>
      <button onClick={dismiss}>Keep local</button>
      <a class="launch-link" href="#@access/setup">Enable sign-in <ArrowRight /></a>
    </section>
  </Show>
}

function RecentRow(p: { run: Run; info?: RunLabel; now: number }) {
  // Stable visual distinction for arbitrary project names, without a project registry.
  const color = () => [...(p.run.project || "")].reduce((n, c) => (n * 31 + c.charCodeAt(0)) % 5, 0)
  const source = () => p.info?.source && sources[p.info.source]
  const activity = () => {
    if (p.run.canceling) return "Cancel requested"
    if (p.run.executing && !p.run.queued) return `${count(p.run.executing, "step")} executing`
    if (p.run.reason === "signal" && p.info?.signal) return `Awaiting “${p.info.signal}”`
    if (p.run.status === "failed") return p.run.version ? failureNote(p.info) : "Launch failed"
    if (p.run.status === "passed") return p.info?.passed ? `${count(p.info.passed, "step")} passed` : "Completed"
    if (p.run.status === "canceled") return "Run canceled"
    if (p.run.status === "interrupted") return "Heartbeat lost"
    return runNote(p.run) || "—"
  }
  return <a class="home-run" href={runHref(p.run.id)} title={`${p.run.id} · ${activity()}`}>
    <span class="home-identity"><span class="home-project" data-color={color()}><Workflow /></span><PipelineName run={p.run} /></span>
    <Status value={runPhase(p.run)} badge />
    <span class="home-note">{activity()}</span>
    <span class="home-source"><Show when={source()} keyed fallback="—">{Icon => <><Icon />{label(p.info!.source!)}</>}</Show></span>
    <time datetime={p.run.startedAt ? new Date(p.run.startedAt / 1000).toISOString() : undefined}
      title={p.run.startedAt ? dateTime(p.run.startedAt) : undefined}>{p.run.startedAt ? `${age(p.now - p.run.startedAt)} ago` : "—"}</time>
    <span class="home-elapsed">{elapsed(p.run, p.now)}</span>
    <ChevronRight />
  </a>
}

export default function Overview(p: Props) {
  const [project, select] = createSignal("")
  const [phase, choose] = createSignal("")
  const [expanded, expand] = createSignal(false)
  const [launch, open] = createSignal(false)
  const projects = createMemo(() => [...new Set(p.catalog.pipelines.map(pipe => pipe.project))].sort())
  const runnable = createMemo(() => p.catalog.pipelines.filter(pipe =>
    (!project() || project() === pipe.project) && canRun(pipe, p.admin)))
  const pager = createPager()
  function filter(value: string) {
    pager.reset()
    choose(value)
  }
  const url = createMemo(() => {
    const params = pager.params()
    params.set("limit", expanded() ? "50" : "7")
    if (project()) params.set("project", project())
    if (phase() === "active") params.set("status", "active")
    else if (phase()) params.set("phase", phase())
    return `/api/overview?${params}`
  })
  const live = liveQuery<Snapshot>(url, () => JSON.stringify(p.runs.map(r =>
    [r.id, runPhase(r), r.reason, r.executing, r.queued, r.canceling, r.wakeAt])), 10_000)
  // Paging or filtering the table does not invalidate the project totals.
  const summary = createMemo(() => {
    const latest = live.latest()
    if (latest && (new URL(latest.path, location.href).searchParams.get("project") || "") === project()) return latest.data
  })
  const now = () => Math.max(p.now, summary()?.at || 0)
  return <div class="catalog scroll home">
    <div class="catalog-body">
      <div class="catalog-title">
        <h1>Overview</h1>
        <label class="home-picker home-filter"><Folder /><span>{project() || "All projects"}</span><ChevronDown />
          <select aria-label="Project" value={project()} onChange={e => { select(e.currentTarget.value); filter("") }}>
            <option value="">All projects</option>
            <For each={projects()}>{v => <option>{v}</option>}</For>
          </select>
        </label>
        <Show when={runnable().length} fallback={<a class="primary" href={project() ? `#@pipelines/${project()}` : "#@pipelines"}>Browse pipelines</a>}>
          <button class="primary" aria-haspopup="dialog" onClick={() => open(true)}><Play />Run pipeline</button>
        </Show>
      </div>
      <Show when={launch()}><Launcher pipelines={runnable()} close={() => open(false)} /></Show>
      <Show when={p.local}><LocalAccess /></Show>
      <For each={p.catalog.diagnostics}>{message => <div role="alert" class="error">{message}</div>}</For>
      <Show when={live.failed()}><div role="alert" class="error">Overview unavailable. <button onClick={live.retry}>Retry</button></div></Show>
      <Show when={summary()} fallback={!live.failed() && <div role="status" class="missing">Loading runs…</div>}>{data =>
        <Pulse data={data()} project={project()} phase={phase()} filter={filter} now={now()} />
      }</Show>
      <div class="home-grid">
        <Show when={summary()} fallback={<section class="sheet"><h2>Needs attention</h2><p>{live.failed() ? "Unavailable" : "Loading…"}</p></section>}>{data =>
          <Attention data={data()} admin={p.admin} now={now()} />
        }</Show>
        <Chart project={project()} runs={p.runs} />
      </div>
      <section class="sheet home-recent" aria-busy={!live.result() && !live.failed() ? "true" : "false"}>
        <div class="home-row"><h2>{expanded() ? "All runs" : "Recent runs"}</h2>
          <label class="home-picker"><ListFilter />{phase() ? label(phase()) : "All statuses"}<ChevronDown />
            <select aria-label="Filter by status" value={phase()} onChange={e => filter(e.currentTarget.value)}>
              <option value="">All statuses</option>
              <For each={statuses}>{v => <option value={v}>{label(v)}</option>}</For>
            </select>
          </label>
          <button class="link" aria-expanded={expanded() ? "true" : "false"} onClick={() => { pager.reset(); expand(!expanded()) }}>
            {expanded() ? "Show fewer" : "View all"}<ArrowRight />
          </button>
        </div>
        <Show when={live.result()}>{data => <>
          <Show when={data().runs.length}>
            <div class="home-run home-columns"><span>Pipeline</span><span>Status</span><span class="home-note">Activity</span>
              <span class="home-source">Trigger</span><span>Started</span><span>Elapsed</span></div>
          </Show>
          <For each={data().runs} keyed={run => run.id} fallback={<div class="missing">
            <Show when={phase()} fallback={<>No runs yet. <a class="link" href="#@pipelines">Browse pipelines</a> to get started.</>}>
              No matching runs. <button class="link" onClick={() => filter("")}>Clear filter</button>
            </Show>
          </div>}>{r => <RecentRow run={r()} info={data().labels?.[r().id]} now={now()} />}</For>
          <Show when={expanded()}><Pager pager={pager} next={data().next} /></Show>
        </>}</Show>
      </section>
    </div>
  </div>
}
