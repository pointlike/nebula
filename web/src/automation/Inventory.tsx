import { createMemo, createSignal, For, onSettled, Show } from "solid-js"
import {
  ArrowRight, CalendarClock, ChevronDown, ChevronLeft, ChevronRight, CodeXml, GitBranch, ListFilter,
  Pencil, Plus, Radio, Rss, Search, Timer, Webhook, Workflow, X,
} from "@lucide/solid"
import { key, short } from "../catalog"
import { Badge } from "../cluster/ui"
import { ListHeading } from "../ListPage"
import { age, dateTime, label, runPhase, Status } from "../model"
import { editable, type Delivery, type Source, type Trigger } from "../trigger"
import { Outcome } from "./Activity"
import { condition, filterItems, inventoryPage, sourceRoutes, sourceTypes, state, triggerTypes } from "./listing"
import { live } from "./live"
import { activity } from "./routes"
import type { Item, Summary, View } from "./types"
import "./inventory.css"

const local = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit", second: "2-digit" })
export const stamp = (at: number) => local.format(at / 1000)
export const ago = (at: number, now: number) => now - at < 60e6 ? "Just now" : age(now - at) + " ago"

const icons = {
  cron: [CalendarClock, "violet"], interval: [Timer, "violet"], webhook: [Webhook, "amber"],
  subscription: [Rss, "blue"], completion: [Workflow, "neutral"], github: [GitBranch, "green"],
  gitlab: [GitBranch, "green"], external: [Radio, "blue"],
} as const

export function Tile(p: { item: Item }) {
  return <span class="au-glyph" data-tone={icons[p.item.kind][1]} aria-hidden="true">
    <Show when={icons[p.item.kind][0]} keyed>{Icon => <Icon />}</Show>
  </span>
}

export function State(p: { item: Item; issue: string }) {
  return <Badge tone={p.item.paused ? "amber" : p.issue ? "red" : "green"}>{state(p.item, p.issue)}</Badge>
}

export function LastDelivery(p: { entry: Delivery; phase?: string; now: number }) {
  return <span class="au-stack">
    <Show when={p.entry.status === "submitted" && p.phase} fallback={<Outcome status={p.entry.status} />}>
      {phase => <Status value={phase()} badge />}
    </Show>
    <span class="au-received" title={dateTime(p.entry.receivedAt)}>
      {ago(p.entry.receivedAt, p.now)}<Show when={p.entry.run}>{id => <span> · {id()}</span>}</Show>
    </span>
  </span>
}

const tabs = ["triggers", "sources", "upcoming", "activity"] as const

export function AutomationNav(p: View) {
  const current = () => p.page === "edit" ? "triggers" : p.page
  return <nav class="subnav au-tabs" aria-label="Automation views">
    <For each={tabs}>{id =>
      <a href={p.href({ inspect: "", detail: "" }, id)} aria-current={current() === id ? "page" : undefined}>{label(id)}</a>
    }</For>
  </nav>
}

export function NewTrigger(p: View) {
  return <a class="primary header-action" aria-haspopup="dialog" title="New trigger" aria-label="New trigger"
    href={p.href({ trigger: "", inspect: "" }, "edit")}><Plus /><span>New trigger</span></a>
}

type RowProps = {
  view: View; summary?: Summary; phases: Map<string, string>; triggers: Map<string, Trigger>
}

function TriggerCells(p: RowProps & { item: Trigger; issue: string }) {
  const t = p.item
  const recent = () => p.summary?.triggers[t.id]
  const at = () => !t.paused && !p.issue && t.nextAt
  return <>
    <a class="au-target au-stack" title={`${key(t)} · ${t.revision || "Follow current"}`} href={p.view.inspect("pipeline", key(t))}>
      <span class="au-path"><span>{t.project}</span><i>/</i><b>{t.pipeline}</b></span>
      <span>{t.revision ? `Pinned · ${short(t.revision)}` : "Follow current"}</span>
    </a>
    <Show when={recent()?.latest} fallback={<span class="au-last">{recent() ? "No deliveries" : "—"}</span>}>{d => {
      const run = () => d().status === "submitted" && d().run
      return <a class="au-last" href={p.view.inspect(run() ? "run" : "delivery", run() || d().id)}
        title={run() ? `Open run ${d().run}` : `Inspect delivery ${d().id}`}>
        <LastDelivery entry={d()} phase={p.phases.get(d().run || "") || d().runStatus} now={p.view.now} />
      </a>
    }}</Show>
    <span class="au-extra">
      <Show when={at()} fallback="—">{next =>
        <span class="au-stack" title={dateTime(next())}>
          {next() <= p.view.now ? "Due" : `In ${age(next() - p.view.now)}`}<span>{stamp(next())}</span>
        </span>
      }</Show>
    </span>
  </>
}

function SourceCells(p: RowProps & { item: Source }) {
  const s = p.item
  const recent = () => p.summary?.sources[s.id]
  const routes = createMemo(() => sourceRoutes(s, p.triggers))
  const targets = () => routes().targets.join(", ")
  return <>
    <span class="au-target au-stack" title={[routes().label, targets(), s.events?.join(", ") || "Any event"].filter(Boolean).join(" · ")}>
      <span>{routes().label}</span>
      <span>{targets() || s.events?.join(", ") || "Any event"}</span>
    </span>
    <Show when={recent()?.latest} fallback={
      <span class="au-last">{s.lastReceivedAt ? ago(s.lastReceivedAt, p.view.now) : recent() ? "No events" : "—"}</span>
    }>{e =>
      <a class="au-last au-stack" href={p.view.inspect("event", e().receiptId)}
        title={`${e().id} · ${dateTime(e().receivedAt)}`}>
        {ago(e().receivedAt, p.view.now)}<span>{e().type || e().id}</span>
      </a>
    }</Show>
    <span class="au-extra" data-pending={s.pending > 0 ? "" : undefined}>{s.pending ? `${s.pending} pending` : "—"}</span>
  </>
}

function Row(p: RowProps & { item: Item; refocus: () => void }) {
  const item = p.item
  const name = () => `${item.project}/${item.name}`
  const type = "pipeline" in item ? "trigger" : "source"
  const issue = createMemo(() => p.view.issue(item))
  const description = createMemo(() => "pipeline" in item ? condition(item) : `${item.project} · ${item.provider || label(item.kind)}`)
  async function toggle(button: HTMLButtonElement) {
    await p.view.change(item, item.paused ? "resume" : "pause")
    // An active filter can remove the focused row during reconciliation.
    if (!button.isConnected && document.activeElement === document.body) p.refocus()
  }
  return <li class="au-grid au-row" data-state={state(item, issue())}>
    <a class="au-name" href={p.view.inspect(type, item.id)} title={`${name()} · ${description()}`}
      aria-current={p.view.query.get("inspect") === "trigger:" + item.id ? "true" : undefined}>
      <Tile item={item} />
      <span class="au-stack">
        <strong><span>{item.name}</span>
          <Show when={!editable(item)}><CodeXml aria-label="Managed in nebula.ts" /></Show>
        </strong>
        <span>{description()}<Show when={"pending" in item && item.pending}>{n =>
          <span class="au-waiting"> · {n()} pending</span>
        }</Show></span>
      </span>
    </a>
    {"pipeline" in item ? <TriggerCells {...p} item={item} issue={issue()} /> : <SourceCells {...p} item={item} />}
    <button class="au-switch" role="switch" aria-checked={item.paused ? "false" : "true"}
      aria-label={`Enable ${type} ${name()}`} aria-description={issue() || undefined}
      aria-disabled={p.view.changing() ? "true" : undefined} onClick={e => toggle(e.currentTarget)}
      title={`${item.paused ? "Resume" : "Pause"} ${name()}${issue() ? " · " + issue() : ""}`}>
      <i /><span>{state(item, issue())}</span>
    </button>
    <Show when={editable(item)} fallback={<ChevronRight class="au-chevron" aria-hidden="true" />}>
      <a class="au-edit" aria-haspopup="dialog" aria-label={`Edit trigger ${name()}`} title={`Edit ${name()}`}
        href={p.view.href({ trigger: item.id, from: "list", inspect: "" }, "edit")}><Pencil /></a>
    </Show>
    <Show when={p.view.changeError(item)}>{error => <p role="alert" class="error">{error()}</p>}</Show>
  </li>
}

function SourceSetup() {
  let panel!: HTMLDivElement
  onSettled(() => panel.scrollIntoView({ block: "nearest" }))
  return <div ref={panel} class="au-setup" id="source-setup">
    <strong>Publish sources from nebula.ts</strong>
    <p>List your event source or webhook provider under <code>sources</code> in the project definition.
      Set its <code>secretEnv</code> variable on the coordinator. Keep the secret value out of the project.</p>
    <p>Subscribe a pipeline by calling <code>.on(event, pipeline)</code> on the source under <code>triggers</code>.
      Run <code>nebula publish DIR</code>, then open the source here to copy its endpoint or dry-run an event.</p>
  </div>
}

export function Inventory(p: View) {
  const sources = p.page === "sources"
  const prefix = sources ? "source" : "trigger"
  const title = sources ? "Sources" : "Triggers"
  const [setup, showSetup] = createSignal(false)
  const types = Object.entries(sources ? sourceTypes : triggerTypes)
  const statuses = (["All", "Active", "Paused", "Issue", "Pending"] as const).filter(s => sources || s !== "Pending")
  const summary = live<Summary>(() => p.page !== "edit" && "/api/automation/summary", () => p.revision)
  const phases = createMemo(() => new Map(p.runs.map(r => [r.id, runPhase(r)])))
  const triggers = createMemo(() => new Map(p.triggers.map(t => [t.id, t])))
  const project = createMemo(() => p.pipe?.project || p.query.get("project") || "")
  const all = () => sources ? p.sources : p.triggers
  const projects = createMemo(() => [...new Set([...p.catalog.pipelines, ...p.triggers, ...p.sources].map(i => i.project))].sort())
  const items = createMemo(() => all().filter(i => (!project() || i.project === project()) &&
    (!p.pipe || "pipeline" in i && key(i) === key(p.pipe))))
  const field = (name: string) => createMemo(() => p.query.get(prefix + name) || "")
  const search = field("Search"), kind = field("Kind"), owner = field("Owner"), status = field("State"), requested = field("Page")
  const result = createMemo(() => filterItems(items(), {
    kind: kind(), owner: owner(), status: status(), search: search(),
  }, p.issue, item => {
    if ("pipeline" in item) {
      const d = summary.data()?.triggers[item.id]?.latest
      return [d?.run, d?.status, d?.run && phases().get(d.run) || d?.runStatus].join(" ")
    }
    const e = summary.data()?.sources[item.id]?.latest
    const paths = sourceRoutes(item, triggers()).targets.map(name => `${item.project}/${name}`)
    return [...paths, e?.type, e?.id].join(" ")
  }))
  const page = createMemo(() => inventoryPage(result().rows, Number(requested())))
  const total = createMemo(() => {
    const counts = sources ? summary.data()?.sources : summary.data()?.triggers
    return counts && items().reduce((n, item) => n + (counts[item.id]?.count || 0), 0)
  })
  const waiting = createMemo(() => items().reduce((n, s) => n + ("pending" in s ? s.pending : 0), 0))
  const day = () => sources ? p.href({ detail: "", events: "day", inspect: "" }) :
    p.href({ ...activity(), project: project(), activityPipeline: p.pipe?.pipeline || "", activityScope: "deliveries" }, "activity")
  const href = (patch: Record<string, string>) => p.href({ [prefix + "Page"]: "", inspect: "", ...patch })
  const change = (name: string, value: string) => location.replace(href({ [prefix + name]: value }))
  const reset = () => href({
    project: "", [prefix + "Kind"]: "", [prefix + "Search"]: "", [prefix + "State"]: "", ...!sources && { triggerOwner: "" },
  })
  let input!: HTMLInputElement
  let quick!: HTMLDivElement
  function clearSearch() {
    change("Search", "")
    input.focus()
  }
  function refocus() {
    onSettled(() => quick.querySelector<HTMLButtonElement>('[aria-pressed="true"]')?.focus())
  }
  function turn(offset: number) {
    const next = page().page + offset
    location.hash = href({ [prefix + "Page"]: next > 1 ? String(next) : "" })
    input.focus()
  }

  return <>
    <Show when={p.pipe} fallback={<>
      <ListHeading title={title} project={project()} projects={projects()} onProject={project => location.hash = href({ project })}>
        <Show when={sources} fallback={
          <Show when={p.catalog.pipelines.length}><NewTrigger {...p} /></Show>
        }>
          <button class="launch-link header-action" title="Source setup" aria-label="Source setup"
            aria-expanded={setup() ? "true" : "false"} aria-controls={setup() ? "source-setup" : undefined}
            onClick={() => showSetup(!setup())}><CodeXml /><span>Source setup</span></button>
        </Show>
      </ListHeading>
      <AutomationNav {...p} />
      <Show when={setup()}><SourceSetup /></Show>
    </>}>
      <div class="catalog-title">
        <h2 class="sr-only">Triggers</h2><a class="link" href="#@triggers">All triggers</a>
        <NewTrigger {...p} />
      </div>
    </Show>
    <div class="list-toolbar">
      <div class="au-quick" ref={quick} role="group" aria-label={`Filter ${prefix}s by status`}>
        <For each={statuses}>{value =>
          <button aria-pressed={(status() || "All") === value ? "true" : "false"}
            onClick={() => location.hash = href({ [prefix + "State"]: value === "All" ? "" : value })}>
            {value === "Issue" ? "Issues" : value} <b>{result().counts[value]}</b>
          </button>
        }</For>
      </div>
      <div class="list-tools au-tools">
        <div class="search"><Search />
          <input ref={input} type="search" aria-label={`Search ${prefix}s`} placeholder={`Search ${prefix}s…`}
            aria-description="Press Enter to inspect the first result." value={search()}
            onInput={e => change("Search", e.currentTarget.value)}
            onKeyDown={e => {
              if (e.isComposing) return
              if (e.key === "Escape") clearSearch()
              const first = page().rows[0]
              if (e.key === "Enter" && first) {
                e.preventDefault()
                location.hash = p.inspect(prefix, first.id)
              }
            }} />
          <Show when={search()}><button class="icon" aria-label="Clear search" onClick={clearSearch}><X /></button></Show>
        </div>
        <label class="filter"><ListFilter /><span>{types.find(([id]) => id === kind())?.[1] || "All types"}</span><ChevronDown />
          <select aria-label="Type" value={kind()} onChange={e => change("Kind", e.currentTarget.value)}>
            <option value="">All types</option>
            <For each={types}>{([id,name]) => <option value={id}>{name}</option>}</For>
          </select>
        </label>
        <Show when={!sources}>
          <label class="filter">{owner() ? label(owner()) : "All owners"}<ChevronDown />
            <select aria-label="Owner" value={owner()} onChange={e => change("Owner", e.currentTarget.value)}>
              <option value="">All owners</option><option value="dashboard">Dashboard</option><option value="code">Code</option>
            </select>
          </label>
        </Show>
      </div>
    </div>
    <Show when={summary.error()}><p role="alert" class="error">{summary.error()} <button class="link" onClick={summary.refresh}>Retry</button></p></Show>
    <div class="au-grid au-head" aria-hidden="true">
      <span>{sources ? "Source" : "Trigger"}</span><span>{sources ? "Routes" : "Target pipeline"}</span>
      <span>{sources ? "Last event" : "Last activity"}</span><span>{sources ? "Backlog" : "Next run"}</span><span>Status</span>
    </div>
    <ul class="au-list" aria-label={title}>
      <For each={page().rows} fallback={<li class="au-empty" aria-live="polite"><Show when={search() || kind() || status() || owner() || (!p.pipe && project())} fallback={
        sources ? "Declare a source in nebula.ts and publish your project." :
        p.catalog.pipelines.length ? "Create a trigger here or publish one in nebula.ts." : "Publish a pipeline before creating a trigger."}>
        No matching {prefix}s. <a class="link" href={reset()}>Clear filters <ArrowRight /></a>
      </Show></li>}>{item =>
        <Row view={p} summary={summary.data()} phases={phases()} triggers={triggers()} item={item} refocus={refocus} />
      }</For>
    </ul>
    <footer class="au-footer">
      <span role="status">
        <Show when={page().pages > 1}>{page().start + 1}–{page().start + page().rows.length} of </Show>
        {result().rows.length} {result().rows.length === 1 ? prefix : prefix + "s"}
      </span>
      <a href={day()} title={`Last 24 hours · ${p.pipe ? key(p.pipe) : project() || "All projects"}`}>
        {total() ?? "—"} {sources ? "events" : "deliveries"} · 24h <ArrowRight />
      </a>
      <Show when={sources && waiting()}><span>{waiting()} pending</span></Show>
      <Show when={page().pages > 1}>
        <nav class="au-pager" aria-label={`${prefix} pages`}>
          <button disabled={page().page === 1} onClick={() => turn(-1)}><ChevronLeft />Previous</button>
          Page {page().page} of {page().pages}
          <button disabled={page().page === page().pages} onClick={() => turn(1)}>Next<ChevronRight /></button>
        </nav>
      </Show>
    </footer>
  </>
}
