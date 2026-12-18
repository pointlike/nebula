import { createMemo, createSignal, For, onSettled, Show } from "solid-js"
import { ArrowRight, ChevronRight, Clock3, Folder, Server, ShieldCheck, Workflow } from "@lucide/solid"
import { type Catalog } from "./catalog"
import { dateTime, elapsed, label, request, type Run, runHref, runPhase, time } from "./model"
import { RunBadge } from "./RunPhase"
import { createQuery } from "./query"
import "./overview.css"

type Props = { catalog: Catalog; runs: Run[]; hasMore: boolean; now: number; admin: boolean; local: boolean }
type System = {
  live?: { agents: number; running: number; ready: number; at: number }
  alerts?: { message: string }[]
}

function Fleet() {
  // Only the live totals are needed. Don't download the full agent inventory
  // or a day's worth of telemetry to render the landing page.
  const snapshot = createQuery(() => true, () => {
    const to = Date.now() * 1000
    return request<System>(`/api/insights/system?from=${to - 60e6}&to=${to}`)
  })
  onSettled(() => {
    const id = setInterval(() => {
      if (!document.hidden && !snapshot.loading) void snapshot.refetch()
    }, 15000)
    return () => clearInterval(id)
  })
  return <section class="sheet fleet-summary">
    <h2><Server />Fleet<a href="#@cluster">Agents <ArrowRight /></a></h2>
    <Show when={!snapshot.error && snapshot.data?.live} fallback={
      <Show when={!snapshot.loading} fallback={<p>Loading fleet…</p>}>
        <p>Fleet unavailable. <button class="link" onClick={() => void snapshot.refetch()}>Retry</button></p>
      </Show>
    }>{live => <>
      <dl>
        <div><dt>Agents</dt><dd>{live().agents}</dd></div>
        <div><dt>Running</dt><dd>{live().running}</dd></div>
        <div><dt>Ready</dt><dd>{live().ready}</dd></div>
      </dl>
      <a class="fleet-sample" href="#@insights/system">
        <Show when={!snapshot.error && snapshot.data?.alerts?.[0]} fallback={<>System metrics · {time(live().at)}</>}>
          {alert => <span>{alert().message}</span>}
        </Show>
        <ChevronRight />
      </a>
    </>}</Show>
  </section>
}

function Projects(p: { catalog: Catalog }) {
  const groups = createMemo(() => {
    const counts = new Map<string, number>()
    for (const pipe of p.catalog.pipelines) {
      if (pipe.state !== "archived") counts.set(pipe.project, (counts.get(pipe.project) ?? 0) + 1)
    }
    return [...counts].sort(([a], [b]) => a.localeCompare(b))
  })
  return <section class="sheet home-projects">
    <h2><Folder />Projects <small>{groups().length}</small></h2>
    <For each={groups().slice(0, 8)} fallback={<p>No projects to show.</p>}>
      {([name, count]) => <a href={`#@pipelines/${name}`}>
        <strong>{name}</strong><span>{count} {count === 1 ? "pipeline" : "pipelines"}</span><ChevronRight />
      </a>}
    </For>
    <Show when={groups().length > 8}><a class="link" href="#@pipelines">View all projects <ArrowRight /></a></Show>
  </section>
}

const active = ["queued", "running", "waiting"]
const filters = [
  { label: "All", match: () => true },
  { label: "Active", match: (r: Run) => active.includes(runPhase(r)) },
  ...active.map(phase => ({ label: label(phase), match: (r: Run) => runPhase(r) === phase })),
  { label: "Issues", match: (r: Run) => runPhase(r) === "failed" || runPhase(r) === "interrupted" },
]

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

export default function Overview(p: Props) {
  const [filter, choose] = createSignal(filters[0])
  const [expanded, expand] = createSignal(false)
  const matching = createMemo(() => p.runs.filter(filter().match))
  const visible = () => expanded() ? matching() : matching().slice(0, 10)
  return <div class="catalog scroll home">
    <div class="catalog-body">
      <div class="catalog-title">
        <h1>Overview</h1>
        <a class="primary" href="#@pipelines"><Workflow />Browse pipelines</a>
      </div>
      <Show when={p.local}><LocalAccess /></Show>
      <For each={p.catalog.diagnostics}>{message => <div role="alert" class="error">{message}</div>}</For>
      <div class="home-grid">
        <section class="sheet activity-list">
          <div class="activity-head">
            <h2>Recent runs</h2>
            <div role="group" aria-label="Filter recent runs">
              <For each={filters}>{option =>
                <button aria-pressed={option === filter() ? "true" : "false"} onClick={() => { choose(option); expand(false) }}>
                  {option.label} <span>{p.runs.filter(option.match).length}</span>
                </button>
              }</For>
            </div>
          </div>
          <Show when={p.hasMore}><p>Based on the latest {p.runs.length} runs.</p></Show>
          <For each={visible()} fallback={<div class="missing">
            <Show when={p.runs.length} fallback={<>No runs yet. <a class="link" href="#@pipelines">Browse pipelines</a> to get started.</>}>
              No {filter().label === "Issues" ? "failed or interrupted" : filter().label.toLowerCase()} runs in recent history.
            </Show>
          </div>}>{run =>
            <a class="activity-item" href={runHref(run.id)}>
              <div>
                <strong>{run.project && `${run.project} / `}{run.pipeline || run.name || run.id}</strong>
                <code title={run.id}>{run.id}</code>
              </div>
              <RunBadge run={run} />
              <span class="activity-time"><Clock3 />{elapsed(run, run.endedAt ?? p.now)}</span>
              <time datetime={run.startedAt ? new Date(run.startedAt / 1000).toISOString() : undefined}>{run.startedAt ? dateTime(run.startedAt) : "—"}</time>
              <ChevronRight />
            </a>
          }</For>
          <Show when={matching().length > 10}>
            <button class="activity-more link" aria-expanded={expanded() ? "true" : "false"} onClick={() => expand(!expanded())}>
              {expanded() ? "Show fewer runs" : `Show ${matching().length - 10} more`}
            </button>
          </Show>
        </section>
        <div class="home-side">
          <Show when={p.admin}><Fleet /></Show>
          <Projects catalog={p.catalog} />
        </div>
      </div>
    </div>
  </div>
}
