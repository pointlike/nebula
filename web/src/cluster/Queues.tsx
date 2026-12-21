import { createEffect, createMemo, createSignal, For, Match, Show, Switch } from "solid-js"
import {
  Activity, ArrowRight, ChevronRight, CirclePlay, Layers3, LayoutDashboard,
  ListOrdered, Timer, Workflow,
} from "@lucide/solid"
import { duration, label } from "../model"
import { HeaderActions } from "../PageHeader"
import { agentsHref, executing, queueHref, workHref, type Queue, type Snapshot } from "./types"
import { Badge, Meter, Metric } from "./ui"
import { blockers, queueTotals, recordActivity } from "./queueData"
import { QueueActivity, QueueChart } from "./QueueChart"
import { QueueAction } from "./QueueInspector"
import { ListFilter, listSearch, localPage, Pager, SearchBox } from "./QueueList"
import { Runs, Steps, type QueueView } from "./QueueWork"
import { ConfigWarning, Related, Reload, ResourceActions, ResourceName, ResourceToolbar, type Management } from "./ResourceControls"
import "./queues.css"

export { WorkInspector } from "./QueueInspector"

type Props = QueueView & { admin: Management }
type Detail = Props & { queue: Queue }
const count = (n: number, noun: string) => `${n} ${noun}${n === 1 ? "" : "s"}`
const wait = (now: number, q?: Queue) => duration(q?.oldestAt ? now - q.oldestAt : undefined, true)
const filters = { all: "All queues", active: "Active", paused: "Paused", archived: "Archived", running: "With running steps", queued: "With queued steps" }
type Filter = keyof typeof filters

function QueueStatus(p: { queue: Queue; admin: Management }) {
  const archived = () => p.admin.policy(p.queue.name)?.archived
  return <Badge tone={archived() ? "neutral" : p.queue.paused ? "amber" : "green"}>
    {archived() ? "Archived" : p.queue.paused ? "Paused" : "Active"}
  </Badge>
}

function Inventory(p: Props) {
  const field = listSearch(p.memory, queueHref)
  const [filter, set] = createSignal<Filter>(() => (p.memory.get("queue-filter") as Filter) || "all")
  const queues = () => p.data.queues
  const single = () => queues().length === 1
  const totals = createMemo(() => queueTotals(queues()))
  const history = createMemo<Snapshot["history"]>(previous => recordActivity(
    previous ?? (p.memory.get("queue-activity") as Snapshot["history"] | undefined) ?? [], p.data.at, totals()))
  createEffect(history, points => { p.memory.set("queue-activity", points) })
  const archived = createMemo(() => new Set(Object.entries(p.admin.state()?.config.queues || {})
    .filter(([, q]) => q.archived).map(([name]) => name)))
  const status = () => totals().paused ? "paused" : "active"
  const agents = createMemo(() => {
    const ids = new Set<string>()
    for (const w of p.data.active) if (executing(w) && w.agent) ids.add(w.agent)
    return ids.size
  })
  const live = createMemo(() => {
    const counts = new Map<string, number>()
    for (const run of p.data.runs) counts.set(run.queue, (counts.get(run.queue) || 0) + 1)
    return counts
  })
  const rows = createMemo(() => {
    const key = filter()
    if (key === "all" && !field.term()) return queues()
    const result = queues().filter(q => {
      if (field.term() && !field.matches(`${q.name} ${p.admin.policy(q.name)?.description || ""} ${p.admin.owner(q.name) || ""}`)) return false
      if (key === "archived") return archived().has(q.name)
      if (key === "active") return !q.paused && !archived().has(q.name)
      if (key === "paused") return q.paused
      return key === "all" || (key === "queued" ? q.waiting : q.running) > 0
    })
    if (key === "running") result.sort((a, b) => b.running - a.running)
    if (key === "queued") result.sort((a, b) => b.waiting - a.waiting)
    return result
  })
  const page = localPage(rows, field)
  const active = (key: Filter) => single() ? undefined : filter() === key
  function choose(key: Filter, query = field.query()) {
    field.search(query)
    set(key)
    p.memory.set("queue-filter", key)
  }
  function toggle(key: Filter) {
    if (single() && key !== "all") {
      location.hash = queueHref(queues()[0].name, key === "queued" || key === "running" ? key : "")
      return
    }
    choose(filter() === key ? "all" : key, "")
  }
  function oldest() {
    const q = totals().oldest
    if (q) location.hash = queueHref(q.name, "queued")
    else toggle("queued")
  }
  return <>
    <h1 class="sr-only">Queues</h1>
    <ResourceActions admin={p.admin} />
    <div class="q-activity">
      <div class="q-stats">
        <Metric icon={Layers3} label="Queues" value={queues().length} active={active(status())} onClick={() => toggle(status())}
          note={archived().size ? `${totals().paused} paused · ${archived().size} archived` : `${queues().length - totals().paused} active · ${totals().paused} paused`} />
        <Metric icon={CirclePlay} label="Running steps" tone="blue" value={totals().running}
          note={`On ${count(agents(), "agent")}`} active={active("running")} onClick={() => toggle("running")} />
        <Metric icon={ListOrdered} label="Queued steps" tone="amber" value={totals().queued}
          note={`In ${count(totals().backlogged, "queue")}`} active={active("queued")} onClick={() => toggle("queued")} />
        <Metric icon={Timer} label="Oldest wait" value={wait(p.now, totals().oldest)}
          note={totals().oldest ? `${totals().oldest?.name} queue` : "No steps waiting"} onClick={oldest} />
      </div>
      <QueueActivity history={history()} />
    </div>
    <div class="q-paged">
      <div class="q-bar cx-tools">
        <Show when={queues().length}>
          <SearchBox field={field} placeholder="Search queues" first={page.items().length ? queueHref(page.items()[0].name) : undefined} />
          <ListFilter label="Filter queues" options={filters} value={filter()} choose={choose} />
          <span class="cx-count" role="status">{rows().length}{rows().length !== queues().length ? ` of ${queues().length}` : ""} {queues().length === 1 ? "queue" : "queues"}</span>
        </Show>
        <div class="cluster-actions">
          <Reload admin={p.admin} refresh={p.refresh} />
          <a class="icon" title="System metrics" aria-label="System metrics" href="#@insights/system"><Activity /></a>
        </div>
      </div>
      <Show when={queues().length} fallback={<p class="sheet">No queues configured.</p>}>
        <section class="cx-table q-list" aria-label="Queues">
          <div class="cx-head" aria-hidden="true">
            <span>Queue</span><span>State</span><span title="Runs holding agent slots">Active runs</span>
            <span title="Higher weights give a larger share of available resources">Weight</span>
            <span><i class="q-running" />Running</span><span><i class="q-queued" />Queued</span>
            <span>Oldest wait</span><span>Step volume</span>
          </div>
          <For each={page.items()} keyed={q => q.name} fallback={<div class="q-empty" role="status">No matching queues.
            <button class="link" onClick={() => toggle("all")}>Clear filters</button>
          </div>}>{q => {
            const runs = () => live().get(q().name) || 0
            const limit = () => q().maxConcurrentRuns || "∞"
            return <a class="cx-row" href={queueHref(q().name)} aria-label={`${q().name}, ${archived().has(q().name) ? "archived" : q().paused ? "paused" : "active"}, ${
              q().activeRuns} / ${limit()} active runs, ${runs()} live, weight ${q().weight}, ${q().running} running, ${q().waiting} queued, oldest wait ${wait(p.now, q())}`}>
              <ResourceName admin={p.admin} name={q().name} />
              <QueueStatus queue={q()} admin={p.admin} />
              <span data-label="Active runs" title="Active runs hold agent slots. Live runs include those waiting for admission.">
                <span>{q().activeRuns} / {limit()}</span>
                <Show when={runs() > q().activeRuns}><span class="q-live">{runs()} live</span></Show>
              </span>
              <span data-label="Weight">{q().weight}</span>
              <span data-label="Running"><span><i class="q-running" />{q().running}</span></span>
              <span data-label="Queued" class={q().waiting ? "cx-waiting" : ""}><span><i class="q-queued" />{q().waiting}</span></span>
              <span data-label="Oldest wait">{wait(p.now, q())}</span>
              <span class="q-volume" title={`${q().running} running · ${q().waiting} queued`}>
                <i class="q-running" style={{ width: `${100 * q().running / totals().peak}%` }} />
                <i class="q-queued" style={{ width: `${100 * q().waiting / totals().peak}%` }} />
              </span>
              <ChevronRight />
            </a>
          }}</For>
          <Pager subject="queues" total={rows().length} start={page.start()} move={page.move} />
        </section>
      </Show>
    </div>
    <p class="hint q-volume-note">
      <Show when={queues().length}>Step volume compares running and queued steps across all queues.</Show>
      <a class="link cx-foot" href={agentsHref()}>Agents <ArrowRight /></a>
    </p>
  </>
}

function Scheduling(p: Detail) {
  const reasons = createMemo(() => blockers(p.data.waiting))
  const shown = () => p.data.waiting.length
  return <section class="sheet q-settings">
    <div>
      <h2>Scheduling</h2>
      <dl>
        <div title="A higher weight gives the queue a larger share of available resources.">
          <dt>Queue weight</dt><dd>{p.queue.weight}</dd>
        </div>
        <div><dt>Concurrent run limit</dt><dd>{p.queue.maxConcurrentRuns || "Unlimited"}</dd></div>
      </dl>
    </div>
    <div>
      <h2>Queue blockers <small>{shown()}</small></h2>
      <Show when={shown()}>
        <p class="hint">{shown() < p.data.total ? `Oldest ${shown()} of ${p.data.total} ready steps` : "Ready steps only"}</p>
      </Show>
      <div class="q-blockers">
        <For each={reasons()} keyed={group => group.reason} fallback={<p>No ready steps.</p>}>{group =>
          <a class="q-blocker" href={workHref(group().first, p.tab)} title={`Inspect ${group().first.step}`}
            aria-label={`${label(group().reason)}, ${count(group().count, "step")}. Inspect ${group().first.step}`}>
            <span>{label(group().reason)}</span><Meter used={group().count} total={shown()} tone="amber" />
            <strong>{group().count}</strong><ChevronRight />
          </a>
        }</For>
      </div>
    </div>
  </section>
}

function QueuePage(p: Detail) {
  const live = createMemo(() => p.data.runs.filter(r => r.queue === p.name))
  const active = createMemo(() => p.data.active.filter(w => w.queue === p.name))
  const assigned = createMemo(() => active().filter(w => !executing(w)), { lazy: true })
  const running = createMemo(() => active().filter(executing).sort((a, b) => a.since - b.since), { lazy: true })
  // Both sources are oldest first. An offered lease can precede every
  // ready step, and is still counted in the queue's waiting total.
  const oldest = createMemo(() => [...p.data.waiting.slice(0, 5), ...assigned().slice(0, 5)]
    .sort((a, b) => a.queuedAt - b.queuedAt), { lazy: true })
  return <>
    <h1 class="sr-only">{p.name}</h1>
    <HeaderActions><QueueAction view={p} queue={p.queue} /></HeaderActions>
    <ResourceToolbar admin={p.admin} name={p.name} refresh={p.refresh}>
      <QueueStatus queue={p.queue} admin={p.admin} />
    </ResourceToolbar>
    <nav class="subnav q-tabs" aria-label="Queue">
      <a href={queueHref(p.name)} aria-current={!p.tab ? "page" : undefined}><LayoutDashboard />Overview</a>
      <a href={queueHref(p.name, "queued")} aria-current={p.tab === "queued" ? "page" : undefined}>
        <ListOrdered />Queued <small>{p.queue.waiting}</small>
      </a>
      <a href={queueHref(p.name, "running")} aria-current={p.tab === "running" ? "page" : undefined}>
        <CirclePlay />Running <small>{p.queue.running}</small>
      </a>
      <a href={queueHref(p.name, "runs")} aria-current={p.tab === "runs" ? "page" : undefined}>
        <Workflow />Live runs <small>{live().length}</small>
      </a>
    </nav>
    <Switch>
      <Match when={!p.tab}>
        <div class="q-overview">
          <QueueChart queue={p.queue} history={p.data.history} capacity={p.stale ? undefined : p.data.capacity} />
          <Scheduling {...p} />
          <Steps {...p} kind={p.queue.waiting ? "ready" : "running"} items={p.queue.waiting ? oldest() : running()} />
          <Show when={p.admin.policy(p.name)}><Related admin={p.admin} name={p.name} /></Show>
        </div>
      </Match>
      <Match when={p.tab === "queued"}>
        <Show when={p.data.total || !assigned().length || p.offset}><Steps {...p} kind="ready" items={p.data.waiting} /></Show>
        <Show when={assigned().length}><Steps {...p} kind="assigned" items={assigned()} /></Show>
      </Match>
      <Match when={p.tab === "running"}><Steps {...p} kind="running" items={running()} /></Match>
      <Match when={p.tab === "runs"}><Runs {...p} runs={live()} active={active()} /></Match>
    </Switch>
  </>
}

export function Queues(p: Props) {
  return <div class="q-page">
    <ConfigWarning admin={p.admin} />
    <Show when={p.name} fallback={<Inventory {...p} />}>
      <Show when={p.data.queues.find(q => q.name === p.name)}
        fallback={<p class="missing">Queue unavailable. <a class="link" href={queueHref()}>All queues</a></p>}>
        {queue => <QueuePage {...p} queue={queue()} />}
      </Show>
    </Show>
  </div>
}
