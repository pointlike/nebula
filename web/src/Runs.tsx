import { createEffect, createMemo, createSignal, For, Match, onSettled, Show, Switch } from "solid-js"
import { ArrowUp, ChevronDown, LoaderCircle, Search, SlidersHorizontal, X } from "@lucide/solid"
import { key, type Pipeline } from "./catalog"
import { createPager, createRunPage, Pager, type Feed } from "./history"
import { RunLauncher } from "./RunLauncher"
import { ListHeading } from "./ListPage"
import { RunTable } from "./RunTable"
import { CopyButton, dateTime, label } from "./model"
import { runFilters, runsHref } from "./navRoutes"
import {
  advanced, captions, criteria, empty, historyCounts, historyFilters, historyPage, historyWindow, quick, ranges, sources,
  type Counts, type Filters, type HistoryPage, type HistoryWindow,
} from "./runHistory"
import { createRunMeta } from "./runMeta"
import "./runs.css"

type Props = {
  feed: Feed; admin: boolean; project?: string; phase: string; now: number
  projects: string[]; pipelines: Pipeline[]; hash: string
}

function FirstRun(p: { db: string }) {
  const command = () => `nebula run --db '${p.db.replaceAll("'", "'\\''")}' --id first --file README.md examples/manifest.ts`
  return <div class="runs-message runs-first">
    <p>No runs yet. Start a pipeline in another terminal to see it here.</p>
    <div><code>{command()}</code><CopyButton what="command" value={command()} /></div>
  </div>
}

type FilterProps = {
  project?: string; pipelines: Pipeline[]; filters: Filters
  change: (fields: Partial<Filters>) => void
  edit: (fields: Partial<Filters>) => void
}

// Build the picker only while open. A large catalog can be narrowed across
// all matching pipelines without putting thousands of options in the DOM.
function PipelineFilter(p: FilterProps) {
  const [query, search] = createSignal("")
  const options = createMemo(() => p.pipelines.filter(item => !p.project || item.project === p.project)
    .map(item => p.project ? item.pipeline : key(item)).sort())
  const limit = 256
  const matches = createMemo(() => {
    const term = query().trim().toLowerCase()
    return term ? options().filter(item => item.toLowerCase().includes(term)) : options()
  })
  const visible = createMemo(() => {
    const names = matches().slice(0, limit)
    if (matches().length > limit) {
      const exact = matches().find(name => name === query().trim())
      if (exact && !names.includes(exact)) names.unshift(exact)
    }
    if (p.filters.pipeline && !names.includes(p.filters.pipeline)) names.unshift(p.filters.pipeline)
    return names
  })
  return <>
    <Show when={options().length > limit}>
      <input type="search" aria-label="Find a pipeline" placeholder="Find a pipeline" value={query()}
        onInput={e => search(e.currentTarget.value)} />
    </Show>
    <label>Pipeline
      <select value={p.filters.pipeline} onChange={e => p.change({ pipeline: e.currentTarget.value })}>
        <option value="">All pipelines</option>
        <For each={visible()}>{name => <option>{name}</option>}</For>
        <Show when={matches().length > limit}><option disabled>Search to narrow results</option></Show>
      </select>
    </label>
  </>
}

function MoreFilters(p: FilterProps) {
  let menu!: HTMLDivElement
  let toggle!: HTMLButtonElement
  const [open, setOpen] = createSignal(false)
  function close() {
    setOpen(false)
    toggle.focus()
  }
  createEffect(open, shown => {
    if (!shown) return
    const outside = (e: Event) => { if (!menu.contains(e.target as Node)) setOpen(false) }
    document.addEventListener("pointerdown", outside)
    document.addEventListener("focusin", outside)
    return () => {
      document.removeEventListener("pointerdown", outside)
      document.removeEventListener("focusin", outside)
    }
  })
  return <div class="runs-menu" ref={menu} onKeyDown={e => {
    if (open() && e.key === "Escape") { e.preventDefault(); e.stopPropagation(); close() }
  }}>
    <button ref={toggle} class="runs-toggle" aria-label="Filters" title="Filters" aria-expanded={open() ? "true" : "false"}
      aria-controls={open() ? "runs-filters" : undefined} onClick={() => setOpen(v => !v)}>
      <SlidersHorizontal /><span>Filters</span>
    </button>
    <Show when={open()}>
      <div id="runs-filters" class="runs-filters" role="group" aria-label="More filters">
        <Show when={p.pipelines.length || p.filters.pipeline}><PipelineFilter {...p} /></Show>
        <label>Trigger
          <select value={p.filters.source} onChange={e => p.change({ source: e.currentTarget.value })}>
            <option value="">All triggers</option>
            <For each={sources}>{source => <option value={source}>{label(source)}</option>}</For>
          </select>
        </label>
        <label>Time range
          <select value={p.filters.range} onChange={e => p.change({ range: e.currentTarget.value })}>
            <option value="">All time</option>
            <For each={ranges}>{range => <option value={range.id}>{range.label}</option>}</For>
          </select>
        </label>
        <label>Revision
          <input type="search" autocomplete="off" spellcheck={false} placeholder="Revision prefix" value={p.filters.revision}
            onInput={e => p.edit({ revision: e.currentTarget.value })} />
        </label>
        <footer>
          <button class="link" onClick={() => p.change(advanced)}>Reset advanced</button>
          <button class="link" onClick={close}>Done</button>
        </footer>
      </div>
    </Show>
  </div>
}

const number = new Intl.NumberFormat("en-US")

function Controls(p: FilterProps & {
  counts: Counts; since?: number; inputRef: (el: HTMLInputElement) => void; remove: (key?: keyof Filters) => void
}) {
  const applied = createMemo(() => criteria.filter(key => p.filters[key].trim()))
  function description(key: keyof typeof captions) {
    const v = p.filters[key]
    const value = key === "range" && p.since ? `Since ${dateTime(p.since)}` : key === "source" ? label(v) : v
    return `${captions[key]}: ${value}`
  }
  return <>
    <div class="list-toolbar">
      <div class="list-tabs" role="group" aria-label="Quick filters">
        <For each={quick}>{name => {
          const phase = name === "all" ? "" : name
          return <button aria-pressed={p.filters.phase === phase ? "true" : "false"} onClick={() => p.change({ phase })}>
            {label(name)}<b>{p.counts[name] != null ? number.format(p.counts[name]!) : ""}</b>
          </button>
        }}</For>
      </div>
      <div class="list-tools">
        <label class="search"><Search />
          <input ref={p.inputRef} type="search" aria-label="Search runs" placeholder="Search runs…" title="Find a pipeline or run ID"
            autocomplete="off" spellcheck={false} value={p.filters.q} onInput={e => p.edit({ q: e.currentTarget.value })} />
        </label>
        <label class="filter list-status">{p.filters.phase ? label(p.filters.phase) : "All statuses"}<ChevronDown />
          <select aria-label="Run status" value={p.filters.phase} onChange={e => p.change({ phase: e.currentTarget.value })}>
            <option value="">All statuses</option>
            <For each={runFilters}>{phase => <option value={phase}>{label(phase)}</option>}</For>
          </select>
        </label>
        <MoreFilters {...p} />
      </div>
    </div>
    <Show when={applied().length}>
      <div class="runs-applied">
        <For each={applied()}>{key =>
          <button title={description(key)} aria-label={`Remove ${description(key)}`} onClick={() => p.remove(key)}>
            <span>{description(key)}</span><X />
          </button>
        }</For>
        <button class="link" onClick={() => p.remove()}>Clear filters</button>
      </div>
    </Show>
  </>
}

export default function Runs(p: Props) {
  let scroll!: HTMLDivElement
  let heading!: HTMLHeadingElement
  let input!: HTMLInputElement
  const applied = createMemo(() => historyFilters(p.hash, p.project, p.phase))
  const [filters, setFilters] = createSignal(applied)
  const pending = createMemo(() => filters().q !== applied().q || filters().revision !== applied().revision)
  const edit = (fields: Partial<Filters>) => setFilters(prev => ({ ...prev, ...fields }))
  function change(fields: Partial<Filters>, project = p.project) {
    const next = { ...filters(), ...fields }
    setFilters(next)
    location.hash = runsHref(project, next.phase, next)
  }
  // Keep the draft through quick filter clicks, cancel it on navigation, and
  // never open an intermediate stream for every typed search or revision.
  createEffect(() => pending() && runsHref(p.project, filters().phase, filters()), href => {
    if (!href) return
    const timer = setTimeout(() => {
      if (location.hash.slice(1) === p.hash) location.replace(href)
    }, 200)
    return () => clearTimeout(timer)
  })

  // Back from a run restores just the cursor stack for this history entry.
  // Rows always come from a new, authorized snapshot.
  const pager = createPager(applied, () => {
    const saved = window.history.state?.runs
    if (saved?.hash === p.hash) return saved.stack
  })
  // Capture an inclusive start once per range, never on a shell clock tick.
  const hours = createMemo(() => ranges.find(r => r.id === applied().range)?.hours)
  const since = createMemo(() => {
    const span = hours()
    if (span) return (Date.now() - span * 3600_000) * 1000
  })
  const request = createMemo<HistoryPage>(prev => historyPage(applied(), p.project, since(), pager.params(), prev))
  const params = () => request().params
  const history = createRunPage(p.feed, params, pending)
  const ready = createMemo(() => !history.loading() && history.source().connected)
  const meta = createRunMeta(() => p.feed.coordinator && ready() ? params() : undefined, () => history.runs)
  // Only bridge a status change. The stream replaces the rows first; optional
  // metadata can take longer. Never carry data through a disconnect or draft.
  const retain = createMemo(() => request().statusChange && p.feed.connected && !pending() &&
    !history.source().failed && (!ready() || meta.pending()))
  const counts = createMemo<Counts>(prev => {
    if (!ready()) return retain() && prev ? prev : {}
    if (!p.feed.next && p.feed.connected && !p.project && !criteria.some(k => applied()[k])) {
      return historyCounts(p.feed.runs, "")
    }
    const totals = retain() ? prev : meta.result()?.counts
    if (request().atStart && !history.next) return historyCounts(history.runs, p.phase, totals)
    return totals ?? {}
  })
  const [scrolled, setScrolled] = createSignal(false)
  const view = createMemo<HistoryWindow & { page: HistoryPage } | undefined>(prev => {
    if (!ready()) {
      if (retain() && prev) return { page: prev.page, rows: prev.rows }
      return
    }
    const page = request()
    const hold = scrolled() && page.atStart && prev?.page === page ? prev : undefined
    return { page, ...historyWindow(history.runs, history.next, hold) }
  })
  const updating = createMemo(() => !ready() && !!view())
  const [slow, setSlow] = createSignal(false)
  createEffect(updating, busy => {
    if (!busy) { setSlow(false); return }
    const timer = setTimeout(() => setSlow(true), 180)
    return () => clearTimeout(timer)
  })
  const second = createMemo(() => Math.floor(p.now / 1e6) * 1e6)
  const filtered = () => {
    const f = view()?.page.filters
    return f && (!!f.phase || criteria.some(key => f[key].trim()))
  }
  function reveal() {
    setScrolled(false)
    scroll.scrollTop = 0
    heading.focus({ preventScroll: true })
  }
  function page() {
    reveal()
    onSettled(() => {
      if (location.hash.slice(1) !== p.hash) return
      const runs = { hash: p.hash, stack: pager.stack() }
      window.history.replaceState({ ...window.history.state, runs }, "")
    })
  }
  function remove(key?: keyof Filters) {
    change(key ? { [key]: "" } : empty)
    input.focus()
  }
  createEffect(applied, () => { scroll.scrollTop = 0; setScrolled(false) })
  return <div class="runs scroll list-page" ref={scroll} onScroll={() => setScrolled(scroll.scrollTop > 0)}>
    <div class="catalog-body">
      <ListHeading title="Runs" projects={p.projects} project={p.project} onProject={name => change({ pipeline: "" }, name)}
        headingRef={el => heading = el}>
        <div class="runs-notice" role="status">
          <Show when={view()?.incoming} fallback={
            <Show when={slow()}><span class="runs-updating" title="Updating runs…"><LoaderCircle /><span>Updating runs…</span></span></Show>
          }>{notice =>
            <button class="runs-incoming" onClick={reveal} aria-label={notice()} title={notice()}><ArrowUp /><span>{notice()}</span></button>
          }</Show>
        </div>
        <RunLauncher pipelines={p.pipelines} project={p.project} admin={p.admin} />
      </ListHeading>
      <Controls project={p.project} pipelines={p.pipelines} filters={filters()} change={change} edit={edit}
        counts={counts()} since={since()} inputRef={el => input = el} remove={remove} />
      <Switch>
        <Match when={history.source().failed}>
          <div class="runs-message" role="alert">Could not connect to run history.
            <button class="link" onClick={() => history.source().retry?.()}>Retry</button>
          </div>
        </Match>
        <Match when={!view()}>
          <div class="runs-message" role="status">Loading runs…</div>
        </Match>
        <Match when={!p.feed.coordinator && !p.feed.runs.length && !p.project && !filtered() && view()?.page.atStart}>
          <FirstRun db={p.feed.database} />
        </Match>
        <Match when={!view()?.rows.length}>
          <div class="runs-message" role="status" aria-busy={updating() ? "true" : undefined}>
            <Show when={filtered()} fallback={view()?.page.atStart ? "No runs yet." : "No older runs."}>
              No matching runs. <button class="link" onClick={() => remove()}>Clear filters</button>
            </Show>
          </div>
        </Match>
        <Match when={view()?.rows.length}>
          <RunTable runs={view()?.rows} labels={meta.result()?.labels} held={retain() || !!view()?.incoming}
            scoped={!!p.project} now={second()} updating={updating()} />
        </Match>
      </Switch>
      <Show when={ready()}><Pager pager={pager} next={view()?.next} onPage={page} /></Show>
    </div>
  </div>
}
