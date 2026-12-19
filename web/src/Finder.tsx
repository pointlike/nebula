import { createEffect, createMemo, createSignal, For, onSettled, Show } from "solid-js"
import { ChevronRight, Search, Workflow, X, type LucideIcon } from "@lucide/solid"
import { href, key, title, type Catalog } from "./catalog"
import { createRunSearch, Pager, type Feed } from "./history"
import { dateTime, elapsed, label, runHref, runPhase, Status, type Run } from "./model"
import { runNote } from "./RunPhase"
import type { Destination } from "./Navigation"

type Props = {
  runs: boolean; feed: Feed; current?: string; pages: Destination[]; catalog?: Catalog
  now: number; close: () => void
}
type Result = {
  group: string; href: string; name: string; detail?: string; icon?: LucideIcon; run?: Run
}

export function Finder(p: Props) {
  const [all, setAll] = createSignal(() => p.runs)
  const [query, setQuery] = createSignal("")
  const [index, setIndex] = createSignal(0)
  const history = createRunSearch(p.feed, () => all() ? query().trim() : "")
  let input!: HTMLInputElement
  let list!: HTMLDivElement

  // Keep the permission-filtered commands and catalog independent of live run updates.
  const term = createMemo(() => query().trim().toLowerCase())
  const commands = createMemo(() => {
    const rows: Result[] = []
    if (all()) return rows
    const q = term()
    for (const page of p.pages) {
      if (page.path.includes("?")) continue
      const match = !q || `${page.name} ${page.group}`.toLowerCase().includes(q)
      const views = "views" in page ? page.views.filter(view => match || view.name.toLowerCase().includes(q)) : []
      // Prefer a named view over a parent path match (e.g. "Grants" in @access/grants).
      if (match || !views.length && page.path.includes(q)) {
        rows.push({ group: page.group, href: "#" + page.path, name: page.name, icon: page.icon })
      }
      for (const view of views) {
        rows.push({ group: page.group, href: `#${page.path}?view=${view.id}`, name: view.name, icon: view.icon })
      }
    }
    let shown = 0
    for (const pipe of p.catalog?.pipelines || []) {
      const name = title(pipe), detail = key(pipe)
      if (q && !`${detail} ${name}`.toLowerCase().includes(q)) continue
      rows.push({ group: "Pipelines", href: href(pipe), name, detail, icon: Workflow })
      if (++shown === 6) break
    }
    return rows
  })
  // Switching to All runs carries the same query into server-side history.
  const results = createMemo(() => {
    const rows = commands().slice()
    const q = term()
    let shown = 0
    for (const run of all() ? history.runs : p.feed.runs) {
      if (!all() && q && !`#${run.id} ${run.name} ${run.project ? key(run) : ""}`.toLowerCase().includes(q)) continue
      rows.push({ group: all() ? "" : "Recent runs", href: runHref(run.id),
        name: run.name || run.id, detail: run.name ? run.id : undefined, run })
      if (!all() && ++shown === 6) break
    }
    return rows
  })
  const active = () => index() < results().length ? index() : 0
  const empty = () => {
    if (!all()) return "No matches in this workspace."
    if (history.loading()) return "Loading runs…"
    return query().trim() || history.phase() || !history.pager.atStart() ? "No matching runs." : "No runs yet."
  }
  onSettled(() => { input.focus() })
  createEffect(() => [all(), query(), history.phase(), history.pager.params()], () => {
    setIndex(0)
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
    setIndex(next)
    list.querySelector(`#finder-${next}`)?.scrollIntoView({ block: "nearest" })
  }
  return <div class="shell-finder">
    <div class="finder-head">
      <h2 id="finder-title">{all() ? "All runs" : "Command palette"}</h2>
      <button class="icon" title="Close (Esc)" aria-label="Close" onClick={p.close}><X /></button>
    </div>
    <div class="finder-tools">
      <label class="search"><Search />
        <input ref={input} autofocus autocomplete="off" spellcheck={false} role="combobox" aria-expanded="true"
          aria-controls="finder-list" aria-autocomplete="list" aria-activedescendant={results().length ? `finder-${active()}` : undefined}
          aria-label={all() ? "Search runs" : "Search commands, pipelines and recent runs"}
          placeholder={all() ? "Run ID or pipeline…" : "Go to a page, pipeline or recent run…"}
          value={query()} onInput={e => setQuery(e.currentTarget.value)} onKeyDown={navigate} />
      </label>
      <Show when={all()}>
        <select aria-label="Filter by run phase" value={history.phase()} onChange={e => history.filter(e.currentTarget.value)}>
          <option value="">All phases</option>
          <For each={["queued", "running", "waiting", "passed", "failed", "canceled", "interrupted"]}>{s => <option value={s}>{label(s)}</option>}</For>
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
          onPointerMove={() => setIndex(i())} onClick={p.close}>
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
      <Pager pager={history.pager} next={history.next} />
    </Show>
  </div>
}
