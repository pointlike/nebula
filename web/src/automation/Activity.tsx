import type { JSX } from "@solidjs/web"
import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js"
import { ChevronLeft, ChevronRight, Copy, FlaskConical, RotateCcw, Search, X } from "@lucide/solid"
import { key, post } from "../catalog"
import { Badge, Dialog } from "../cluster/ui"
import { createAction, dateTime, label, runPhase, RunStart, size, Status } from "../model"
import { endpoint, kinds, scheduled, type Delivery } from "../trigger"
import { fixture } from "./fixtures"
import { comparison, historyFilters, origin, outcomeCount, pagination, replayBlock, rowRun, statuses } from "./history"
import { live } from "./live"
import { activity } from "./routes"
import type { ActivityRow, ActivityStatus, Entry, EventRecord, HistoryPage, Trace, View } from "./types"
import "./activity.css"

const tones = {
  pending: "amber", invalid: "red", submitted: "blue", filtered: "neutral", signal: "violet", ignored: "neutral",
} as const

export function Outcome(p: { status: ActivityStatus; count?: number }) {
  return <Badge tone={tones[p.status]}>{label(p.status)}{p.count && p.count > 1 ? ` × ${p.count}` : ""}</Badge>
}

function LoadStatus(p: { request: ReturnType<typeof live>; what: string }) {
  return <>
    <Show when={p.request.loading()}><div class="act-loading" role="status">Loading {p.what}…</div></Show>
    <Show when={p.request.error()}>{error =>
      <div class="error" role="alert">
        {p.request.data() ? "Showing the last successful result. " : ""}{error()}{" "}
        <button class="link" onClick={p.request.refresh}>Retry</button>
      </div>
    }</Show>
  </>
}

function Row(p: { view: View; row: ActivityRow; runs: Map<string, string> }) {
  const event = () => p.row.event
  const delivery = () => p.row.delivery
  const from = createMemo(() => origin(event(), delivery()))
  const description = createMemo(() => {
    const e = event(), d = delivery()
    if (e) return [e.name, e.type].filter(Boolean).join(" · ")
    return d ? [kinds[d.kind], d.scheduledAt && dateTime(d.scheduledAt)].filter(Boolean).join(" · ") : ""
  })
  const duplicates = () => event()?.duplicates ?? delivery()?.duplicates ?? 0
  const inspect = () => p.row.delivery ? p.view.inspect("delivery", p.row.delivery.id) : p.view.inspect("event", from().id)
  const selected = () => {
    const id = p.view.query.get("inspect")
    const { event, delivery } = p.row
    return event && id === `event:${event.receiptId}` || delivery && id === `delivery:${delivery.id}`
  }
  const run = () => rowRun(p.row)
  const state = () => p.runs.get(run() || "") || delivery()?.runStatus
  return <div class="cx-row" role="row" data-selected={selected() ? "" : undefined}>
    <div role="cell" class="act-event">
      <a href={p.view.inspect(from().kind, from().id)} title={`${from().text} · ${description()}`}>
        <strong>{from().text}</strong>
        <Show when={duplicates()}>
          <span class="act-dupes" title={`${duplicates()} duplicates`}><Copy />{duplicates()}</span>
        </Show>
      </a>
      <span class="act-sub" title={description()}>{description()}</span>
    </div>
    <div role="cell" class="act-route">
      <Show when={delivery()} fallback={<>
        <span>{event()?.signal?.name || "No route"}</span>
        <span class="act-sub">{p.row.event?.signal ? `${p.row.event.project}/${p.row.event.signal.pipeline}` : "No matching route"}</span>
      </>}>{d => <>
        <a title={`Inspect trigger ${d().name}`} href={p.view.inspect("trigger", d().triggerId)}>{d().name}</a>
        <span class="act-sub" title={key(d())}>{key(d())}</span>
      </>}</Show>
    </div>
    <div role="cell" class="act-outcome">
      <a href={inspect()} title={p.row.delivery ? `Inspect delivery ${p.row.delivery.id}` : "Inspect routing"}>
        <Outcome status={p.row.status} />
        <Show when={delivery()} fallback={<span class="act-sub">View event</span>}>{d =>
          <span class="act-sub"><Show when={d().original}><RotateCcw aria-label="Replay" /></Show><code>{d().id}</code></span>
        }</Show>
      </a>
    </div>
    <div role="cell" class="act-run">
      <Show when={run()} fallback={<span class="act-none">{!delivery() && event()?.signal ? "Existing run" : "—"}</span>}>{id =>
        <a href={p.view.inspect("run", id())} title={`Open run ${id()}`}>
          <span><Show when={state()} fallback={delivery() ? "View run" : "Existing run"}>{s =>
            <><Status value={s()} />{label(s())}</>
          }</Show></span><code>{id()}</code>
        </a>
      }</Show>
    </div>
    <div role="cell" class="act-time">
      <RunStart at={delivery()?.receivedAt ?? event()?.receivedAt} now={p.view.now} /><ChevronRight />
    </div>
  </div>
}

function Pager(p: { result: HistoryPage; requested: number; go: (page: number) => void }) {
  const page = createMemo(() => pagination(p.result, p.requested))
  return <footer>
    <span role="status">{page().start + 1}–{page().end} of {p.result.total}</span>
    <Show when={page().pages > 1}>
      <button class="icon" aria-label="Previous page" disabled={page().page === 1}
        onClick={() => p.go(page().page - 1)}><ChevronLeft /></button>
      <button class="icon" aria-label="Next page" disabled={page().page === page().pages}
        onClick={() => p.go(page().page + 1)}><ChevronRight /></button>
    </Show>
  </footer>
}

export function Activity(p: View) {
  const filters = createMemo(() => historyFilters(p.query))
  const list = live<HistoryPage>(() => filters().url, () => p.revision)
  const runs = createMemo(() => new Map(p.runs.map(r => [r.id, runPhase(r)])))
  const project = createMemo(() => filters().project)
  const projects = createMemo(() => [...new Set([...p.catalog.pipelines, ...p.triggers, ...p.sources].map(t => t.project))].sort())
  const sources = createMemo(() => p.sources.filter(s => !project() || s.project === project()))
  const triggers = createMemo(() => {
    const { source, pipeline } = filters()
    const ids = source && new Set(sources().find(s => s.id === source)?.subscriptions)
    return p.triggers.filter(t => (!project() || t.project === project()) && (!pipeline || pipeline === t.pipeline) && (!ids || ids.has(t.id)))
  })
  const filtered = () => project() || filters().pipeline || filters().source || filters().trigger || filters().search ||
    filters().scope || filters().status || filters().range !== "24h"
  const [search, setSearch] = createSignal(() => filters().search)
  const href = (changes: Record<string, string>) => p.href({ activityPage: "", inspect: "", activitySearch: search(), ...changes })
  const reset = () => href({ ...activity(), project: "" })
  const go = (n: number) => { location.hash = href({ activityPage: String(n) }) }
  // Include uncommitted text when a filter is clicked during the debounce.
  // Browser navigation cancels a pending search, including on unmount.
  let timer: number
  createEffect(() => p.query, () => {
    clearTimeout(timer)
    setSearch(filters().search)
  })
  onCleanup(() => clearTimeout(timer))
  function updateSearch(value: string, immediate = false) {
    clearTimeout(timer)
    setSearch(value)
    const apply = () => location.replace(href({ activitySearch: value }))
    if (immediate || !value) apply()
    else timer = window.setTimeout(apply, 220)
  }

  return <section class="act-list" aria-label="Activity history">
    <div class="act-tools">
      <label class="search"><Search />
        <input type="search" aria-label="Search activity" placeholder="Search events, deliveries, runs…"
          value={search()} onInput={e => updateSearch(e.currentTarget.value)}
          onKeyDown={e => { if (e.key === "Enter" && !e.isComposing) updateSearch(e.currentTarget.value, true) }} />
      </label>
      <select aria-label="Project" value={project()} onChange={e => location.hash = href({ project: e.currentTarget.value })}>
        <option value="">All projects</option>
        <Show when={project() && !projects().includes(project())}><option>{project()}</option></Show>
        <For each={projects()}>{name => <option>{name}</option>}</For>
      </select>
      <select aria-label="Source" value={filters().source}
        onChange={e => location.hash = href({ activitySource: e.currentTarget.value, activityTrigger: "" })}>
        <option value="">All sources</option>
        <Show when={filters().source && !sources().some(s => s.id === filters().source)}><option>{filters().source}</option></Show>
        <For each={sources()}>{s => <option value={s.id}>{project() ? s.name : `${s.project}/${s.name}`}</option>}</For>
      </select>
      <select aria-label="Trigger" value={filters().trigger} onChange={e => location.hash = href({ activityTrigger: e.currentTarget.value })}>
        <option value="">All triggers</option>
        <Show when={filters().trigger && !triggers().some(t => t.id === filters().trigger)}><option>{filters().trigger}</option></Show>
        <For each={triggers()}>{t => <option value={t.id}>{project() ? t.name : `${t.project}/${t.name}`}</option>}</For>
      </select>
      <select aria-label="Time range" value={filters().range} onChange={e => location.hash = href({ activityRange: e.currentTarget.value })}>
        <option value="24h">Last 24 hours</option><option value="7d">Last 7 days</option><option value="all">All time</option>
      </select>
    </div>
    <nav class="act-status" aria-label="Filter by outcome">
      <Show when={filters().pipeline}>{name =>
        <a class="link act-scope" href={href({ activityPipeline: "" })} aria-label={`Remove pipeline filter ${name()}`}>
          {project() ? `${project()}/` : ""}{name()} <X />
        </a>
      }</Show>
      <Show when={filters().scope}>
        <a class="link act-scope" href={href({ activityScope: "" })} aria-label="Include signals and ignored events">Deliveries only <X /></a>
      </Show>
      <For each={["", ...statuses] as const}>{id =>
        <a aria-current={filters().status === id ? "true" : undefined} href={href({ activityStatus: id,
          activityScope: id === "signal" || id === "ignored" ? "" : filters().scope })}>
          {id === "signal" ? "Signals" : id ? label(id) : "All"}
          <span>{outcomeCount(list.data(), id)}</span>
        </a>
      }</For>
      <Show when={filtered()}><a class="link" href={reset()}>Clear filters</a></Show>
    </nav>
    <div class="cx-table act-table">
      <LoadStatus request={list} what="activity" />
      <Show when={list.data()}>{result =>
        <Show when={result().total} fallback={
          <div class="act-empty" role="status">
            <strong>No matching activity</strong>
            <Show when={filters().range !== "all"}><a class="link" href={href({ activityRange: "all" })}>Search all time</a></Show>
            <Show when={filtered()}><a class="link" href={reset()}>Clear filters</a></Show>
          </div>
        }>
          <div role="table" aria-label="Events and deliveries">
            <div class="cx-head" role="row">
              <span role="columnheader">Event</span><span role="columnheader">Trigger / route</span>
              <span role="columnheader">Delivery</span><span role="columnheader">Run</span><span role="columnheader">Received</span>
            </div>
            <For each={result().rows} keyed={row => row.delivery?.id || row.event?.receiptId}>{row =>
              <Row view={p} row={row()} runs={runs()} />
            }</For>
          </div>
          <Pager result={result()} requested={filters().page} go={go} />
        </Show>
      }</Show>
    </div>
  </section>
}

function Fact(p: { label: string; children: JSX.Element }) {
  return <div><dt>{p.label}</dt><dd>{p.children}</dd></div>
}

function Stored(p: { title: string; text?: string; empty: string }) {
  return <>
    <h3>{p.title}</h3>
    <Show when={p.text !== undefined} fallback={<p>{p.empty}</p>}><pre>{p.text}</pre></Show>
  </>
}

function Received(p: { at: number; now: number }) {
  return <Fact label="Received">{dateTime(p.at)} · <RunStart at={p.at} now={p.now} /></Fact>
}

function SourceFact(p: { view: View; event: EventRecord }) {
  const name = () => [p.event.project, p.event.name || p.event.sourceId].filter(Boolean).join("/")
  return <Fact label="Source">
    <Show when={p.view.sources.some(s => s.id === p.event.sourceId)} fallback={name()}>
      <a class="link" href={p.view.inspect("source", p.event.sourceId)}>{name()}</a>
    </Show> v{p.event.version}
  </Fact>
}

export function EventDetail(p: View & { id: string }) {
  const trace = live<Trace>(() => `/api/automation/events/${encodeURIComponent(p.id)}`)
  const source = createMemo(() => p.sources.find(s => s.id === trace.data()?.event?.sourceId))
  const load = createMemo(() => {
    const data = trace.data(), item = source()
    return data && item && fixture(item, p.id, data) ? p.id : undefined
  })
  const deliveries = () => trace.data()?.deliveries || []
  return <div class="act-detail">
    <LoadStatus request={trace} what="event" />
    <Show when={trace.data()?.event}>{event => <>
      <div class="act-lead"><strong>{event().type || "Event"}</strong><Badge tone="green">Received</Badge></div>
      <dl>
        <Fact label="Event ID"><code>{event().id}</code></Fact>
        <Fact label="Receipt"><code>{event().receiptId}</code></Fact>
        <Received at={event().receivedAt} now={p.now} />
        <SourceFact view={p} event={event()} />
        <Fact label="Duplicates">{event().duplicates}</Fact>
      </dl>
      <Show when={event().duplicates}><p>Retries reused this receipt. They did not repeat the routes below.</p></Show>
      <h3>Routing trace</h3>
      <Show when={!event().signal && !deliveries().length}><p><Outcome status="ignored" /> No matching route.</p></Show>
      <Show when={event().signal}>{signal => {
        const target = () => `${event().project}/${signal().pipeline}`
        return <div class="act-signal">
          <Outcome status="signal" /> <strong>{signal().name}</strong>
          <p>Sent <code>{signal().signal}</code> to an existing run{" "}
            <Show when={event().signalRun}>{run => <a class="link" href={p.inspect("run", run())}><code>{run()}</code></a>}</Show>
            {" "}on <a class="link" href={p.inspect("pipeline", target())}>{target()}</a>.</p>
        </div>
      }}</Show>
      <For each={deliveries()} keyed={d => d.id}>{d =>
        <a class="act-trace" href={p.inspect("delivery", d().id)}>
          <span><strong>{d().name}</strong> · v{d().version}</span>
          <Outcome status={d().status} /><ChevronRight />
          <span><code>{d().id}</code> · {key(d())}</span>
          <Show when={d().error}><span>{d().error}</span></Show>
          <Show when={d().run}>{id =>
            <span>Run <code>{id()}</code><Show when={d().runStatus}>{s => ` · ${label(s())}`}</Show></span>
          }</Show>
        </a>
      }</For>
      <Show when={source()}>{s => <>
        <div class="act-actions"><a class="launch-link" href={p.test(s(), load())}><FlaskConical />Dry run source</a></div>
        <Show when={!load()}><p>Dry run opens with an example.</p></Show>
      </>}</Show>
      <Stored title={event().payload === undefined ? "Event payload" : `Event payload · ${size(event().bytes)}`}
        text={JSON.stringify(event().payload, null, 2)} empty="The event payload was not retained." />
    </>}</Show>
  </div>
}

const deliveryUrl = (id: string) => `/api/automation/deliveries/${encodeURIComponent(id)}`
type DeliveryView = { view: View; delivery: Entry; event?: EventRecord }

function Comparison(p: DeliveryView & { input?: string }) {
  const [expanded, expand] = createSignal(false)
  const [picked, pick] = createSignal("")
  const history = live<Delivery[]>(() => expanded() && `/api/triggers/${encodeURIComponent(p.delivery.triggerId)}/deliveries`)
  const choices = createMemo(() => comparison(history.data() || [], p.delivery, picked()))
  const selected = () => choices().selected?.id
  const trace = live<Trace>(() => {
    const id = selected()
    return expanded() && !!id && deliveryUrl(id)
  })
  const entry = createMemo(() => trace.data()?.deliveries.find(d => d.id === selected() && d.triggerId === p.delivery.triggerId))
  return <details class="act-compare" onToggle={e => expand(e.currentTarget.open)}>
    <summary>Compare deliveries</summary>
    <Show when={expanded()}>
      <LoadStatus request={history} what="recent deliveries" />
      <Show when={history.data() && !selected()}><p>No other recent deliveries of this trigger.</p></Show>
      <Show when={selected()}>
        <label>Another delivery of this trigger
          <select value={selected()} onChange={e => pick(e.currentTarget.value)}>
            <For each={choices().options} keyed={d => d.id}>{d =>
              <option value={d().id}>{dateTime(d().receivedAt)} · {label(d().status)} · {d().id}</option>
            }</For>
          </select>
        </label>
        <LoadStatus request={trace} what="comparison" />
        <Show when={entry()}>{before => {
          const input = createMemo(() => JSON.stringify(before().input, null, 2))
          const rows = createMemo(() => {
            const event = trace.data()?.event, a = before(), b = p.delivery
            return [
              ["Event", origin(event, a).text, origin(p.event, b).text],
              ["Received", dateTime(a.receivedAt), dateTime(b.receivedAt)],
              ["Duplicates", event?.duplicates ?? a.duplicates ?? 0, p.event?.duplicates ?? b.duplicates ?? 0],
              ["Trigger", `v${a.version}`, `v${b.version}`],
              ["Pipeline", key(a), key(b)],
              ["Revision", a.revision, b.revision],
              ["Outcome", label(a.status), label(b.status)],
              ["Run", a.run || "—", b.run || "—"],
              ["Run status", a.runStatus ? label(a.runStatus) : "—", b.runStatus ? label(b.runStatus) : "—"],
            ]
          })
          return <>
            <div class="act-pair">
              <span>Delivery</span><a class="link" href={p.view.inspect("delivery", before().id)}>{before().id}</a><strong>{p.delivery.id}</strong>
            </div>
            <For each={rows()}>{([name,a,b]) =>
              <div class="act-pair" data-changed={a !== b || undefined}><span>{name}</span><span>{a}</span><span>{b}</span></div>
            }</For>
            <Show when={input() !== p.input} fallback={<p>{p.input === undefined ? "Neither delivery has stored input." : "Stored inputs are identical."}</p>}>
              <p>Input for {before().id}</p><pre>{input() ?? "No stored input"}</pre>
              <p>Input for {p.delivery.id}</p><pre>{p.input ?? "No stored input"}</pre>
            </Show>
          </>
        }}</Show>
      </Show>
    </Show>
  </details>
}

const explanation = {
  pending: "Waiting for submission. No run has started.",
  filtered: "The event did not match this trigger. No run was created.",
  invalid: "Validation failed for this delivery. No run was created.",
  submitted: "The coordinator accepted the run. Execution is tracked separately.",
}

function DeliveryBody(p: DeliveryView & { stale: boolean }) {
  const trigger = createMemo(() => p.view.triggers.find(t => t.id === p.delivery.triggerId && t.project === p.delivery.project))
  const from = createMemo(() => origin(p.event, p.delivery))
  const input = createMemo(() => JSON.stringify(p.delivery.input, null, 2))
  const load = createMemo(() => {
    const t = trigger(), id = p.delivery.id
    return t && (scheduled(t.kind) || fixture(t, id, { deliveries: [p.delivery] })) ? id : undefined
  })
  const phase = createMemo(() => {
    const run = p.view.runs.find(r => r.id === p.delivery.run)
    return run ? runPhase(run) : p.delivery.runStatus
  })
  const blocked = () => {
    const t = trigger()
    return p.stale ? "Refresh delivery details before replaying." : replayBlock(p.delivery, t, t && p.view.issue(t))
  }
  const action = createAction()
  const [confirm, ask] = createSignal(false)
  function replay() {
    ask(false)
    const t = trigger(), hash = location.hash
    if (!t || blocked()) return
    void action.run(async () => {
      const result = await post<{ deliveryId: string }>(endpoint(t, "replay"), { delivery: p.delivery.id })
      if (location.hash === hash) location.hash = p.view.inspect("delivery", result.deliveryId)
      void p.view.refresh()
    })
  }
  return <>
    <div class="act-lead"><strong>{p.delivery.id}</strong><Outcome status={p.delivery.status} /></div>
    <p>{explanation[p.delivery.status]}</p>
    <Show when={p.delivery.error}><div class="act-reason" data-tone={tones[p.delivery.status]}>{p.delivery.error}</div></Show>
    <Show when={p.delivery.run}>{run =>
      <a class="act-execution" href={p.view.inspect("run", run())}>
        <span>Run <code>{run()}</code></span><Show when={phase()}>{s => <Status value={s()} badge />}</Show><ChevronRight />
      </a>
    }</Show>
    <div class="act-actions">
      <button class="launch-link" disabled={!!blocked() || action.busy()} onClick={() => ask(true)}>
        <RotateCcw />{action.busy() ? "Replaying…" : "Replay"}
      </button>
      <Show when={trigger()}>{t =>
        <a class="launch-link" href={p.view.test(t(), load())}><FlaskConical />Dry run</a>
      }</Show>
    </div>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <p>{blocked() || "Replay uses the original trigger version and revision. It can repeat effects."}</p>
    <Show when={trigger()}>
      <p>Dry run checks the current trigger{load() ? "" : " with an example"} without launching a run.</p>
    </Show>
    <h3>Routing</h3>
    <dl>
      <Show when={p.event}>{event => <>
        <Fact label="Event"><a class="link" href={p.view.inspect("event", event().receiptId)}>{event().id}</a></Fact>
        <SourceFact view={p.view} event={event()} />
      </>}</Show>
      <Show when={!p.event}><Fact label="Origin">{kinds[p.delivery.kind]}</Fact></Show>
      <Show when={from().kind === "run"}><Fact label="Upstream run">
        <a class="link" href={p.view.inspect("run", from().id)}>{from().text}</a>
      </Fact></Show>
      <Show when={p.delivery.key?.startsWith("hook:")}><Fact label="Event ID"><code>{from().text}</code></Fact></Show>
      <Show when={p.delivery.original}>{id => <Fact label="Replayed from">
        <a class="link" href={p.view.inspect("delivery", id())}>{id()}</a>
      </Fact>}</Show>
      <Show when={p.delivery.scheduledAt}>{at => <Fact label="Scheduled for">{dateTime(at())}</Fact>}</Show>
      <Received at={p.delivery.receivedAt} now={p.view.now} />
      <Fact label="Duplicates">{p.event?.duplicates ?? p.delivery.duplicates ?? 0}</Fact>
      <Fact label="Trigger">
        <Show when={trigger()} fallback={p.delivery.name || p.delivery.triggerId}>{t =>
          <a class="link" href={p.view.inspect("trigger", t().id)}>{p.delivery.project}/{p.delivery.name}</a>
        }</Show> v{p.delivery.version}
      </Fact>
      <Fact label="Pipeline"><a class="link" href={p.view.inspect("pipeline", key(p.delivery))}>{key(p.delivery)}</a></Fact>
      <Fact label="Resolved revision"><code>{p.delivery.revision}</code></Fact>
    </dl>
    <Comparison {...p} input={input()} />
    <Stored title="Stored input" text={input()} empty="No pipeline input was stored." />
    <Show when={!scheduled(p.delivery.kind)}>
      <Stored title="Event payload" text={JSON.stringify(p.delivery.payload, null, 2)}
        empty="No retained payload is available for this delivery." />
    </Show>
    <Show when={confirm()}>
      <Dialog class="cx-modal" label="Replay delivery" close={() => ask(false)}>
        <section>
          <div class="finder-head"><h2>Replay delivery?</h2><button class="icon" aria-label="Close" onClick={() => ask(false)}><X /></button></div>
          <p>Replay <strong>{p.delivery.id}</strong> using {p.delivery.name} v{p.delivery.version} and revision{" "}
            <code>{p.delivery.revision}</code> of {key(p.delivery)}. This can start another run and repeat its effects.</p>
          <Show when={blocked()}><p role="alert">{blocked()}</p></Show>
          <footer class="run-actions">
            <button onClick={() => ask(false)}>Cancel</button>
            <button class="primary" disabled={!!blocked() || action.busy()} onClick={replay}><RotateCcw /> Replay</button>
          </footer>
        </section>
      </Dialog>
    </Show>
  </>
}

export function DeliveryDetail(p: View & { id: string }) {
  const trace = live<Trace>(() => deliveryUrl(p.id))
  const delivery = createMemo(() => trace.data()?.deliveries.find(d => d.id === p.id))
  return <div class="act-detail">
    <LoadStatus request={trace} what="delivery" />
    <Show when={delivery()}>{d =>
      <DeliveryBody view={p} delivery={d()} event={trace.data()?.event} stale={!!trace.error()} />
    }</Show>
  </div>
}
