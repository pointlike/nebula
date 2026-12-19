import { createMemo, createSignal, For, Show } from "solid-js"
import {
  Activity, ArrowRight, CalendarClock, ChevronRight, CircleCheck, CirclePause, CodeXml, GitBranch,
  Inbox, Radio, Rss, Search, Timer, TriangleAlert, Webhook, Workflow, X,
} from "@lucide/solid"
import { Badge, Metric } from "../cluster/ui"
import { key, short } from "../catalog"
import { age, dateTime, label, runPhase, Status } from "../model"
import { auth, kinds, type Delivery, type Source, type Trigger } from "../trigger"
import { Outcome } from "./Activity"
import { live } from "./live"
import { activity } from "./routes"
import type { Item, Summary, View } from "./types"

type Props = View & { summary?: Summary; phases: Map<string, string> }

const local = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit", second: "2-digit" })
export const stamp = (at: number) => local.format(at / 1000)
export const ago = (at: number, now: number) => now - at < 60e6 ? "Just now" : age(now - at) + " ago"
const status = (item: Item, issue: string) => item.paused ? "Paused" : issue ? "Issue" : "Active"

export function condition(t: Trigger) {
  switch (t.kind) {
    case "interval": return `Every ${t.every}`
    case "cron": {
      const [m, h, date, month, day] = t.cron!.trim().split(/\s+/)
      const days = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"]
      const when = day === "*" ? "Daily" : day === "1-5" ? "Weekdays" : days[+day]
      const simple = date === "*" && month === "*" && when && /^\d+$/.test(m) && /^\d+$/.test(h)
      const at = simple ? `${when} at ${h.padStart(2, "0")}:${m.padStart(2, "0")}` : t.cron
      return `${at} · ${t.timezone || "UTC"}`
    }
    case "completion": return `${t.source} · ${t.event === "success" ? "On success" : "On completion"}`
    case "subscription": return `${t.stream} · ${t.event}`
    case "webhook": return `Webhook · ${auth[t.authentication || "bearer"]}`
    default: {
      const event = t.event === "pull_request" ? t.kind === "gitlab" ? "Merge request" : "Pull request" : t.event === "tag" ? "Tag" : "Push"
      const patterns = t.event === "tag" ? t.tags : t.branches
      return `${t.kind === "github" ? "GitHub" : "GitLab"} · ${event}${patterns?.length ? " → " + patterns.join(", ") : ""}`
    }
  }
}

const icons = {
  cron: [CalendarClock, "violet"], interval: [Timer, "violet"], webhook: [Webhook, "amber"],
  subscription: [Rss, "blue"], completion: [Workflow, "violet"], github: [GitBranch, "green"],
  gitlab: [GitBranch, "green"], external: [Radio, "blue"],
} as const

export function Tile(p: { item: Item }) {
  const Icon = () => icons[p.item.kind][0]
  return <span class="cx-tile" data-tone={icons[p.item.kind][1]}><Show when={Icon()} keyed>{Glyph => <Glyph />}</Show></span>
}

export function State(p: { item: Item; issue: string }) {
  return <Badge tone={p.item.paused ? "amber" : p.issue ? "red" : "green"}>{status(p.item, p.issue)}</Badge>
}

export function LastDelivery(p: { entry: Delivery; phase?: string; now: number }) {
  return <span class="au-stack">
    <Show when={p.entry.status === "submitted" && p.phase} fallback={<Outcome status={p.entry.status} />}>
      {phase => <Status value={phase()} badge />}
    </Show>
    <span title={dateTime(p.entry.receivedAt)}>{p.phase && p.entry.status === "submitted" ? "Submitted · " : ""}{ago(p.entry.receivedAt, p.now)}</span>
  </span>
}

function TriggerRow(p: Props & { item: Trigger }) {
  const t = p.item
  const last = () => p.summary?.triggers[t.id]?.latest
  const at = () => !t.paused && t.nextAt
  return <a class="cx-row" href={p.inspect("trigger", t.id)}
    aria-current={p.query.get("inspect") === "trigger:" + t.id ? "true" : undefined}>
    <span class="au-name">
      <Tile item={t} />
      <span class="au-stack">
        <strong>{t.name}<Show when={t.owner === "code"}><span title="Managed in nebula.ts"><CodeXml aria-label="Code managed" /></span></Show></strong>
        <span>{condition(t)}</span>
      </span>
    </span>
    <span class="au-stack au-target">{key(t)}<span title={t.revision}>{t.revision ? `Pinned · ${short(t.revision)}` : "Follow current"}</span></span>
    <State item={t} issue={p.issue(t)} />
    <span class="au-latest"><Show when={last()} fallback={p.summary ? "No deliveries" : "—"}>{d =>
      <LastDelivery entry={d()} phase={p.phases.get(d().run || "") || d().runStatus} now={p.now} />
    }</Show></span>
    <span class="au-next"><Show when={at()} fallback="—">{next =>
      <span class="au-stack">{next() <= p.now ? "Due" : `In ${age(next() - p.now)}`}<span title={dateTime(next())}>{stamp(next())}</span></span>
    }</Show></span>
    <ChevronRight />
  </a>
}

function SourceRow(p: Props & { item: Source }) {
  const s = p.item
  const latest = () => p.summary?.sources[s.id]?.latest
  const routes = createMemo(() => {
    const n = s.subscriptions?.length || 0, m = Object.keys(s.signals || {}).length
    return [n && `${n} trigger${n === 1 ? "" : "s"}`, m && `${m} signal${m === 1 ? "" : "s"}`].filter(Boolean).join(" · ") || "No routes"
  })
  return <a class="cx-row" href={p.inspect("source", s.id)}>
    <span class="au-name"><Tile item={s} />
      <span class="au-stack"><strong>{s.name}</strong><span>{s.project} · {s.provider || label(s.kind)}</span></span>
    </span>
    <span class="au-stack au-target">{routes()}<span>{s.events?.join(", ") || "Any event"}</span></span>
    <State item={s} issue={p.issue(s)} />
    <span class="au-latest"><Show when={latest()} fallback={p.summary ? "No events" : "—"}>{e =>
      <span class="au-stack">{ago(e().receivedAt, p.now)}<span>{e().id}</span></span>
    }</Show></span>
    <span class="au-next">{s.pending ? <Badge tone="amber">{s.pending} pending</Badge> : "—"}</span>
    <ChevronRight />
  </a>
}

export function Inventory(p: View) {
  const sources = p.page === "sources"
  const summary = live<Summary>(() => "/api/automation/summary", () => p.revision)
  const phases = createMemo(() => new Map(p.runs.map(r => [r.id, runPhase(r)])))
  const project = createMemo(() => p.pipe?.project || p.query.get("project") || "")
  const prefix = sources ? "source" : "trigger"
  const field = (name: string) => p.query.get(prefix + name) || ""
  const filters = (state: string) => ({
    [prefix + "State"]: state, [prefix + "Search"]: "", [prefix + "Kind"]: "", triggerOwner: "", inspect: "",
  })
  const all = () => sources ? p.sources : p.triggers
  const projects = createMemo(() => [...new Set(all().map(i => i.project))].sort())
  const items = createMemo(() => all().filter(i => (!project() || i.project === project()) &&
    (!p.pipe || "pipeline" in i && key(i) === key(p.pipe))))
  const count = (state: string) => items().filter(i => status(i, p.issue(i)) === state).length
  const total = createMemo(() => {
    const counts = sources ? summary.data()?.sources : summary.data()?.triggers
    return counts && items().reduce((n, item) => n + (counts[item.id]?.count || 0), 0)
  })
  const waiting = createMemo(() => items().reduce((n, s) => n + ("pending" in s ? s.pending : 0), 0))
  const filtered = createMemo(() => {
    const term = field("Search").trim().toLowerCase()
    return items().filter(i => {
      if (field("State") === "Pending" ? !("pending" in i && i.pending) : field("State") && status(i, p.issue(i)) !== field("State")) return false
      if (field("Kind") && i.kind !== field("Kind")) return false
      if ("pipeline" in i && field("Owner") && i.owner !== field("Owner")) return false
      if (!term) return true
      const extra = "pipeline" in i ? [key(i), i.repository, condition(i), kinds[i.kind], i.event] : [i.provider, i.events, Object.keys(i.signals || {})]
      return [i.name, i.project, i.id, i.kind, ...extra].join(" ").toLowerCase().includes(term)
    })
  })
  const [limit, setLimit] = createSignal(100)
  const choose = (state: string) => { location.hash = p.href(filters(field("State") === state ? "" : state)) }
  const types = Object.entries(sources ? { external: "External", webhook: "Webhook" } : kinds)
  function change(name: string, value: string) {
    setLimit(100)
    location.replace(p.href({ [name]: value, inspect: "" }))
  }
  return <>
    <div class="cx-metrics">
      <Metric icon={CircleCheck} tone="green" label="Active" value={count("Active")} note={sources ? "Receiving events" : "Ready to run"}
        active={field("State") === "Active"} onClick={() => choose("Active")} />
      <Show when={!sources}><Metric icon={CirclePause} tone="amber" label="Paused" value={count("Paused")} note="Manually paused"
        active={field("State") === "Paused"} onClick={() => choose("Paused")} /></Show>
      <Metric icon={TriangleAlert} tone="red" label="Issues" value={count("Issue")} note="Needs attention"
        active={field("State") === "Issue"} onClick={() => choose("Issue")} />
      <Metric icon={Activity} label={sources ? "Events" : "Deliveries"} value={total() ?? '—'} note="Last 24 hours"
        onClick={() => location.hash = sources ? p.href({ detail: "", events: "day", inspect: "" }) :
          p.href({ ...activity(), project: project() || "", activityPipeline: p.pipe?.pipeline || "", activityScope: "deliveries" }, "activity")} />
      <Show when={sources}><Metric icon={Inbox} tone="amber" label="Pending" value={waiting()} note="Awaiting capacity"
        active={field("State") === "Pending"} onClick={() => choose("Pending")} /></Show>
    </div>
    <div class="catalog-tools au-search">
      <label class="search"><Search />
        <input aria-label={"Search " + prefix + "s"} placeholder={`Search ${prefix}s…`} value={field("Search")}
          onInput={e => change(prefix + "Search", e.currentTarget.value)} />
        <Show when={field("Search")}><button class="icon" aria-label="Clear search" onClick={() => change(prefix + "Search", "")}><X /></button></Show>
      </label>
      <Show when={!p.pipe}><select aria-label="Project" value={project()} onChange={e => change("project", e.currentTarget.value)}>
        <option value="">All projects</option>
        <Show when={project() && !projects().includes(project())}><option>{project()}</option></Show>
        <For each={projects()}>{id => <option>{id}</option>}</For>
      </select></Show>
      <select aria-label="Type" value={field("Kind")} onChange={e => change(prefix + "Kind", e.currentTarget.value)}>
        <option value="">All types</option>
        <For each={types}>{([id,name]) => <option value={id}>{name}</option>}</For>
      </select>
      <select aria-label="Status" value={field("State")} onChange={e => change(prefix + "State", e.currentTarget.value)}>
        <option value="">All statuses</option>
        <option>Active</option><option>Paused</option><option>Issue</option>
        <Show when={sources}><option>Pending</option></Show>
      </select>
      <Show when={!sources}>
        <select aria-label="Owner" value={field("Owner")} onChange={e => change("triggerOwner", e.currentTarget.value)}>
          <option value="">All owners</option><option value="dashboard">Dashboard</option><option value="code">Code</option>
        </select>
      </Show>
    </div>
    <Show when={summary.error()}><p role="alert" class="error">{summary.error()} <button class="link" onClick={summary.refresh}>Retry</button></p></Show>
    <div class="cx-table au-inventory">
      <div class="cx-head"><span>{sources ? "Source" : "Trigger"}</span><span>{sources ? "Routes" : "Target pipeline"}</span>
        <span>Status</span><span>{sources ? "Last event" : "Last activity"}</span><span>{sources ? "Backlog" : "Next run"}</span></div>
      <For each={filtered().slice(0, limit())} fallback={<div class="au-empty"><Show when={all().length} fallback={sources ? "Declare a source in nebula.ts and publish your project." :
          p.catalog.pipelines.length ? "Create a trigger here or publish one in nebula.ts." : "Publish a pipeline before creating a trigger."}>
          No matching {prefix}s.
          <a class="link" href={p.href({ ...filters(""), project: "" })}>Clear filters <ArrowRight /></a>
        </Show></div>}>{item =>
        "pipeline" in item ? <TriggerRow {...p} summary={summary.data()} phases={phases()} item={item} /> : <SourceRow {...p} summary={summary.data()} phases={phases()} item={item} />
      }</For>
    </div>
    <p class="hint au-count">{Math.min(limit(), filtered().length)} of {items().length} {prefix}s
      <Show when={filtered().length > limit()}><button class="link" onClick={() => setLimit(n => n + 100)}>Show more</button></Show>
    </p>
  </>
}
