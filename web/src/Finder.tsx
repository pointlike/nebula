import { createEffect, createMemo, createSignal, For, onSettled, Show } from "solid-js"
import { ChevronRight, Folder, ListOrdered, Play, Search, Workflow, X, type LucideIcon } from "@lucide/solid"
import { canRun, href, key, title, type Catalog, type Pipeline } from "./catalog"
import { queueHref } from "./cluster/types"
import { createRunSearch, Pager, type Feed } from "./history"
import { dateTime, elapsed, label, runHref, runPhase, Status, type Run } from "./model"
import { projectHref, runFilters } from "./navRoutes"
import { runNote } from "./RunPhase"
import type { Destination } from "./Navigation"

type Props = {
  runs: boolean; feed: Feed; current?: string; pages: Destination[]; catalog?: Catalog
  projects: string[]; admin: boolean; now: number; close: () => void
}
type Result = {
  group?: string; href: string; name: string; detail?: string; icon?: LucideIcon; run?: Run
}

// Count all matches, but only build links for the visible ones. An exact ID
// or path should still win when many earlier results contain the same text.
function group<T>(name: string, limit = 6) {
  const items: T[] = []
  let total = 0
  return {
    add(item: T, exact: boolean) {
      total++
      if (exact) items.unshift(item)
      else if (items.length < limit) items.push(item)
      if (items.length > limit) items.pop()
    },
    rows(render: (item: T) => Result) {
      const group = total > limit ? `${name} · ${limit} of ${total}` : name
      return items.map(item => ({ ...render(item), group }))
    },
  }
}

function pageResults(pages: Destination[], q: string) {
  const rows: Result[] = []
  for (const page of pages) {
    const match = `${page.name} ${page.group}`.toLowerCase().includes(q)
    const views = "views" in page ? page.views.filter(view => match || view.name.toLowerCase().includes(q)) : []
    // Prefer a named view over a parent path match (e.g. "Grants" in @access/grants).
    if (match || !views.length && page.path.includes(q)) {
      rows.push({ group: page.group, href: "#" + page.path, name: page.name, icon: page.icon })
    }
    for (const view of views) {
      rows.push({ group: page.group, href: `#${page.path}?view=${view.id}`, name: view.name, icon: view.icon })
    }
  }
  return rows
}

function runResult(run: Run): Result {
  const path = run.project && run.pipeline ? key(run) : ""
  const name = run.name || path
  const detail = path && path !== name ? `#${run.id} · ${path}` : `#${run.id}`
  return { href: runHref(run.id), name: name || run.id, detail: name ? detail : undefined, run }
}

// Preserve the input as typed while accepting both #ID and copied run links.
function parseSearch(value: string) {
  const input = value.trimStart().replace(/\s*\/\s*/g, "/")
  let text = input.trimEnd()
  const link = text.match(/^(?:https?:\/\/[^#]*)?#([^?]*)/i)
  if (link) {
    text = link[1].trim()
    try { text = decodeURIComponent(text) } catch { /* A literal ID can contain %. */ }
  }
  return { text, term: text.toLowerCase(), byID: !!link, launch: /^run\s/i.test(input) }
}

export function Finder(p: Props) {
  const [all, setAll] = createSignal(() => p.runs)
  const [query, setQuery] = createSignal("")
  const [selected, select] = createSignal<string>()
  const search = createMemo(() => parseSearch(query()))
  const history = createRunSearch(p.feed, () => all() ? search().text : "")
  let input!: HTMLInputElement
  let list!: HTMLDivElement

  // Index only on demand. Live run updates never invalidate catalog or page matches.
  const projects = createMemo(() => p.projects.map(name => ({ name, text: name.toLowerCase() })), { lazy: true })
  const pipelines = createMemo(() => p.catalog?.pipelines.map(pipe => ({
    pipe, path: key(pipe).toLowerCase(), title: title(pipe).toLowerCase(),
  })) || [], { lazy: true })
  const commands = createMemo(() => {
    const { term, byID, launch } = search()
    if (all() || !term || byID) return { links: [], actions: [], actionsOnly: false }
    const pages = p.pages
    const browse = pages.some(page => page.path === "@pipelines")
    const actionsOnly = launch && browse
    const links = actionsOnly ? [] : pageResults(pages, term)
    if (!actionsOnly && pages.some(page => page.path === "@overview")) {
      const matches = group<string>("Projects")
      for (const project of projects()) {
        if (project.text.includes(term)) matches.add(project.name, project.text === term)
      }
      links.push(...matches.rows(name => ({ name, href: projectHref("@overview", name), icon: Folder })))
    }
    if (!actionsOnly && pages.some(page => page.path === "@cluster/queues")) {
      const queues = group<string>("Queues")
      for (const name of p.catalog?.queues || []) {
        const text = name.toLowerCase()
        if (`${text} queue`.includes(term)) queues.add(name, text === term)
      }
      links.push(...queues.rows(name => ({ name, href: queueHref(name), icon: ListOrdered })))
    }
    const matches = group<Pipeline>("Pipelines")
    const actions = group<Pipeline>("Actions")
    if (browse) {
      const filter = actionsOnly ? term.slice(3).trimStart() : term
      const admin = p.admin
      for (const entry of pipelines()) {
        if (!entry.path.includes(filter) && !entry.title.includes(filter)) continue
        const exact = entry.path === filter
        if (!actionsOnly) matches.add(entry.pipe, exact)
        if (canRun(entry.pipe, admin)) actions.add(entry.pipe, exact)
      }
    }
    links.push(...matches.rows(pipe => ({ href: href(pipe), name: title(pipe), detail: key(pipe), icon: Workflow })))
    return { links, actionsOnly, actions: actions.rows(pipe => ({
      href: href(pipe) + "/run", name: `Run ${pipe.project} / ${pipe.pipeline}`, detail: "Open launch form", icon: Play,
    })) }
  })
  const results = createMemo(() => {
    if (all()) return history.runs.map(runResult)
    const { links, actions, actionsOnly } = commands()
    if (actionsOnly) return actions
    const { term, byID } = search()
    if (!term) return p.feed.runs.slice(0, 5).map(run => ({ ...runResult(run), group: "Recent runs" }))
    const recent = group<Run>("Recent runs", 5)
    for (const run of p.feed.runs) {
      const text = byID ? run.id : `${run.id} ${run.name} ${run.project ? key(run) : ""}`
      if (text.toLowerCase().includes(term)) recent.add(run, run.id.toLowerCase() === term)
    }
    return [...links, ...recent.rows(runResult), ...actions]
  })
  // A new run can arrive between moving the highlight and pressing Enter.
  const active = createMemo(() => {
    const target = selected()
    return target ? Math.max(0, results().findIndex(row => row.href === target)) : 0
  })
  const empty = () => {
    if (!all()) return search().term ? "No matches in this workspace." : "No recent runs."
    if (history.source().failed) return "Could not connect to run history."
    if (history.loading()) return "Loading runs…"
    return query().trim() || history.phase() || !history.pager.atStart() ? "No matching runs." : "No runs yet."
  }
  onSettled(() => { input.focus() })
  createEffect(() => [all(), query(), history.phase(), history.pager.params()], () => {
    select(undefined)
    list.scrollTop = 0
  })
  function searchAll() {
    setAll(true)
    input.focus()
  }
  function navigate(e: KeyboardEvent) {
    if (e.isComposing || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return
    const count = results().length
    if (e.key === "Enter") {
      e.preventDefault()
      if (count) list.querySelector<HTMLAnchorElement>("[aria-selected=true]")?.click()
      else if (!all()) searchAll()
    }
    if (!count || (e.key !== "ArrowDown" && e.key !== "ArrowUp")) return
    e.preventDefault()
    const next = (active() + (e.key === "ArrowDown" ? 1 : -1) + count) % count
    select(results()[next].href)
    list.querySelector(`#finder-${next}`)?.scrollIntoView({ block: "nearest" })
  }
  return <div class="shell-finder">
    <div class="finder-head">
      <h2 id="finder-title">{all() ? "All runs" : "Search workspace"}</h2>
      <button class="icon" title="Close (Esc)" aria-label="Close" onClick={p.close}><X /></button>
    </div>
    <div class="finder-tools">
      <label class="search"><Search />
        <input ref={input} autofocus autocomplete="off" spellcheck={false} role="combobox" aria-expanded="true"
          aria-controls="finder-list" aria-autocomplete="list" aria-activedescendant={results().length ? `finder-${active()}` : undefined}
          aria-label={all() ? "Search runs" : "Search workspace"}
          placeholder={all() ? "Run ID or pipeline…" : "Find a project, pipeline, run or page…"}
          value={query()} onInput={e => setQuery(e.currentTarget.value)} onKeyDown={navigate} />
      </label>
      <Show when={all()}>
        <select aria-label="Filter by run phase" value={history.phase()} onChange={e => history.filter(e.currentTarget.value)}>
          <option value="">All phases</option>
          <For each={runFilters}>{s => <option value={s}>{label(s)}</option>}</For>
        </select>
      </Show>
    </div>
    <div class="finder-list" ref={list} id="finder-list" role="listbox" aria-label="Results">
      <For each={results()}>{(item, i) => <>
        <Show when={item.group && results()[i() - 1]?.group !== item.group}>
          <div class="finder-group" role="presentation">{item.group}</div>
        </Show>
        <a id={`finder-${i()}`} href={item.href} role="option" tabindex={-1}
          aria-selected={active() === i() ? "true" : "false"} aria-current={item.run?.id && item.run.id === p.current ? "page" : undefined}
          aria-description={item.group} onPointerMove={() => select(item.href)} onClick={p.close}>
          <Show when={item.icon} keyed>{Icon => <Icon />}</Show>
          <Show when={item.run}>{run => <Status value={runPhase(run())} />}</Show>
          <div><strong>{item.name}</strong><Show when={item.detail}><span>{item.detail}</span></Show>
            <Show when={item.run && runNote(item.run)}>{note => <span>{note()}</span>}</Show>
          </div>
          <Show when={item.run}>{run =>
            <div class="finder-time">{label(runPhase(run()))} · {elapsed(run(), run().endedAt || p.now)}
              <time>{run().startedAt ? dateTime(run().startedAt!) : ""}</time>
            </div>
          }</Show>
        </a>
      </>}</For>
    </div>
    <Show when={!results().length}><p role="status">{empty()}</p></Show>
    <Show when={all()} fallback={
      <button class="finder-all" onClick={searchAll}><Search />Search all runs <ChevronRight /></button>
    }>
      <Pager pager={history.pager} next={history.next} onPage={() => input.focus()} />
    </Show>
  </div>
}
