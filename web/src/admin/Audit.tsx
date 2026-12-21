import { createMemo, createSignal, For, onCleanup, Show } from "solid-js"
import {
  ArrowUpRight, ChevronDown, ChevronLeft, ChevronRight, ListFilter, RefreshCw, ScrollText, Search, X,
} from "@lucide/solid"
import { AdminStatus, AdminTable, IdentityIcon, fields, subjectHref, type Submission } from "../AdminUI"
import { agentHref, queueHref } from "../cluster/types"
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

function Filters(p: { params: URLSearchParams; rows: AuditEvent[]; search: (params: URLSearchParams) => void }) {
  const hasTime = p.params.has("from") || p.params.has("to")
  const [range, setRange] = createSignal(hasTime ? "custom" : "")
  const [open, toggle] = createSignal(hasTime || p.params.has("target"))
  const [query, setQuery] = createSignal(p.params.get("q") || "")
  const event = () => /^#\d+$/.test(query()) && Number.isSafeInteger(Number(query().slice(1))) ? Number(query().slice(1)) : 0
  let from!: HTMLInputElement, to!: HTMLInputElement
  function submit(e: Submission) {
    p.search(searchParams(fields(e), p.params))
  }
  return <form class="audit-search" onSubmit={submit} role="search" aria-label="Audit history">
    <div class="admin-tools">
      <label class="search"><Search aria-hidden="true" />
        <input type="search" name="q" aria-label="Search audit history" placeholder="Search actor, action, target or result…"
          value={query()} onInput={e => setQuery(e.currentTarget.value)} />
      </label>
      <For each={["actor", "action", "result"] as const}>{name => {
        const options = createMemo(() => [...new Set(p.rows.map(r => r[name]).filter(Boolean))].sort())
        return <label class="audit-filter">
          <input type="search" aria-label={label(name)} name={name} list={`audit-${name}`}
            placeholder={`All ${name}s`} defaultValue={p.params.get(name) || ""} autocomplete="off" />
          <Show when={options().length}><ChevronDown aria-hidden="true" /></Show>
          <datalist id={`audit-${name}`}><For each={options()}>{value => <option value={value} />}</For></datalist>
        </label>
      }}</For>
      <select aria-label="Time range" name="range" value={range()} onChange={e => {
        setRange(e.currentTarget.value)
        if (e.currentTarget.value === "custom") toggle(true)
        else from.value = to.value = ""
      }}>
        <option value="">All time</option>
        <option value="1">Last hour</option>
        <option value="24">Last 24 hours</option>
        <option value="custom">Custom time</option>
      </select>
      <button class="link" type="button" aria-expanded={open() ? "true" : "false"} aria-controls="audit-fields"
        onClick={() => toggle(!open())}><ListFilter />Filters</button>
      <Show when={p.params.size}>
        <a class="link" href="#@access/audit"><X />Clear</a>
      </Show>
      <button type="submit" class="primary">Search</button>
    </div>
    <Show when={event()}>{id =>
      <a class="link" href={auditHref(p.params, { event: String(id()) })}>Open event #{id()} <ArrowUpRight /></a>
    }</Show>
    <div class="audit-fields" hidden={!open()} id="audit-fields">
      <label>Target<input name="target" type="search" placeholder="Any target" defaultValue={p.params.get("target") || ""} /></label>
      <label>From (inclusive)<input type="datetime-local" step="1" name="from"
        ref={from} defaultValue={localTime(p.params.get("from"))} onInput={() => setRange("custom")} /></label>
      <label>Until (exclusive)<input type="datetime-local" step="1" name="to"
        ref={to} defaultValue={localTime(p.params.get("to"))} onInput={() => setRange("custom")} /></label>
      <p class="hint">All filters must match. Text matches part of a field, ignoring case. Suggestions come from this page.
        Times are local. Enter # and an event ID in search to open it directly.</p>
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
  return <div class="audit-detail">
    <div class="audit-tools">
      <AdminStatus tone={resultTone(row.result)}>{row.result}</AdminStatus>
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
        <a class="audit-related" href={auditHref(new URLSearchParams({ [field]: row[field] }))}>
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
      <div class="audit-tools">
        <button class="audit-page-link" disabled={!p.route.before}
          onClick={() => { location.hash = auditHref(p.route.params, { before: p.previous || "" }) }}>
          <ChevronLeft />{p.route.before && p.previous === undefined ? "Latest" : "Newer"}
        </button>
        <button class="audit-page-link" disabled={!next()} onClick={() => p.older(next())}>Older<ChevronRight /></button>
      </div>
    </Show>
  }
  return <section aria-label="Audit history">
    <div class="audit-page">
      <span role="status">{p.rows.length} {p.rows.length === 1 ? "event" : "events"} · Newest first</span>
      <Pager />
    </div>
    <div class="audit-table">
      <Show when={p.rows.length} fallback={<p class="missing">{p.route.before ? "No older events." : "No matching events."}</p>}>
        <div class="audit-head" aria-hidden="true">
          <span>Time</span><span>Actor</span><span>Action</span><span>Target</span><span>Result</span>
        </div>
        <For each={p.rows}>{row => {
          const at = row.at / 1000
          return <a class="audit-row" href={auditHref(p.route.params, { event: String(row.id) })}
            aria-current={p.route.event === row.id ? "true" : undefined}>
            <time datetime={new Date(at).toISOString()} title={`Event #${row.id}`}>
              <span>{day.format(at)}</span> {clock.format(at)}
            </time>
            <span class="audit-actor"><IdentityIcon name={row.actor} /><span title={row.actor}>{row.actor}</span></span>
            <strong title={row.action}>{row.action}</strong>
            <code title={row.target}>{row.target || "—"}</code>
            <AdminStatus tone={resultTone(row.result)}>{row.result}</AdminStatus>
            <ChevronRight aria-hidden="true" />
          </a>
        }}</For>
      </Show>
    </div>
    <Show when={p.rows.length > 10}><div class="audit-end"><Pager /></div></Show>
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
  return <AdminPage title="Audit log"
    actions={<button class="icon" title="Refresh" aria-label="Refresh" disabled={events.loading || !!route().error}
      onClick={() => events.refetch()}><RefreshCw /></button>}
    inspector={<AdminInspector open={route().event && !route().error ? String(route().event) : ""} title={`Event #${route().event}`}
      icon={ScrollText} close={() => location.replace(auditHref(route().params))}>
      <Show when={rows()} fallback={<p role="status">{events.error?.message || "Loading event…"}</p>}>
        <Show when={selected()} keyed fallback={<LinkedEvent id={route().event} />}>{event =>
          <Details event={event} />
        }</Show>
      </Show>
    </AdminInspector>}>
    <Show when={base()} keyed>{_base => <Filters params={route().params} rows={rows() || []} search={search} />}</Show>
    <Show when={route().error}><div role="alert" class="error">{route().error} <a href="#@access/audit">Reset filters</a></div></Show>
    <Show when={events.loading}><p role="status">Loading audit history…</p></Show>
    <Show when={events.error}><div role="alert" class="error">{events.error?.message} <button onClick={() => events.refetch()}>Retry</button></div></Show>
    <Show when={!route().error && rows()}>{data =>
      <Events rows={data()} route={route()} previous={previous.get(`${base()}|${route().before}`)} older={older} />
    }</Show>
  </AdminPage>
}
