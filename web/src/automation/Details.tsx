import { createMemo, For, Show } from "solid-js"
import {
  ArrowLeft, ArrowRight, BellRing, ChevronLeft, ChevronRight, Clock3, FlaskConical, GitFork, History,
  Pause, Pencil, Play, Radio, Rss, Settings2, Trash2, Workflow, Zap,
} from "@lucide/solid"
import { key, post } from "../catalog"
import { Badge } from "../cluster/ui"
import { CopyButton, createAction, dateTime, label, runPhase, size } from "../model"
import { createQuery } from "../query"
import { auth, editable, endpoint, kinds, missed, scheduled, type Delivery, type Source, type Trigger } from "../trigger"
import { Outcome } from "./Activity"
import { ago, condition, LastDelivery, stamp, State, Tile } from "./Inventory"
import { pageSize } from "./history"
import { live } from "./live"
import { activity } from "./routes"
import type { Item, View } from "./types"

function Controls(p: View & { item: Item }) {
  const action = createAction()
  function change(operation: "pause" | "resume" | "delete") {
    const t = p.item
    const path = location.hash
    if (operation === "delete" && (!editable(t) || !confirm(`Delete trigger ${t.name} for ${key(t)}? This cannot be undone.`))) return
    void action.run(async () => {
      try {
        await post(endpoint(t, operation), { version: t.version })
        if (operation === "delete" && location.hash === path) location.replace(p.href({ inspect: "" }))
      } finally { await p.refresh() }
    })
  }
  return <div class="au-actions">
    <a class={("pipeline" in p.item) ? "launch-link" : "primary"} href={p.test(p.item)}><FlaskConical /> Dry run</a>
    <button class="launch-link" disabled={action.busy()} onClick={() => change(p.item.paused ? "resume" : "pause")}>
      <Show when={p.item.paused} fallback={<><Pause /> Pause</>}><Play /> Resume</Show>
    </button>
    <Show when={editable(p.item)}>
      <a class="launch-link" href={p.href({ trigger: p.item.id, inspect: "" }, "edit")}><Pencil /> Edit</a>
      <button class="launch-link au-remove" disabled={action.busy()} onClick={() => change("delete")}><Trash2 /> Delete</button>
    </Show>
    <Show when={action.error()}><p role="alert" class="error">{action.error()}</p></Show>
  </div>
}

function Endpoint(p: { item: Item }) {
  const url = () => location.origin + ("pipeline" in p.item
    ? `/hooks/${encodeURIComponent(p.item.id)}` : `/v1/sources/${encodeURIComponent(p.item.id)}/${p.item.kind === "external" ? "events" : "webhook"}`)
  const method = () => p.item.authentication || (p.item.kind === "github" ? "hmac" : p.item.kind === "gitlab" ? "token" : "bearer")
  return <>
    <div class="command"><code>{url()}</code><CopyButton value={url()} what="endpoint" /></div>
    <dl class="au-meta">
      <div><dt>Authentication</dt><dd>{method() === "token" && p.item.kind === "webhook" ? "Header token" : auth[method()]}</dd></div>
      <div><dt>Secret variable</dt><dd><code>{p.item.secretEnv}</code> <Badge tone={p.item.secretReady ? "green" : "red"}>{p.item.secretReady ? "Set" : "Missing"}</Badge></dd></div>
      <Show when={!("pipeline" in p.item) && p.item}>{src => <>
        <Show when={src().header}><div><dt>Authentication header</dt><dd><code>{src().header}</code></dd></div></Show>
        <Show when={src().encoding}><div><dt>Signature</dt><dd>HMAC-SHA256 · {src().encoding}</dd></div></Show>
        <Show when={src().prefix}><div><dt>Prefix</dt><dd><code>{JSON.stringify(src().prefix)}</code></dd></div></Show>
        <Show when={src().timestampHeader}><div><dt>Signed timestamp</dt><dd>{src().timestampHeader} · ±{src().toleranceSeconds}s</dd></div></Show>
        <Show when={src().deliveryHeader}><div><dt>Delivery ID header</dt><dd>{src().deliveryHeader}</dd></div></Show>
        <Show when={src().eventHeader}><div><dt>Event header</dt><dd>{src().eventHeader}</dd></div></Show>
        <Show when={src().headers?.length}><div><dt>Selected headers</dt><dd>{src().headers?.join(", ")}</dd></div></Show>
      </>}</Show>
    </dl>
  </>
}

function NextRuns(p: { item: Trigger }) {
  const local = new Intl.DateTimeFormat("en-GB", {
    year: "numeric", month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", second: "2-digit", timeZoneName: "shortOffset",
  })
  const next = createQuery(() => `${p.item.version}:${p.item.nextAt}`, () => post<number[]>("/api/triggers/preview", { id: p.item.id }))
  return <section>
    <h3>{p.item.paused ? "If resumed now" : "Next runs"} · {local.resolvedOptions().timeZone}</h3>
    <Show when={!next.error} fallback={<p role="alert" class="error">{next.error?.message} <button class="link" onClick={next.refetch}>Retry</button></p>}>
      <For each={next.data} fallback={<p>Checking schedule…</p>}>{at =>
        <time datetime={new Date(at / 1000).toISOString()}><Clock3 />{local.format(at / 1000)}</time>
      }</For>
    </Show>
  </section>
}

export function TriggerDetail(p: View & { item: Trigger }) {
  const t = p.item
  const history = live<Delivery[]>(() => endpoint(t, "deliveries"))
  const source = createMemo(() => t.stream ? p.sources.find(s => s.project === t.project && s.name === t.stream) : undefined)
  return <div class="au-detail">
    <div class="au-summary">
      <Tile item={t} /><span class="au-stack"><strong>{kinds[t.kind]}</strong><span>Version {t.version} · {label(t.owner)}</span></span>
      <State item={t} issue={p.issue(t)} />
    </div>
    <Show when={p.issue(t)}><p class="error">{p.issue(t)}</p></Show>
    <Show when={t.paused}><p>Pending deliveries wait until this trigger resumes.{scheduled(t.kind) ? " The schedule will restart without catching up the paused period." : ""}</p></Show>
    <Controls {...p} />
    <section>
      <h3>Configuration</h3>
      <dl class="au-meta">
        <div><dt>Pipeline</dt><dd><a class="link" href={p.inspect("pipeline", key(t))}>{key(t)}</a></dd></div>
        <div><dt>Revision</dt><dd>{t.revision ? "Pinned · " + t.revision : "Follow current"}</dd></div>
        <div><dt>Condition</dt><dd>{condition(t)}</dd></div>
        <Show when={t.cron}><div><dt>Expression</dt><dd><code>{t.cron}</code></dd></div></Show>
        <Show when={scheduled(t.kind)} fallback={<div><dt>Keep payload</dt><dd>{t.keepPayload ? "Yes" : "No"}</dd></div>}>
          <div><dt>Missed runs</dt><dd>{t.missed === "all" ? `Catch up to ${t.limit}` : missed[t.missed || "latest"]}</dd></div>
        </Show>
        <Show when={t.kind === "github" || t.kind === "gitlab"}><div><dt>Repository</dt><dd>{t.repository || "Any"}</dd></div></Show>
        <Show when={t.source}>{name => <div><dt>Source pipeline</dt><dd>
          <a class="link" href={p.inspect("pipeline", `${t.project}/${name()}`)}>{t.project}/{name()}</a>
        </dd></div>}</Show>
        <Show when={source()}>{s => <div><dt>Source</dt><dd>
          <a class="link" href={p.inspect("source", s().id)}>{t.project}/{s().name}</a>
        </dd></div>}</Show>
      </dl>
      <Show when={t.owner === "code"}><p>Managed in <code>nebula.ts</code>. Publish the project to update this definition.</p></Show>
    </section>
    <Show when={scheduled(t.kind)}><NextRuns item={t} /></Show>
    <Show when={t.secretEnv}><section><h3>Endpoint</h3><Endpoint item={t} /></section></Show>
    <section>
      <h3>Recent deliveries <a class="link" href={p.href({ ...activity(t), project: t.project, activityRange: "all" }, "activity")}>View all <ArrowRight /></a></h3>
      <Show when={history.error()}><p role="alert" class="error">{history.error()} <button class="link" onClick={history.refresh}>Retry</button></p></Show>
      <For each={history.data()?.slice(0, 4)} fallback={<p>{history.loading() ? "Loading…" : !history.error() && "No deliveries yet."}</p>}>{d => {
        const phase = createMemo(() => {
          const run = d.run && p.runs.find(r => r.id === d.run)
          return run ? runPhase(run) : undefined
        })
        return <a class="au-record" href={p.inspect("delivery", d.id)}>
          <span class="au-stack"><strong>{d.scheduledAt ? stamp(d.scheduledAt) : d.key || d.id}</strong><span>{d.id}</span></span>
          <LastDelivery entry={d} now={p.now} phase={phase()} /><ChevronRight />
        </a>
      }}</For>
    </section>
    <section><h3>Pipeline input</h3>
      <Show when={t.input !== undefined} fallback={<p>{t.dynamic ? "Mapped in nebula.ts. Use Dry run to preview the result." :
        t.kind === "webhook" ? "The request body becomes the input." : t.kind === "subscription" ? "Pass through the event data." : "Use pipeline defaults."}</p>}>
        <pre>{JSON.stringify(t.input, null, 2)}</pre>
      </Show>
    </section>
  </div>
}

function Routing(p: View & { item: Source }) {
  const s = p.item
  const triggers = createMemo(() => {
    const ids = new Set(s.subscriptions)
    return p.triggers.filter(t => ids.has(t.id))
  })
  const signals = createMemo(() => Object.entries(s.signals || {}))
  return <section class="sheet au-routing">
    <h2><GitFork />Event routing</h2>
    <div class="au-graph">
      <div class="au-origin"><Tile item={s} /><span class="au-stack"><strong>{s.name}</strong><span>{s.provider || label(s.kind)}</span></span></div>
      <div class="au-branches">
        <For each={triggers()}>{t =>
          <div>
            <a href={p.inspect("trigger", t.id)}><Zap /><span class="au-stack"><strong>{t.name}</strong><span>{t.event}</span></span><Show when={t.paused}><Pause aria-label="Paused" /></Show></a>
            <ArrowRight />
            <a href={p.inspect("pipeline", key(t))}><Workflow />{key(t)}</a>
          </div>
        }</For>
        <For each={signals()}>{([event, signal]) => <div>
          <span class="au-signal"><BellRing /><span class="au-stack"><strong>{signal.name}</strong><span>{event}</span></span></span><ArrowRight />
          <a href={p.inspect("pipeline", `${s.project}/${signal.pipeline}`)}><Workflow /><span class="au-stack"><strong>{s.project}/{signal.pipeline}</strong><span>Signal · {signal.signal}</span></span></a>
        </div>}</For>
      </div>
    </div>
    <Show when={triggers().length}><p class="hint">Each subscription evaluates the event independently. A match can launch one run.</p></Show>
    <Show when={signals().length}><p class="hint">Signals go to an existing run. They never start a new one.</p></Show>
    <Show when={!signals().length && !triggers().length}><p class="hint">No routes. Add a subscription or signal in nebula.ts.</p></Show>
  </section>
}

type Receipt = {
  receiptId: string; id: string; sourceId: string; type: string; receivedAt: number
  signal?: boolean; outcomes: Partial<Record<Delivery["status"], number>>
}

export function SourceEvents(p: View & { item?: Source; recent?: boolean }) {
  const page = () => p.recent ? 1 : Math.max(1, Math.floor(Number(p.query.get("eventPage"))) || 1)
  const events = live<Receipt[]>(() => {
    const scope: Record<string, string> = p.item ? { source: p.item.id } : { project: p.query.get("project") || "" }
    return "/api/automation/receipts?" + new URLSearchParams({ ...scope, page: String(page()) })
  })
  const names = createMemo(() => new Map(p.sources.map(s => [s.id, s.name])))
  const link = (n: number) => p.href({ eventPage: n === 1 ? "" : String(n), inspect: "" })
  return <>
    <Show when={!p.item}>
      <a class="eyebrow au-back" href={p.href({ events: "", eventPage: "", inspect: "" })}><ArrowLeft /> Sources</a>
      <div class="catalog-title"><h1>Events</h1><p>{p.query.get("project") || "All projects"} · Last 24 hours</p></div>
    </Show>
    <Show when={events.error()}><p role="alert" class="error">{events.error()} <button class="link" onClick={events.refresh}>Retry</button></p></Show>
    <div class="cx-table au-events">
      <div class="cx-head"><span>Event</span><span>Received · local</span><span>Routing</span></div>
      <For each={events.data()?.slice(0, p.recent ? 4 : pageSize)} fallback={<div class="au-empty">{events.loading() ? "Loading…" : !events.error() && "No events in this range."}</div>}>{e =>
        <a class="cx-row" href={p.inspect("event", e.receiptId)} aria-current={p.query.get("inspect") === "event:" + e.receiptId ? "page" : undefined}>
          <span class="au-stack"><strong>{e.id}</strong><span>{e.type || "No normalized event"} · {names().get(e.sourceId)}</span></span>
          <span class="au-stack">{ago(e.receivedAt, p.now)}<span>{stamp(e.receivedAt)}</span></span>
          <span class="au-outcomes">
            <Show when={e.signal}><Outcome status="signal" /></Show>
            <Show when={!e.signal && !Object.keys(e.outcomes).length}><Outcome status="ignored" /></Show>
            <For each={Object.keys(e.outcomes) as Delivery["status"][]}>{status =>
              <Outcome status={status} count={e.outcomes[status]} />
            }</For>
          </span>
          <ChevronRight />
        </a>
      }</For>
    </div>
    <Show when={!p.recent && (page() > 1 || (events.data()?.length || 0) > pageSize)}>
      <nav class="au-count" aria-label="Event pages">
        <Show when={page() > 1}><a class="link" href={link(page() - 1)}><ChevronLeft /> Previous</a></Show>
        <span>Page {page()}</span>
        <Show when={(events.data()?.length || 0) > pageSize}><a class="link" href={link(page() + 1)}>Next <ChevronRight /></a></Show>
      </nav>
    </Show>
  </>
}

export function SourceDetail(p: View & { item: Source }) {
  const s = () => p.item
  const tab = (events: string) => p.href({ events, eventPage: "", inspect: "" })
  return <>
    <a class="eyebrow au-back" href={p.href({ detail: "", inspect: "" })}><ArrowLeft /> Sources</a>
    <div class="catalog-title">
      <div class="au-actions"><h1>{s().name}</h1><State item={s()} issue={p.issue(s())} /></div>
      <Controls {...p} />
    </div>
    <p>{s().project} · {s().provider || label(s().kind)} · Managed in <code>nebula.ts</code></p>
    <nav class="subnav" aria-label="Source">
      <a href={tab("")} aria-current={!p.query.has("events") ? "page" : undefined}>Overview</a>
      <a href={tab("all")} aria-current={p.query.has("events") ? "page" : undefined}>Events</a>
      <a href={p.test(s())}>Dry run</a>
    </nav>
    <Show when={p.issue(s())}><p class="error au-warning">{p.issue(s())}</p></Show>
    <Show when={!p.query.has("events")} fallback={<SourceEvents {...p} />}>
      <Routing {...p} />
      <div class="au-columns">
        <section class="sheet"><h2><Radio />Endpoint</h2><Endpoint item={s()} /></section>
        <section class="sheet"><h2><Settings2 />Configuration</h2>
          <dl class="au-meta">
            <div><dt>Event type</dt><dd>{s().events?.join(", ") || "Any"}</dd></div>
            <div><dt>Version</dt><dd>{s().version}</dd></div>
            <div><dt>Last event</dt><dd>{s().lastReceivedAt ? dateTime(s().lastReceivedAt!) : "No events yet"}</dd></div>
            <div><dt>Backlog</dt><dd>{s().pending} pending · {size(s().pendingBytes)}</dd></div>
          </dl>
        </section>
      </div>
      <h2><Rss />Recent events<a href={tab("all")}>View all <ArrowRight /></a></h2>
      <SourceEvents {...p} recent />
    </Show>
    <a class="link au-history" href={p.href({ ...activity(s()), project: s().project, activityRange: "all" }, "activity")}><History /> View delivery activity</a>
  </>
}
