import { createEffect, createMemo, createSignal, For, Match, Show, Switch } from "solid-js"
import { createStore } from "solid-js/store"
import { Tabs } from "@ark-ui/solid/tabs"
import { CalendarClock, ChevronLeft, ChevronRight, GitBranch, History, Pause, Pencil, Play, Plus, Search, Trash2, Webhook, Workflow } from "lucide-solid"
import { href, key, post, short, type Catalog, type Pipeline } from "./catalog"
import { CopyButton, dateTime, label } from "./model"
import { auth, createAction, endpoint, events, hook, kinds, liveList, missed, scheduled, type Trigger } from "./trigger"
import { SchedulePreview, TriggerForm } from "./TriggerForm"
import { Deliveries, DryRun } from "./TriggerEvents"
import "./triggers.css"

const link = (base: string, t: Trigger) => `${base}?id=${encodeURIComponent(t.id)}`
const eventName = (t: Trigger) => t.kind === "gitlab" && t.event === "pull_request" ? "Merge request" : t.event && events[t.event]
const authentication = (t: Trigger) => auth[t.authentication || (t.kind === "github" ? "hmac" : t.kind === "gitlab" ? "token" : "bearer")]

function description(t: Trigger) {
  switch (t.kind) {
    case "cron": return `${t.cron} · ${t.timezone || "UTC"}`
    case "interval": return `Every ${t.every}`
    case "webhook": return authentication(t)
    case "completion": return `${t.source} · ${eventName(t)}`
    default: return `${t.repository || "Any repository"} · ${eventName(t)}`
  }
}

function Badge(p: { trigger: Trigger; issue: string }) {
  const state = () => p.trigger.paused ? "Paused" : p.issue ? "Needs attention" : "Active"
  return <span class="state badge" data-outcome={state()}>{state()}</span>
}

type View = { trigger: Trigger; issue: string; base: string; refresh: () => Promise<void> }

function Controls(p: View & { detail?: boolean }) {
  const action = createAction()
  function change(operation: "pause" | "resume" | "delete") {
    if (operation === "delete" && !confirm(`Delete trigger ${p.trigger.name} for ${key(p.trigger)}? This cannot be undone.`)) return
    void action.run(async () => {
      try {
        await post(endpoint(p.trigger, operation), { version: p.trigger.version })
        if (operation === "delete" && location.hash === link(p.base, p.trigger)) location.replace(p.base)
      } finally { await p.refresh() }
    })
  }
  return <div class="trigger-controls">
    <button disabled={action.busy()} onClick={() => change(p.trigger.paused ? "resume" : "pause")}>
      <Show when={p.trigger.paused} fallback={<><Pause /> Pause</>}><Play /> Resume</Show>
    </button>
    <Show when={p.detail && p.trigger.owner === "dashboard"}>
      <a href={link(p.base, p.trigger) + "&edit"}><Pencil /> Edit</a>
      <button class="remove" disabled={action.busy()} onClick={() => change("delete")}><Trash2 /> Delete</button>
    </Show>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
  </div>
}

function Row(p: View) {
  const t = p.trigger
  const url = link(p.base, t)
  return <article class="trigger-row">
    <a class="pipe-label" href={url}>
      <span class="glyph">
        <Switch fallback={<GitBranch />}>
          <Match when={scheduled(t.kind)}><CalendarClock /></Match>
          <Match when={t.kind === "webhook"}><Webhook /></Match>
          <Match when={t.kind === "completion"}><Workflow /></Match>
        </Switch>
      </span>
      <div><strong>{t.name}</strong> <small>{label(t.owner)}</small><p>{key(t)}</p></div>
    </a>
    <div class="trigger-summary">
      <strong>{kinds[t.kind]}</strong>
      <p>{description(t)}</p>
      <Show when={!t.paused && t.nextAt}>{at => <time>Next: {dateTime(at())}</time>}</Show>
    </div>
    <Badge trigger={t} issue={p.issue} />
    <Controls {...p} />
    <a class="icon" href={url} aria-label={`View ${t.name} details`}><ChevronRight /></a>
    <Show when={p.issue}><div class="error">{p.issue}</div></Show>
  </article>
}

function Configuration(p: { trigger: Trigger }) {
  const t = p.trigger
  const url = `${location.origin}/hooks/${t.id}`
  return <div class="trigger-config">
    <Show when={t.owner === "code"}><p>Managed in code. Publish changes from the project to update this configuration.</p></Show>
    <dl>
      <div><dt>Target pipeline</dt><dd><a class="link" href={href(t)}>{key(t)}</a></dd></div>
      <div><dt>Revision</dt><dd><Show when={t.revision} fallback="Follow current">{rev =>
        <code title={rev()}>{short(rev())}</code>
      }</Show></dd></div>
      <div><dt>Type</dt><dd>{kinds[t.kind]}</dd></div>
      <Show when={scheduled(t.kind)}>
        <div><dt>Schedule</dt><dd>{description(t)}</dd></div>
        <div><dt>Missed runs</dt><dd>{missed[t.missed || "latest"]}{t.missed === "all" && t.limit ? ` · ${t.limit}` : ""}</dd></div>
        <div><dt>Next run · local time</dt><dd>{t.paused ? "Paused" : t.nextAt ? dateTime(t.nextAt) : "Not scheduled"}</dd></div>
      </Show>
      <Show when={hook(t.kind)}>
        <div><dt>Authentication</dt><dd>{authentication(t)}</dd></div>
        <div><dt>Secret environment variable</dt><dd><code>{t.secretEnv}</code> <small>{t.secretReady ? "Set" : "Missing"}</small></dd></div>
      </Show>
      <Show when={t.kind === "github" || t.kind === "gitlab"}>
        <div><dt>Repository</dt><dd>{t.repository || "Any"}</dd></div>
        <div><dt>{t.event === "tag" ? "Tag" : "Branch"} patterns</dt><dd>{(t.tags || t.branches)?.join(", ") || "All"}</dd></div>
      </Show>
      <Show when={t.source}>{source =>
        <div><dt>Source pipeline</dt><dd><a class="link" href={href({ project: t.project, pipeline: source() })}>{t.project}/{source()}</a></dd></div>
      }</Show>
      <Show when={t.event}><div><dt>Event</dt><dd>{eventName(t)}</dd></div></Show>
      <Show when={!scheduled(t.kind)}><div><dt>Store event payloads</dt><dd>{t.keepPayload ? "Yes" : "No"}</dd></div></Show>
    </dl>
    <Show when={scheduled(t.kind) && t.version} keyed>{_version =>
      <SchedulePreview activeID={t.paused ? undefined : t.id} schedule={{ cron: t.cron, timezone: t.timezone, every: t.every }} />
    }</Show>
    <Show when={hook(t.kind)}>
      <div><strong>Webhook URL</strong><div class="hook-url"><code>{url}</code><CopyButton what="webhook URL" value={url} /></div></div>
    </Show>
    <div><strong>Pipeline input</strong>
      <Switch fallback={<pre>{JSON.stringify(t.input, null, 2)}</pre>}>
        <Match when={t.dynamic}><p>Event filtering or input mapping is defined in code. Use Dry run to check an example.</p></Match>
        <Match when={t.input === undefined}><p>{t.kind === "webhook" ? "Pass the request body through as input." : "Use pipeline defaults."}</p></Match>
      </Switch>
    </div>
  </div>
}

function Details(p: View) {
  const t = p.trigger
  return <>
    <a href={p.base} class="eyebrow trigger-back"><ChevronLeft /> Triggers</a>
    <div class="catalog-title">
      <div class="trigger-line"><h1>{t.name}</h1><Badge trigger={t} issue={p.issue} /></div>
      <Controls {...p} detail />
    </div>
    <p>{label(t.owner)} · Version {t.version}</p>
    <Show when={p.issue}><div class="error">{p.issue}</div></Show>
    <Tabs.Root class="sheet trigger-panels" defaultValue="configuration" lazyMount>
      <Tabs.List>
        <Tabs.Trigger value="configuration">Configuration</Tabs.Trigger>
        <Tabs.Trigger value="history"><History /> History</Tabs.Trigger>
        <Tabs.Trigger value="test">Dry run</Tabs.Trigger>
      </Tabs.List>
      <Tabs.Content value="configuration"><Configuration trigger={t} /></Tabs.Content>
      <Tabs.Content value="history">
        <Tabs.Context>{tabs => <Show when={tabs().value === "history"}><Deliveries trigger={t} /></Show>}</Tabs.Context>
      </Tabs.Content>
      <Tabs.Content value="test"><DryRun trigger={t} /></Tabs.Content>
    </Tabs.Root>
  </>
}

export default function Triggers(p: { catalog: Catalog; hash: string; pipe?: Pipeline }) {
  const base = p.pipe ? href(p.pipe) + "/triggers" : "#@triggers"
  const list = liveList<Trigger>("/api/triggers")
  const query = createMemo(() => new URLSearchParams(p.hash.split("?")[1]))
  const pipeline = p.pipe && key(p.pipe)
  const scoped = createMemo(() => pipeline ? list.items.filter(t => key(t) === pipeline) : list.items)
  const selected = createMemo(() => {
    const id = query().get("id")
    return id ? scoped().find(t => t.id === id) : undefined
  })
  const targets = createMemo(() => new Map(p.catalog.pipelines.map(pipe => [key(pipe), pipe.state])))
  const issue = (t: Trigger) => {
    if (t.error) return t.error
    if (hook(t.kind) && !t.secretReady) return `Set ${t.secretEnv} on the coordinator to receive webhooks.`
    const state = targets().get(key(t))
    return state === "active" ? "" : `Target pipeline is ${state || "unavailable"}.`
  }
  const [filter, setFilter] = createStore({ search: "", kind: "", status: "", owner: "" })
  const [limit, setLimit] = createSignal(100)
  const visible = createMemo(() => {
    const search = filter.search.toLowerCase().trim()
    return scoped().filter(t => {
      if (filter.kind && t.kind !== filter.kind || filter.owner && t.owner !== filter.owner) return false
      if (filter.status === "paused" && !t.paused || filter.status === "active" && (t.paused || issue(t))) return false
      if (filter.status === "issues" && !issue(t)) return false
      return !search || `${t.name} ${key(t)} ${description(t)}`.toLowerCase().includes(search)
    })
  })
  async function saved(t: Trigger) {
    const path = location.hash
    await list.refresh()
    if (location.hash === path) location.replace(link(base, t))
  }
  let root!: HTMLDivElement
  createEffect(() => {
    if (p.hash) root.closest(".scroll")?.scrollTo(0, 0)
  })
  return <div class="triggers" ref={root}>
    <Show when={list.error()}><div class="error" role="alert">{list.error()} <button onClick={list.refresh}>Retry</button></div></Show>
    <Switch>
      <Match when={query().has("new")}><TriggerForm catalog={p.catalog} pipe={p.pipe} cancel={base} saved={saved} /></Match>
      <Match when={!list.loaded()}><Show when={!list.error()}><p>Loading triggers…</p></Show></Match>
      <Match when={query().get("id")} keyed>{_id =>
        <Show when={selected()} fallback={<p>Trigger not found. <a class="link" href={base}>Back to triggers</a></p>}>{trigger =>
          <Show when={query().has("edit") && trigger().owner === "dashboard"} fallback={
            <Details trigger={trigger()} issue={issue(trigger())} base={base} refresh={list.refresh} />
          }>
            <TriggerForm catalog={p.catalog} pipe={p.pipe} trigger={trigger()} cancel={link(base, trigger())} saved={saved} />
          </Show>
        }</Show>
      }</Match>
      <Match when={true}>
        <div class="catalog-title">
          <Show when={p.pipe} fallback={<h1>Triggers</h1>}><h2>Triggers</h2></Show>
          <Show when={p.catalog.pipelines.length}><a class="primary" href={`${base}?new`}><Plus /> New trigger</a></Show>
        </div>
        <p>Launch pipelines on a schedule, from webhooks, or when another pipeline finishes.</p>
        <Show when={scoped().length} fallback={
          <div class="sheet trigger-empty">
            <CalendarClock /><strong>No triggers yet</strong>
            <p>{p.catalog.pipelines.length ? "Create a trigger here or publish one in your project." : "Publish a pipeline before creating a trigger."}</p>
          </div>
        }>
          <div class="catalog-tools">
            <label class="search"><Search /><input type="search" aria-label="Search triggers" placeholder="Search triggers and pipelines…"
              value={filter.search} onInput={e => setFilter("search", e.currentTarget.value)} /></label>
            <select aria-label="Filter by type" value={filter.kind} onChange={e => setFilter("kind", e.currentTarget.value)}>
              <option value="">All types</option>
              <For each={Object.entries(kinds)}>{([value, text]) => <option value={value}>{text}</option>}</For>
            </select>
            <select aria-label="Filter by trigger status" value={filter.status} onChange={e => setFilter("status", e.currentTarget.value)}>
              <option value="">All statuses</option><option value="active">Active</option>
              <option value="paused">Paused</option><option value="issues">Needs attention</option>
            </select>
            <select aria-label="Filter by owner" value={filter.owner} onChange={e => setFilter("owner", e.currentTarget.value)}>
              <option value="">All owners</option><option value="dashboard">Dashboard</option><option value="code">Code</option>
            </select>
          </div>
          <div class="sheet rows">
            <For each={visible().slice(0, limit())} fallback={<p class="missing">No matching triggers. <button class="link"
              onClick={() => setFilter({ search: "", kind: "", status: "", owner: "" })}>Clear filters</button></p>}>
              {t => <Row trigger={t} issue={issue(t)} base={base} refresh={list.refresh} />}
            </For>
          </div>
          <Show when={visible().length > limit()}>
            <button class="launch-link" onClick={() => setLimit(n => n + 100)}>Show more ({visible().length - limit()} remaining)</button>
          </Show>
        </Show>
      </Match>
    </Switch>
  </div>
}
