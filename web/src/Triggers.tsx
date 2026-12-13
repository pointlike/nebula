import { createEffect, createMemo, createSignal, For, Match, Show, Switch, createStore } from "solid-js"
import { CalendarClock, ChevronLeft, Clock3, GitBranch, Plus, Radio, Rss, Search, Webhook, Workflow } from "@lucide/solid"
import { href, key, short, type Catalog, type Pipeline } from "./catalog"
import { CopyButton, dateTime, label } from "./model"
import { auth, editable, events, hook, kinds, link, liveList, missed, scheduled, sourceLink, type Trigger } from "./trigger"
import { SchedulePreview, TriggerForm } from "./TriggerForm"
import { Deliveries, DryRun } from "./TriggerEvents"
import { Controls, EventPanels, ItemRow, ProjectRows, State } from "./TriggerUI"

function eventName(t: Trigger) {
  if (t.kind === "subscription") return t.event
  if (t.kind === "gitlab" && t.event === "pull_request") return "Merge request"
  return t.event && events[t.event]
}
const authentication = (t: Trigger) => auth[t.authentication || (t.kind === "github" ? "hmac" : t.kind === "gitlab" ? "token" : "bearer")]

function description(t: Trigger) {
  switch (t.kind) {
    case "cron": return `${t.cron} · ${t.timezone || "UTC"}`
    case "interval": return `Every ${t.every}`
    case "webhook": return authentication(t)
    case "subscription": return `${t.stream} · ${t.event}`
    case "completion": return `${t.source} · ${eventName(t)}`
    default: return `${t.repository || "Any repository"} · ${eventName(t)}`
  }
}

type View = { trigger: Trigger; issue: string; base: string; refresh: () => Promise<void> }

function Row(p: View) {
  const t = p.trigger
  return <ItemRow item={t} base={p.base} issue={p.issue} refresh={p.refresh} subtitle={`${key(t)} · ${label(t.owner)}`}
    icon={<Switch fallback={<GitBranch />}>
      <Match when={scheduled(t.kind)}><CalendarClock /></Match>
      <Match when={t.kind === "webhook"}><Webhook /></Match>
      <Match when={t.kind === "subscription"}><Rss /></Match>
      <Match when={t.kind === "completion"}><Workflow /></Match>
    </Switch>}>
    <Show when={scheduled(t.kind)} fallback={<><strong>{kinds[t.kind]}</strong><p>{description(t)}</p></>}>
      <div class="trigger-line"><strong>{kinds[t.kind]}</strong><code>{description(t)}</code></div>
      <Show when={!t.paused && t.nextAt}>{at =>
        <time title="Next run in local time"><Clock3 /> Next: {dateTime(at())}</time>
      }</Show>
    </Show>
  </ItemRow>
}

function Configuration(p: { trigger: Trigger }) {
  const t = p.trigger
  const url = () => `${location.origin}/hooks/${t.id}`
  return <div class="trigger-config">
    <section>
      <dl>
        <div><dt>Target pipeline</dt><dd><a class="link" href={href(t)}>{key(t)}</a></dd></div>
        <div><dt>Revision</dt><dd><Show when={t.revision} fallback="Follow current">{rev =>
          <code title={rev()}>{short(rev())}</code>
        }</Show></dd></div>
        <div><dt>Type</dt><dd>{kinds[t.kind]}</dd></div>
      </dl>
      <Show when={t.owner === "code"}><p>Managed in <code>nebula.ts</code>. Publish changes from the project to update this configuration.</p></Show>
    </section>
    <Show when={scheduled(t.kind)}>
      <section>
        <dl>
          <div><dt>Schedule</dt><dd><code>{description(t)}</code></dd></div>
          <div><dt>Next run · local time</dt><dd>{t.paused ? "Paused" : t.nextAt ? dateTime(t.nextAt) : "Not scheduled"}</dd></div>
          <div><dt>Missed runs</dt><dd>{missed[t.missed || "latest"]}{t.missed === "all" && t.limit ? ` · ${t.limit}` : ""}</dd></div>
        </dl>
        <Show when={t.version} keyed>{_version =>
          <SchedulePreview activeID={t.paused ? undefined : t.id} schedule={{ cron: t.cron, timezone: t.timezone, every: t.every }} />
        }</Show>
      </section>
    </Show>
    <Show when={!scheduled(t.kind)}>
      <section>
        <Show when={hook(t.kind)}>
          <div><h3>Webhook URL</h3><div class="hook-url"><code>{url()}</code><CopyButton what="webhook URL" value={url()} /></div></div>
        </Show>
        <dl>
          <Show when={hook(t.kind)}>
            <div><dt>Authentication</dt><dd>{authentication(t)}</dd></div>
            <div><dt>Secret environment variable</dt><dd><code>{t.secretEnv}</code> <small>{t.secretReady ? "Set" : "Missing"}</small></dd></div>
          </Show>
          <div><dt>Store event payloads</dt><dd>{t.keepPayload ? "Yes" : "No"}</dd></div>
          <Show when={t.kind === "github" || t.kind === "gitlab"}>
            <div><dt>Repository</dt><dd>{t.repository || "Any"}</dd></div>
            <div><dt>{t.event === "tag" ? "Tag" : "Branch"} patterns</dt><dd>{(t.tags || t.branches)?.join(", ") || "All"}</dd></div>
          </Show>
          <Show when={t.source}>{source =>
            <div><dt>Source pipeline</dt><dd><a class="link" href={href({ project: t.project, pipeline: source() })}>{t.project}/{source()}</a></dd></div>
          }</Show>
          <Show when={t.stream}>{name =>
            <div><dt>Source</dt><dd><a class="link" href={sourceLink(t.project, name())}>{t.project}/{name()}</a></dd></div>
          }</Show>
          <Show when={t.event}><div><dt>Event</dt><dd>{eventName(t)}</dd></div></Show>
        </dl>
      </section>
    </Show>
    <section><h3>Pipeline input</h3>
      <Switch fallback={<pre>{JSON.stringify(t.input, null, 2)}</pre>}>
        <Match when={t.dynamic}><p>Event filtering or input mapping is defined in code. Use Dry run to check an example.</p></Match>
        <Match when={t.kind === "subscription" && t.input === undefined}><p>Pass the normalized event data through as input.</p></Match>
        <Match when={t.input === undefined}><p>{t.kind === "webhook" ? "Pass the request body through as input." : "Use pipeline defaults."}</p></Match>
      </Switch>
    </section>
  </div>
}

function Details(p: View) {
  const t = p.trigger
  return <>
    <a href={p.base} class="eyebrow trigger-back"><ChevronLeft /> Triggers</a>
    <div class="catalog-title">
      <div class="trigger-line"><h1>{t.name}</h1><State item={t} issue={p.issue} /></div>
      <Controls item={t} base={p.base} refresh={p.refresh} />
    </div>
    <p><a class="link" href={href(t)}>{key(t)}</a> · {label(t.owner)} · Version {t.version}</p>
    <Show when={t.paused}><p class="trigger-note">Pending deliveries will wait until you resume this trigger.{scheduled(t.kind) ? " The schedule will restart without catching up the paused period." : ""}</p></Show>
    <Show when={p.issue}><div class="error">{p.issue}</div></Show>
    <EventPanels configuration={<Configuration trigger={t} />} history={<Deliveries trigger={t} />} test={<DryRun trigger={t} />} />
  </>
}

export default function Triggers(p: { catalog: Catalog; hash: string; pipe?: Pipeline }) {
  const base = () => p.pipe ? href(p.pipe) + "/triggers" : "#@triggers"
  const list = liveList<Trigger>("/api/triggers")
  const query = createMemo(() => new URLSearchParams(p.hash.split("?")[1]))
  const scoped = createMemo(() => {
    const pipeline = p.pipe && key(p.pipe)
    return pipeline ? list.items.filter(t => key(t) === pipeline) : list.items
  })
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
  const clear = () => setFilter(() => ({ search: "", kind: "", status: "", owner: "" }))
  const [limit, setLimit] = createSignal(100)
  const visible = createMemo(() => {
    const search = filter.search.toLowerCase().trim()
    return scoped().filter(t => {
      if (filter.kind && t.kind !== filter.kind || filter.owner && t.owner !== filter.owner) return false
      if (filter.status === "paused" && !t.paused || filter.status === "active" && (t.paused || issue(t))) return false
      if (filter.status === "issues" && !issue(t)) return false
      return !search || `${t.name} ${key(t)} ${kinds[t.kind]} ${description(t)}`.toLowerCase().includes(search)
    })
  })
  async function saved(t: Trigger) {
    const path = location.hash
    await list.refresh()
    if (location.hash === path) location.replace(link(base(), t.id))
  }
  let root!: HTMLDivElement
  createEffect(() => p.hash, hash => {
    if (hash) root.closest(".scroll")?.scrollTo(0, 0)
  })
  return <div class="triggers" ref={root}>
    <Show when={list.error()}><div class="error" role="alert">{list.error()} <button onClick={list.refresh}>Retry</button></div></Show>
    <Switch>
      <Match when={query().has("new")}><TriggerForm catalog={p.catalog} pipe={p.pipe} cancel={base()} saved={saved} /></Match>
      <Match when={!list.loaded()}><Show when={!list.error()}><p>Loading triggers…</p></Show></Match>
      <Match when={query().get("id")} keyed>{_id =>
        <Show when={selected()} keyed fallback={<p>Trigger not found. <a class="link" href={base()}>Back to triggers</a></p>}>{trigger =>
          <Show when={query().has("edit") && editable(trigger)} fallback={
            <Details trigger={trigger} issue={issue(trigger)} base={base()} refresh={list.refresh} />
          }>
            <TriggerForm catalog={p.catalog} pipe={p.pipe} trigger={trigger} cancel={link(base(), trigger.id)} saved={saved} />
          </Show>
        }</Show>
      }</Match>
      <Match when={true}>
        <div class="catalog-title">
          <Show when={p.pipe} fallback={<h1>Triggers</h1>}><h2>Triggers</h2></Show>
          <div class="trigger-line">
            <a class="launch-link" href="#@sources"><Radio /> Sources</a>
            <Show when={p.catalog.pipelines.length}><a class="primary" href={`${base()}?new`}><Plus /> New trigger</a></Show>
          </div>
        </div>
        <p>Launch pipelines on a schedule, from webhooks or source events, or when another pipeline finishes.</p>
        <Show when={scoped().length} fallback={
          <div class="sheet trigger-empty">
            <CalendarClock /><strong>No triggers yet</strong>
            <p>{p.catalog.pipelines.length ? "Create a trigger here or publish one in your project." : "Publish a pipeline before creating a trigger."}</p>
          </div>
        }>
          <div class="catalog-tools trigger-filters">
            <label class="search"><Search /><input type="search" aria-label="Search triggers" placeholder="Search triggers and pipelines…"
              value={filter.search} onInput={e => setFilter(d => { d.search = e.currentTarget.value })} /></label>
            <select aria-label="Filter by type" value={filter.kind} onChange={e => setFilter(d => { d.kind = e.currentTarget.value })}>
              <option value="">All types</option>
              <For each={Object.entries(kinds)}>{([value, text]) => <option value={value}>{text}</option>}</For>
            </select>
            <select aria-label="Filter by trigger status" value={filter.status} onChange={e => setFilter(d => { d.status = e.currentTarget.value })}>
              <option value="">All statuses</option><option value="active">Active</option>
              <option value="paused">Paused</option><option value="issues">Needs attention</option>
            </select>
            <select aria-label="Filter by owner" value={filter.owner} onChange={e => setFilter(d => { d.owner = e.currentTarget.value })}>
              <option value="">All owners</option><option value="dashboard">Dashboard</option><option value="code">Code</option>
            </select>
          </div>
          <ProjectRows items={visible().slice(0, limit())} scoped={!!p.pipe}
            fallback={<p class="missing" role="status">No matching triggers. <button class="link" onClick={clear}>Clear filters</button></p>}>
            {t => <Row trigger={t} issue={issue(t)} base={base()} refresh={list.refresh} />}
          </ProjectRows>
          <Show when={visible().length > limit()}>
            <button class="launch-link" onClick={() => setLimit(n => n + 100)}>Show more ({visible().length - limit()} remaining)</button>
          </Show>
        </Show>
      </Match>
    </Switch>
  </div>
}
