import { createEffect, createMemo, createSignal, For, Match, Show, Switch } from "solid-js"
import { ChevronLeft, ChevronRight, Radio, Search, Webhook } from "@lucide/solid"
import { key } from "./catalog"
import { CopyButton, dateTime, label, size } from "./model"
import { auth, endpoint, link, liveList, type Delivery, type SignalRoute, type Source, type TestResult, type Trigger } from "./trigger"
import { Badge, Controls, EventPanels, RunLink, State, TestForm } from "./TriggerUI"

type Receipt = {
  receiptId: string; id: string; type: string; version: number; receivedAt: number; duplicates: number
  status: "pending" | "processed" | "ignored"; deliveries: Delivery[]; signal?: SignalRoute
}
type Preview = {
  status: TestResult["status"]; error?: string; event?: { type: string; data: unknown }
  results: (TestResult & { triggerId: string; name: string })[]
}
type View = { source: Source; refresh: () => Promise<void> }
type Subscriptions = { source: Source; triggers: Map<string, Trigger> }

const issue = (s: Source) => s.secretReady ? "" : `Set ${s.secretEnv} on the coordinator to receive events.`
const kind = (s: Source) => s.provider ? `${label(s.kind)} · ${s.provider}` : label(s.kind)
const pending = (s: Source) => `${s.pending} pending · ${size(s.pendingBytes)}`

function Row(p: View) {
  const s = p.source
  const url = () => link("#@sources", s.id)
  const routes = createMemo(() => Object.keys(s.signals ?? {}).length)
  return <article class="trigger-row">
    <a class="pipe-label" href={url()}>
      <span class="glyph"><Show when={s.kind === "webhook"} fallback={<Radio />}><Webhook /></Show></span>
      <div><strong>{s.name}</strong><p>{s.project} · {kind(s)}</p></div>
    </a>
    <div class="trigger-summary">
      <Show when={s.subscriptions?.length || !routes()}>
        <strong>{s.subscriptions?.length || 0} subscription{s.subscriptions?.length === 1 ? "" : "s"}</strong>
      </Show>
      <Show when={routes()}>{count =>
        <strong>{s.subscriptions?.length ? " · " : ""}{count()} signal route{count() === 1 ? "" : "s"}</strong>
      }</Show>
      <p>{pending(s)}</p>
      <Show when={s.lastReceivedAt} fallback={<p>No events yet</p>}>{at => <time>Last event: {dateTime(at())}</time>}</Show>
    </div>
    <State item={s} issue={issue(s)} />
    <Controls item={s} refresh={p.refresh} />
    <a class="icon" href={url()} aria-label={`View ${s.name} details`}><ChevronRight /></a>
    <Show when={issue(s)}>{message => <div class="error">{message()}</div>}</Show>
  </article>
}

function Configuration(p: Subscriptions) {
  const s = p.source
  const routes = createMemo(() => Object.entries(s.signals ?? {}))
  const url = () => `${location.origin}/v1/sources/${encodeURIComponent(s.id)}/${s.kind === "external" ? "events" : "webhook"}`
  return <div class="trigger-config">
    <div><strong>Endpoint</strong><div class="hook-url"><code>{url()}</code><CopyButton what="source endpoint" value={url()} /></div></div>
    <dl>
      <div><dt>Last received · local time</dt><dd>{s.lastReceivedAt ? dateTime(s.lastReceivedAt) : "No events yet"}</dd></div>
      <div><dt>Backlog</dt><dd>{pending(s)}</dd></div>
      <div><dt>Authentication</dt><dd>{s.authentication === "token" ? "Header token" : auth[s.authentication]}</dd></div>
      <div><dt>Secret environment variable</dt><dd><code>{s.secretEnv}</code> <small>{s.secretReady ? "Set" : "Missing"}</small></dd></div>
      <Show when={s.header}><div><dt>Authentication header</dt><dd><code>{s.header}</code></dd></div></Show>
      <Show when={s.encoding}><div><dt>Signature</dt><dd>HMAC-SHA256 · {s.encoding}</dd></div></Show>
      <Show when={s.prefix}><div><dt>Authentication prefix</dt><dd><code>{JSON.stringify(s.prefix)}</code></dd></div></Show>
      <Show when={s.timestampHeader}><div><dt>Signed timestamp</dt><dd><code>{s.timestampHeader}</code> · ±{s.toleranceSeconds}s</dd></div></Show>
      <Show when={s.deliveryHeader}><div><dt>Delivery ID header</dt><dd><code>{s.deliveryHeader}</code></dd></div></Show>
      <Show when={s.eventHeader}><div><dt>Event header</dt><dd><code>{s.eventHeader}</code></dd></div></Show>
      <Show when={s.headers?.length}><div><dt>Selected headers</dt><dd>{s.headers?.join(", ")}</dd></div></Show>
      <Show when={s.events?.length}><div><dt>Event types</dt><dd>{s.events?.join(", ")}</dd></div></Show>
    </dl>
    <Show when={routes().length}><div>
      <strong>Signal routes</strong>
      <For each={routes()}>{([event, route]) =>
        <div class="source-line">
          <strong>{route.name}</strong>
          <code>{event}</code>
          <p>→ {s.project}/{route.pipeline}</p>
          <code>{route.signal}</code>
        </div>}
      </For>
      <p>Routes deliver to an existing run. The event supplies its run ID and correlation key.</p>
    </div></Show>
    <Show when={s.subscriptions?.length || !routes().length}><div>
      <strong>Subscriptions</strong>
      <For each={s.subscriptions} fallback={<p>No subscriptions.</p>}>{id =>
        <div class="source-line">
          <a class="link" href={link("#@triggers", id)}>{p.triggers.get(id)?.name || id}</a>
          <Show when={p.triggers.get(id)}>{t => <>
            <code>{t().event}</code>
            <p>{key(t())}</p>
            <Show when={t().paused}><Badge status="Paused" /></Show>
          </>}</Show>
        </div>}
      </For>
    </div></Show>
    <p>Manage sources, routes and subscriptions in <code>nebula.ts</code> and publish the project to update them.</p>
  </div>
}

function Events(p: Subscriptions) {
  const list = liveList<Receipt>(() => endpoint(p.source, "events"))
  return <div class="trigger-history">
    <div class="trigger-line"><p>Last 100 events and their deliveries.</p><button onClick={list.refresh}>Refresh</button></div>
    <Show when={list.error()}><div role="alert" class="error">{list.error()}</div></Show>
    <For each={list.items} fallback={<Show when={!list.error()}><p>{list.loaded() ? "No events yet." : "Loading events…"}</p></Show>}>
      {event => <article class="source-event">
        <div>
          <div class="trigger-line"><strong>{event.type || "No normalized event"}</strong><Badge status={event.status} /></div>
          <time>{dateTime(event.receivedAt)}</time>
          <p>Event ID: <code>{event.id}</code></p>
          <details>
            <summary>Receipt details</summary>
            <p>ID: <code>{event.receiptId}</code> · Source v{event.version}</p>
          </details>
          <Show when={event.duplicates}><small>{event.duplicates} duplicate{event.duplicates === 1 ? "" : "s"}</small></Show>
        </div>
        <div>
          <Show when={event.signal}>{route =>
            <div class="source-line">
              <strong>{route().name}</strong>
              <p>Sent <code>{route().signal}</code> → {p.source.project}/{route().pipeline}</p>
            </div>}
          </Show>
          <For each={event.deliveries} fallback={<Show when={!event.signal}><p>{event.status === "pending" ? "Awaiting processing." : "No deliveries."}</p></Show>}>
            {d => <div class="source-line">
              <a class="link" href={link("#@triggers", d.triggerId)}>{p.triggers.get(d.triggerId)?.name || d.triggerId}</a>
              <small>v{d.version}</small>
              <Badge status={d.status} />
              <RunLink run={d.run} />
              <Show when={d.error}><div class="error">{d.error}</div></Show>
            </div>}
          </For>
        </div>
      </article>}
    </For>
  </div>
}

function DryRun(p: Subscriptions) {
  const s = p.source
  const webhook = () => s.kind === "webhook"
  const exampleType = () => s.events?.[0] || Object.keys(s.signals ?? {})[0] || p.triggers.get(s.subscriptions?.[0])?.event || "example"
  const headers = createMemo(() => (s.headers || []).map(h => h.toLowerCase())
    .filter(h => h !== "authorization" && h !== s.header?.toLowerCase()))
  function payload(body: unknown, data: FormData) {
    if (!webhook()) return body
    const values = headers().map(h => [h, data.get(`header:${h}`)]).filter(([, value]) => value)
    return { body, event: String(data.get("event") || ""), headers: Object.fromEntries(values) }
  }
  return <TestForm<Preview> url={endpoint(s, "test")} payload={payload}
    hint="Preview normalization and routing without recording an event, sending a signal or launching runs."
    example={webhook() ? {} : { type: exampleType(), data: {} }}
    jsonLabel={webhook() ? "Webhook request body" : "Event"}
    extraFields={<Show when={webhook()}>
      <Show when={s.eventHeader}><label>Event ({s.eventHeader})<input name="event" required autocomplete="off" /></label></Show>
      <For each={headers()}>{h => <label>{h} (optional)<input name={`header:${h}`} autocomplete="off" /></label>}</For>
    </Show>}>
    {result => <>
      <div class="trigger-line"><strong>Overall</strong><Badge status={result.status} /></div>
      <Show when={result.error}><div class="error">{result.error}</div></Show>
      <Show when={result.event}><p>Normalized event</p><pre>{JSON.stringify(result.event, null, 2)}</pre></Show>
      <Show when={result.event && s.signals && Object.hasOwn(s.signals, result.event.type) && s.signals[result.event.type]}>{route =>
        <p>Signal <code>{route().signal}</code> → {s.project}/{route().pipeline}. The target run is checked on delivery.</p>
      }</Show>
      <For each={result.results} fallback={<Show when={!s.signals}><p>No subscriptions evaluated.</p></Show>}>{r =>
        <div class="source-line">
          <a class="link" href={link("#@triggers", r.triggerId)}>{r.name}</a>
          <Show when={p.triggers.get(r.triggerId)?.paused}><Badge status="Paused" /></Show>
          <Badge status={r.status} />
          <Show when={r.error}><div class="error">{r.error}</div></Show>
          <Show when={r.input !== undefined}><pre>{JSON.stringify(r.input, null, 2)}</pre></Show>
        </div>}
      </For>
    </>}
  </TestForm>
}

function Details(p: View) {
  const s = p.source
  const list = liveList<Trigger>("/api/triggers")
  const triggers = createMemo(() => new Map(list.items.filter(t => t.kind === "subscription").map(t => [t.id, t])))
  return <>
    <a href="#@sources" class="eyebrow trigger-back"><ChevronLeft /> Sources</a>
    <div class="catalog-title">
      <div class="trigger-line"><h1>{s.name}</h1><State item={s} issue={issue(s)} /></div>
      <Controls item={s} refresh={p.refresh} />
    </div>
    <p>{s.project} · {kind(s)} · Version {s.version}</p>
    <Show when={issue(s)}>{message => <div class="error">{message()}</div>}</Show>
    <Show when={list.error()}><div class="error" role="alert">{list.error()} <button onClick={list.refresh}>Retry</button></div></Show>
    <EventPanels configuration={<Configuration source={s} triggers={triggers()} />}
      history={<Events source={s} triggers={triggers()} />} test={<DryRun source={s} triggers={triggers()} />} />
  </>
}

export default function Sources(p: { hash: string }) {
  const list = liveList<Source>("/api/sources")
  const query = createMemo(() => new URLSearchParams(p.hash.split("?")[1]))
  const selected = createMemo(() => {
    const id = query().get("id"), project = query().get("project"), name = query().get("name")
    if (!id && !name) return
    return list.items.find(s => id ? s.id === id : s.project === project && s.name === name)
  })
  const [search, setSearch] = createSignal("")
  const [limit, setLimit] = createSignal(100)
  const visible = createMemo(() => {
    const q = search().trim().toLowerCase()
    return q ? list.items.filter(s => `${s.project}/${s.name} ${kind(s)} ${s.events?.join(" ") || ""}`.toLowerCase().includes(q)) : list.items
  })
  let root!: HTMLDivElement
  createEffect(() => p.hash, hash => {
    if (hash) root.closest(".scroll")?.scrollTo(0, 0)
  })
  return <div ref={root} class="triggers">
    <Show when={list.error()}><div class="error" role="alert">{list.error()} <button onClick={list.refresh}>Retry</button></div></Show>
    <Switch>
      <Match when={!list.loaded()}><Show when={!list.error()}><p>Loading sources…</p></Show></Match>
      <Match when={query().has("id") || query().has("name")}>
        <Show when={selected()} keyed fallback={<p>Source not found. <a class="link" href="#@sources">Back to sources</a></p>}>
          {s => <Details source={s} refresh={list.refresh} />}
        </Show>
      </Match>
      <Match when={true}>
        <a href="#@triggers" class="eyebrow trigger-back"><ChevronLeft /> Triggers</a>
        <div class="catalog-title"><h1>Sources</h1></div>
        <p>Sources receive events from external producers and webhooks. Subscriptions start runs; signal routes continue existing runs.</p>
        <Show when={list.items.length} fallback={
          <div class="sheet trigger-empty"><Radio /><strong>No sources yet</strong>
            <p>Define sources and subscriptions in <code>nebula.ts</code>, then publish the project.</p>
          </div>
        }>
          <div class="catalog-tools">
            <label class="search"><Search /><input type="search" aria-label="Search sources" placeholder="Search sources, projects and events…"
              value={search()} onInput={e => setSearch(e.currentTarget.value)} /></label>
          </div>
          <div class="sheet rows">
            <For each={visible().slice(0, limit())} fallback={<p class="missing">No matching sources. <button class="link"
              onClick={() => setSearch("")}>Clear search</button></p>}>
              {s => <Row source={s} refresh={list.refresh} />}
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
