import type { JSX } from "@solidjs/web"
import { createMemo, createSignal, For, Show } from "solid-js"
import { Tabs } from "./Tabs"
import { ArrowRight, ChevronRight, Circle, FlaskConical, Folder, History, Pause, Pencil, Play, RefreshCw, Search, Settings2, Trash2, TriangleAlert } from "@lucide/solid"
import { key, post } from "./catalog"
import { createAction, dateTime, label } from "./model"
import { editable, endpoint, link, liveList, type Source, type Trigger } from "./trigger"
import "./triggers.css"

export function Badge(p: { status: string }) {
  return <span class="state badge" data-outcome={p.status}><Circle fill="currentColor" />{label(p.status)}</span>
}

export function State(p: { item: Trigger | Source; issue: string }) {
  return <Badge status={p.item.paused ? "Paused" : p.issue ? "Needs attention" : "Active"} />
}

export function Controls(p: { item: Trigger | Source; base?: string; refresh: () => Promise<void> }) {
  const action = createAction()
  function change(operation: "pause" | "resume" | "delete") {
    const t = p.item
    if (operation === "delete" && (!editable(t) || !confirm(`Delete trigger ${t.name} for ${key(t)}? This cannot be undone.`))) return
    void action.run(async () => {
      try {
        await post(endpoint(t, operation), { version: t.version })
        if (operation === "delete" && p.base && location.hash === link(p.base, t.id)) location.replace(p.base)
      } finally { await p.refresh() }
    })
  }
  return <div class="trigger-controls">
    <button disabled={action.busy()} aria-label={`${p.item.paused ? "Resume" : "Pause"} ${p.item.name}`}
      onClick={() => change(p.item.paused ? "resume" : "pause")}>
      <Show when={p.item.paused} fallback={<><Pause /> Pause</>}><Play /> Resume</Show>
    </button>
    <Show when={editable(p.item) && p.base}>{base => <>
      <a href={link(base(), p.item.id) + "&edit"}><Pencil /> Edit</a>
      <button class="remove" disabled={action.busy()} onClick={() => change("delete")}><Trash2 /> Delete</button>
    </>}</Show>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
  </div>
}

// Key the outer lists by project or local date, so refreshes can update a row
// without replacing its focused controls or closing an open disclosure.
function groupBy<T>(items: T[], keyOf: (item: T) => string) {
  const groups = new Map<string, T[]>()
  for (const item of items) {
    const key = keyOf(item)
    if (!groups.has(key)) groups.set(key, [])
    groups.get(key)!.push(item)
  }
  return groups
}

export function ProjectRows<T extends Trigger | Source>(p: {
  items: T[]; scoped?: boolean; fallback: JSX.Element; children: (item: T) => JSX.Element
}) {
  const groups = createMemo(() => groupBy(p.items, item => item.project))
  return <For each={Array.from(groups().keys())} fallback={p.fallback}>{project =>
    <section class="trigger-project">
      <Show when={!p.scoped}>
        <h2><Folder /><a href={`#@pipelines/${project}`}>{project}</a><small>{groups().get(project)?.length}</small></h2>
      </Show>
      <div class="sheet rows"><For each={groups().get(project)}>{p.children}</For></div>
    </section>
  }</For>
}

export function ItemRow(p: {
  item: Trigger | Source; base: string; icon: JSX.Element; subtitle: string; issue: string
  refresh: () => Promise<void>; children: JSX.Element
}) {
  return <article class="trigger-row">
    <a class="pipe-label" href={link(p.base, p.item.id)} aria-label={`View ${p.item.name} details`}>
      <span class="glyph">{p.icon}</span>
      <div><strong>{p.item.name}</strong><p>{p.subtitle}</p></div>
      <ChevronRight class="trigger-chevron" />
    </a>
    <div class="trigger-summary">{p.children}</div>
    <State item={p.item} issue={p.issue} />
    <Controls item={p.item} refresh={p.refresh} />
    <Show when={p.issue}><div class="trigger-issue"><TriangleAlert />{p.issue}</div></Show>
  </article>
}

export function EventPanels(p: { configuration: JSX.Element; history: JSX.Element; test: JSX.Element }) {
  return <Tabs.Root class="sheet trigger-panels" defaultValue="configuration">
    <Tabs.List aria-label="Event details">
      <Tabs.Trigger value="configuration"><Settings2 /> Configuration</Tabs.Trigger>
      <Tabs.Trigger value="history"><History /> History</Tabs.Trigger>
      <Tabs.Trigger value="test"><FlaskConical /> Dry run</Tabs.Trigger>
    </Tabs.List>
    <Tabs.Content value="configuration">{p.configuration}</Tabs.Content>
    <Tabs.Content value="history" unmountOnExit>{p.history}</Tabs.Content>
    <Tabs.Content value="test">{p.test}</Tabs.Content>
  </Tabs.Root>
}

export function RunLink(p: { run?: string }) {
  return <Show when={p.run}>{run => <a class="link run-link" href={`#${encodeURIComponent(run())}`}>Run {run()} <ArrowRight /></a>}</Show>
}

const day = new Intl.DateTimeFormat(undefined, { dateStyle: "long" })
const clock = new Intl.DateTimeFormat(undefined, { timeStyle: "medium" })

export function Received(p: { at: number; duplicates?: number }) {
  return <div class="trigger-line">
    <time title={dateTime(p.at)}>{clock.format(p.at / 1000)}</time>
    <Show when={p.duplicates}><small>{p.duplicates} duplicate{p.duplicates === 1 ? "" : "s"}</small></Show>
  </div>
}

export function EventHistory<T extends { id: string; receivedAt: number; status: string }>(p: {
  url: string; name: "deliveries" | "events"; statuses: T["status"][]; hint?: JSX.Element
  searchText: (row: T) => string; children: (row: T, refresh: () => Promise<void>) => JSX.Element
}) {
  const list = liveList<T>(() => p.url)
  const [query, search] = createSignal("")
  const [status, filter] = createSignal("")
  const groups = createMemo(() => {
    const q = query().trim().toLowerCase()
    const rows = list.items.filter(row => (!status() || row.status === status()) &&
      (!q || p.searchText(row).toLowerCase().includes(q)))
    return groupBy(rows, row => day.format(row.receivedAt / 1000))
  })
  return <div class="trigger-history">
    <div class="trigger-line">
      <p>Last 100 {p.name} · {day.resolvedOptions().timeZone}</p>
      <button class="trigger-action" onClick={list.refresh}><RefreshCw /> Refresh</button>
    </div>
    {p.hint}
    <Show when={list.error()}><div role="alert" class="error">{list.error()}</div></Show>
    <Show when={list.items.length} fallback={
      <Show when={!list.error()}><p role="status">{list.loaded() ? `No ${p.name} yet.` : `Loading ${p.name}…`}</p></Show>
    }>
      <div class="catalog-tools">
        <label class="search"><Search /><input type="search" aria-label={`Search ${p.name}`} placeholder={`Search ${p.name}…`}
          value={query()} onInput={e => search(e.currentTarget.value)} /></label>
        <select aria-label={`Filter ${p.name} by status`} value={status()} onChange={e => filter(e.currentTarget.value)}>
          <option value="">All statuses</option>
          <For each={p.statuses}>{value => <option value={value}>{label(value)}</option>}</For>
        </select>
      </div>
      <For each={Array.from(groups().keys())} fallback={
        <p role="status">No matching {p.name}. <button class="link" onClick={() => { search(""); filter("") }}>Clear filters</button></p>
      }>{date => <section>
        <h3>{date} <small>{groups().get(date)?.length}</small></h3>
        <For each={groups().get(date)}>{row => p.children(row, list.refresh)}</For>
      </section>}</For>
    </Show>
  </div>
}

export function TestForm<T extends object>(p: {
  url: string; hint: string; jsonLabel?: string; example: unknown; extraFields?: JSX.Element
  payload?: (value: unknown, data: FormData) => unknown; children: (result: T) => JSX.Element
}) {
  const action = createAction()
  const [result, setResult] = createSignal<T>()
  function test(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const data = new FormData(e.currentTarget)
    void action.run(async () => {
      setResult(undefined)
      const value = data.has("payload") ? JSON.parse(String(data.get("payload"))) : {}
      const payload = p.payload ? p.payload(value, data) : value
      const response = await post<T>(p.url, { payload })
      setResult(() => response)
    })
  }
  return <div class="trigger-test">
    <form onSubmit={test} onInput={() => setResult(undefined)}>
      <p>{p.hint}</p>
      <Show when={p.jsonLabel}>
        <fieldset disabled={action.busy()}>
          {p.extraFields}
          <label>{p.jsonLabel} (JSON)
            <textarea name="payload" required rows="10" spellcheck={false} defaultValue={JSON.stringify(p.example, null, 2)} />
          </label>
        </fieldset>
      </Show>
      <button type="submit" class="primary" disabled={action.busy()}><FlaskConical /> {action.busy() ? "Testing…" : "Run test"}</button>
      <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    </form>
    <div class="trigger-result" role="status">
      <h3>Test result</h3>
      <Show when={result()} keyed fallback={<p>{action.busy() ? "Testing…" : "Run a test to preview the outcome."}</p>}>
        {value => p.children(value)}
      </Show>
    </div>
  </div>
}
