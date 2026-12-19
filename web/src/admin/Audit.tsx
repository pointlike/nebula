import { createMemo, createSignal, For, onCleanup, Show } from "solid-js"
import {
  ArrowUpRight, Bot, ChevronLeft, ChevronRight, ListFilter, RefreshCw, ScrollText, Search, Shield, UserRound, X,
} from "@lucide/solid"
import { AdminTable, fields, subjectHref, type Submission } from "../AdminUI"
import { agentHref, queueHref } from "../cluster/types"
import { Badge } from "../cluster/ui"
import { CopyButton, dateTime, label, request, runHref } from "../model"
import { createQuery } from "../query"
import { AdminInspector, AdminPage } from "./Layout"
import {
  auditEntities, auditFields, auditHref, auditRoute, isSubject, localTime, pageSize, resultTone, searchParams, type AuditEvent,
} from "./auditLog"
import { boundaryHref } from "./routes"
import "./audit.css"

type Route = ReturnType<typeof auditRoute>
const day = new Intl.DateTimeFormat(undefined, { year: "numeric", month: "short", day: "numeric" })
const clock = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit", second: "2-digit" })

function Filters(p: { params: URLSearchParams; search: (params: URLSearchParams) => void }) {
  const count = () => [...p.params.keys()].filter(k => k !== "q" && k !== "before").length
  const [open, toggle] = createSignal(!!count())
  function submit(e: Submission) {
    p.search(searchParams(fields(e), p.params))
  }
  return <form class="sheet au-search" onSubmit={submit} role="search" aria-label="Audit history">
    <div class="au-tools">
      <label class="search"><Search aria-hidden="true" />
        <input type="search" name="q" aria-label="Search audit history" placeholder="Search actor, action, target or result…"
          value={p.params.get("q") || ""} />
      </label>
      <button class="launch-link" type="button" aria-expanded={open() ? "true" : "false"} aria-controls="au-fields"
        onClick={() => toggle(!open())}><ListFilter />Filters{count() ? ` · ${count()}` : ""}</button>
      <Show when={p.params.size}>
        <a class="link" href="#@access/audit"><X />Clear</a>
      </Show>
      <button type="submit" class="primary">Search</button>
    </div>
    <div class="au-fields" hidden={!open()} id="au-fields">
      <For each={auditFields}>{name =>
        <label>{label(name)}<input name={name} type="search" placeholder={`Any ${name}`} value={p.params.get(name) || ""} /></label>
      }</For>
      <label>From (inclusive)<input type="datetime-local" step="1" name="from" value={localTime(p.params.get("from"))} /></label>
      <label>Until (exclusive)<input type="datetime-local" step="1" name="to" value={localTime(p.params.get("to"))} /></label>
      <p class="hint">All filters must match. Text matches part of a field, ignoring case. Times are local.</p>
    </div>
  </form>
}

function entityHref({ kind, name }: ReturnType<typeof auditEntities>[number]) {
  switch (kind) {
    case "Identity": return subjectHref(name)
    case "Agent": return agentHref(name)
    case "Queue": return queueHref(name)
    case "Boundary": return boundaryHref(name)
    case "Binding": return "#@resources?" + new URLSearchParams({ binding: name.split(":")[1] })
    case "Pipeline": return "#@pipelines/" + name
    case "Run": return runHref(name)
  }
}

function Details(p: { event: AuditEvent }) {
  const row = p.event
  const entities = auditEntities(row)
  const when = new Date(row.at / 1000).toISOString().replace("Z", `${String(row.at % 1000).padStart(3, "0")}Z`)
  const link = auditHref(new URLSearchParams({ event: String(row.id) }))
  return <div class="au-detail">
    <div class="au-tools">
      <Badge tone={resultTone(row.result)}>{row.result}</Badge>
      <time datetime={when}>{dateTime(row.at)}</time>
      <CopyButton what="event link" value={new URL(link, location.href).href} />
    </div>
    <dl class="ad-metadata">
      <div><dt>Action</dt><dd><strong>{row.action}</strong></dd></div>
      <div><dt>Actor</dt><dd><Show when={isSubject(row.actor)} fallback={row.actor}>
        <a class="link" href={subjectHref(row.actor)}>{row.actor}<ArrowUpRight /></a>
      </Show></dd></div>
      <div><dt>Target</dt><dd><code>{row.target || "—"}</code></dd></div>
      <div><dt>UTC</dt><dd><code>{when}</code></dd></div>
    </dl>
    <Show when={entities.length}>
      <h2>Affected entities</h2>
      <AdminTable compact label="Affected entities" columns={["Entity", "Open"]} rows={entities}
        searchText={item => `${item.kind} ${item.name}`} empty="No affected entities.">{item => <>
        <td>{item.kind}</td><td><a class="link" href={entityHref(item)}>{item.name}<ArrowUpRight /></a></td>
      </>}</AdminTable>
    </Show>
    <h2>Find related events</h2>
    <For each={auditFields}>{field =>
      <Show when={row[field]}>
        <a class="au-related" href={auditHref(new URLSearchParams({ [field]: row[field] }))}>
          <Search aria-hidden="true" /><span>{label(field)}: <strong>{row[field]}</strong></span><ChevronRight />
        </a>
      </Show>
    }</For>
  </div>
}

// A bookmarked event may have fallen off the current page. Seek directly
// by ID instead of walking history or mistaking the next older row for it.
function LinkedEvent(p: { id: number }) {
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  const entry = createQuery(() => p.id, async id => {
    const rows = await request<AuditEvent[]>(`/api/audit?before=${id + 1}`, { signal: controller.signal })
    return rows.find(row => row.id === id)
  })
  return <Show when={!entry.loading} fallback={<p role="status">Loading event…</p>}>
    <Show when={!entry.error} fallback={<div class="error" role="alert">{entry.error?.message} <button onClick={() => entry.refetch()}>Retry</button></div>}>
      <Show when={entry.data} keyed fallback={<p role="status">This event is no longer available.</p>}>{event =>
        <Details event={event} />
      }</Show>
    </Show>
  </Show>
}

function Events(p: { rows: AuditEvent[]; route: Route; previous?: string; older: (cursor: string) => void }) {
  const next = () => p.rows.length === pageSize ? String(p.rows.at(-1)!.id) : ""
  function Pager() {
    return <Show when={p.route.before || next()}>
      <div class="au-tools">
        <button class="launch-link" disabled={!p.route.before}
          onClick={() => { location.hash = auditHref(p.route.params, { before: p.previous || "" }) }}>
          <ChevronLeft />{p.route.before && p.previous === undefined ? "Latest" : "Newer"}
        </button>
        <button class="launch-link" disabled={!next()} onClick={() => p.older(next())}>Older<ChevronRight /></button>
      </div>
    </Show>
  }
  return <section aria-label="Audit history">
    <div class="au-page">
      <span role="status">{p.rows.length} {p.rows.length === 1 ? "event" : "events"} · Newest first</span>
      <Pager />
    </div>
    <div class="cx-table au-table">
      <Show when={p.rows.length} fallback={<p class="missing">{p.route.before ? "No older events." : "No matching events."}</p>}>
        <div class="cx-head" aria-hidden="true">
          <span>Time</span><span>Actor</span><span>Action</span><span>Target</span><span>Result</span>
        </div>
        <For each={p.rows}>{row => {
          const Icon = row.actor.startsWith("service:") ? Bot : row.actor.startsWith("system:") ? Shield : UserRound
          const at = row.at / 1000
          return <a class="cx-row" href={auditHref(p.route.params, { event: String(row.id) })}
            aria-current={p.route.event === row.id ? "true" : undefined}>
            <time datetime={new Date(at).toISOString()} title={`Event #${row.id}`}>
              <strong>{day.format(at)}</strong> {clock.format(at)}
            </time>
            <span class="au-actor"><Icon aria-hidden="true" />{row.actor}</span>
            <strong>{row.action}</strong>
            <code title={row.target}>{row.target || "—"}</code>
            <Badge tone={resultTone(row.result)}>{row.result}</Badge>
            <ChevronRight aria-hidden="true" />
          </a>
        }}</For>
      </Show>
    </div>
    <Show when={p.rows.length > 10}><div class="au-end"><Pager /></div></Show>
  </section>
}

export function Audit(p: { hash: string }) {
  const route = createMemo(() => auditRoute(p.hash))
  const base = createMemo(() => route().base)
  const previous = new Map<string, string>()
  let controller: AbortController | undefined
  onCleanup(() => controller?.abort())
  const events = createQuery(() => !route().error && route().params.toString(), params => {
    controller?.abort()
    controller = new AbortController()
    return request<AuditEvent[]>("/api/audit" + (params ? `?${params}` : ""), { signal: controller.signal })
  })
  const rows = () => !events.loading && !events.error && events.data
  const selected = () => {
    const list = rows()
    return list && list.find(row => row.id === route().event)
  }
  function search(params: URLSearchParams) {
    const url = auditHref(params)
    if (location.hash === url) void events.refetch()
    else location.hash = url
  }
  function older(cursor: string) {
    previous.set(`${base()}|${cursor}`, route().before)
    location.hash = auditHref(route().params, { before: cursor })
  }
  return <AdminPage title="Audit log" icon={ScrollText}
    actions={<button class="launch-link" disabled={events.loading || !!route().error} onClick={() => events.refetch()}><RefreshCw />Refresh</button>}
    inspector={<AdminInspector open={route().event && !route().error ? String(route().event) : ""} title={`Event #${route().event}`}
      icon={ScrollText} close={() => location.replace(auditHref(route().params))}>
      <Show when={rows()} fallback={<p role="status">{events.error?.message || "Loading event…"}</p>}>
        <Show when={selected()} keyed fallback={<LinkedEvent id={route().event} />}>{event =>
          <Details event={event} />
        }</Show>
      </Show>
    </AdminInspector>}>
    <Show when={base()} keyed>{_base => <Filters params={route().params} search={search} />}</Show>
    <Show when={route().error}><div role="alert" class="error">{route().error} <a href="#@access/audit">Reset filters</a></div></Show>
    <Show when={events.loading}><p role="status">Loading audit history…</p></Show>
    <Show when={events.error}><div role="alert" class="error">{events.error?.message} <button onClick={() => events.refetch()}>Retry</button></div></Show>
    <Show when={!route().error && rows()}>{data =>
      <Events rows={data()} route={route()} previous={previous.get(`${base()}|${route().before}`)} older={older} />
    }</Show>
  </AdminPage>
}
