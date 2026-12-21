import { createEffect, createMemo, createSignal, createStore, For, onCleanup, onSettled, Show, untrack } from "solid-js"
import type { JSX } from "@solidjs/web"
import {
  ArrowDown, ArrowUpRight, Check, ChevronDown, ChevronUp, Circle, CircleAlert, Clock3, Copy, Download,
  Link2, Maximize, Minimize, Search, WrapText, X,
} from "@lucide/solid"
import { anchorRow, foldWidth, highlights, includes, indexOutput, key, lineHeight, offsets, rowAt, type LogLine, type LogRange } from "./window"
import "./logs.css"

type Anchor = { line: LogLine; row: number; offset: number; left: number }
const inset = 8
const linkKey = (range?: LogRange) => range ? `${range.id}:${range.from}:${range.to}` : ""
function reading(scope?: number) {
  const [state, update] = createStore({
    query: "", hit: 0, stream: "", attempt: undefined as number | undefined, wrap: true,
    time: scope == null && matchMedia("(min-width: 700px)").matches,
  })
  const [expanded, toggle] = createSignal(new Set<string>())
  return {
    scope, state, update, expanded, toggle,
    anchor: undefined as Anchor | undefined, seen: undefined as number | undefined, visited: false, link: "",
  }
}
type Reading = ReturnType<typeof reading>

// The run owns the data and the bookmarks. The inspector and the workspace
// take turns displaying the same bookmark, regardless of their pixel widths.
type Source = {
  filename: string
  // The run supplies the current scope, including a bounded attempt or
  // all steps. Do not rescan the journal in each consumer.
  lines: () => LogLine[]
  steps: () => number[]
  name: (id: number) => string
  attempts: (id: number) => number
  phase: (id: number | undefined, attempt: number) => string
  stamp: (at: number) => string
  range: () => LogRange | undefined
  href: (id?: number, range?: LogRange, inspector?: boolean) => string
  loading?: () => boolean
  modal?: () => boolean
  number?: (id: number) => number
}
export function createLogBook(source: Source) {
  const pages = new Map<number | undefined, Reading>()
  const [revision, refresh] = createSignal(0)
  function page(scope?: number) {
    revision()
    if (!pages.has(scope)) pages.set(scope, reading(scope))
    return pages.get(scope)!
  }
  function reset(id?: number) {
    if (id == null) pages.clear()
    else pages.delete(id)
    refresh(n => n + 1)
  }
  return { ...source, page, reset }
}
export type Logs = ReturnType<typeof createLogBook>
type ViewerProps = { logs: Logs; scope?: number; inspector?: boolean; partial?: boolean; focusTabs?: JSX.Element }

export function LogViewer(p: ViewerProps) {
  // A bounded tail has relative line numbers. Its scroll anchor and folds
  // would point at unrelated lines after opening the complete journal.
  const bookmark = createMemo(() => p.partial ? reading(p.scope) : p.logs.page(p.scope))
  const tabs = createMemo(() => p.focusTabs)
  let root!: HTMLDivElement
  const [full, setFull] = createSignal(false)
  function fullscreen() {
    if (document.fullscreenElement === root) void document.exitFullscreen()
    else if (full() || !document.fullscreenEnabled) setFull(!full())
    else root.requestFullscreen().catch(() => setFull(true))
  }
  return <div ref={root} class="log-viewer" data-full={full()} data-inspector={p.inspector && tabs() == null} data-focus-tabs={tabs() != null}
    onFullscreenChange={() => setFull(document.fullscreenElement === root)}>
    <Show when={bookmark()} keyed>{page =>
      <Console {...p} focusTabs={tabs()} inspector={p.inspector || tabs() != null} page={page} full={full()} fullscreen={fullscreen} />
    }</Show>
  </div>
}

function Console(p: ViewerProps & { page: Reading; full: boolean; fullscreen: () => void }) {
  const page = p.page
  const { scope, state, update } = page
  const { href, stamp, name, steps, number = id => id } = p.logs
  const focus = () => p.focusTabs != null
  const range = () => p.partial ? undefined : p.logs.range()
  const source = () => p.logs.lines()
  const options = createMemo(() => {
    const attempts = new Set<number>(), streams = new Set<string>()
    for (const line of source()) {
      attempts.add(line.attempt)
      streams.add(line.stream)
    }
    if (scope != null && p.logs.attempts(scope)) attempts.add(p.logs.attempts(scope))
    return { attempts: [...attempts].sort((a, b) => a - b), streams: [...streams] }
  })
  const attempts = () => options().attempts
  const attempt = () => state.attempt ?? (scope != null ? attempts().at(-1) ?? 0 : 0)
  const phase = createMemo(() => p.logs.phase(scope, attempt()))
  const lines = createMemo(() => {
    const n = attempt(), stream = state.stream
    if (!stream && (!n || attempts().length === 1 && attempts()[0] === n)) return source()
    return source().filter(line => (!stream || line.stream === stream) && (!n || line.attempt === n))
  })
  const index = createMemo(() => indexOutput(lines(), state.query, page.expanded(), range()))
  const hits = () => index().hits
  const hit = () => Math.min(state.hit, hits().length - 1)
  const currentHit = createMemo(() => hits()[hit()])
  const cause = () => index().cause
  const [paused, pause] = createSignal(page.seen)
  const unread = () => lines().length - (paused() ?? lines().length)
  const live = () => phase() === "running"
  const [top, scroll] = createSignal(0)
  const [size, resize] = createSignal({ height: 0, columns: 1, unit: 1 })
  // Opening the find bar changes the viewport height, not the wrap points.
  const columns = createMemo(() => state.wrap ? size().columns : Infinity)
  const y = createMemo(() => offsets(index().rows, columns()))
  const height = () => y().at(-1)!
  const first = createMemo(() => rowAt(y(), top()))
  const visible = createMemo(() => size().height ? index().rows.slice(Math.max(0, first() - 6), rowAt(y(), top() + size().height) + 7) : [])
  let viewport!: HTMLDivElement, measure!: HTMLDivElement, unit!: HTMLSpanElement, search!: HTMLInputElement
  let searchToggle!: HTMLButtonElement
  const [searching, setSearching] = createSignal(untrack(() => !!state.query))
  let jump: "default" | "match" | "link" | undefined = page.visited ? undefined : "default"

  function remember(tail: boolean) {
    const position = viewport.scrollTop - inset
    const row = rowAt(y(), position)
    const line = index().rows[row]?.line
    page.anchor = tail || !line ? undefined : { line, row, offset: position - y()[row], left: viewport.scrollLeft }
    page.seen = tail ? undefined : page.seen ?? lines().length
    pause(page.seen)
    scroll(viewport.scrollTop)
  }
  function end() {
    viewport.scrollTop = viewport.scrollHeight
    remember(true)
  }
  function onScroll() {
    // Resizing and programmatic jumps also emit scroll events. Don't resume
    // following while reading a match or scrolling horizontally at the tail.
    if (viewport.scrollTop === top()) {
      if (page.anchor) page.anchor.left = viewport.scrollLeft
      return
    }
    remember(viewport.scrollTop + viewport.clientHeight >= viewport.scrollHeight - 1)
  }
  function reveal(row: number, column = 0, before = size().height * .38) {
    const fold = index().rows[row].count > 1 ? foldWidth : 0
    const width = Math.max(1, columns() - fold)
    const context = Math.floor(before / lineHeight)
    viewport.scrollTop = inset + y()[row] + (Math.floor(column / width) - context) * lineHeight
    viewport.scrollLeft = state.wrap ? 0 : (column + fold - size().columns / 2) * size().unit
    remember(false)
  }
  // Only data, sizing and deliberate jumps can move the viewport. Ordinary
  // scrolling updates the small visible slice, never the index or prefix sums.
  createEffect(() => ({
    offsets: y(), size: size(), hit: hit(), range: range(), loading: p.logs.loading?.(),
    failure: focus() && phase() === "failed" && cause() >= 0,
  }), ({ failure, loading }, previous) => untrack(() => {
    if (!size().height) return
    const { rows } = index()
    // Keep a pending link or search until the first live batch arrives.
    if (!rows.length && (loading || focus() && !source().length)) return
    const link = linkKey(range())
    if (range() && page.link !== link) {
      jump = "link"
      // A shared range can cross retries or contain more than one stream.
      if ((attempt() || state.stream) && source().some(line => includes(range(), line) &&
          (attempt() && line.attempt !== attempt() || state.stream && line.stream !== state.stream))) {
        update(s => { s.stream = ""; s.attempt = 0 })
        return
      }
    }
    page.link = link
    page.visited = true
    const target = jump
    jump = undefined
    if (!rows.length) return end()
    if (target === "link") {
      const row = rows.findIndex(row => includes(range(), row.line))
      if (row >= 0) return reveal(row)
    }
    if (target === "match" && hit() >= 0) {
      const match = hits()[hit()]
      return reveal(match.row, match.column)
    }
    // A reader can pause before the first line exists to bookmark.
    if (focus() && page.seen === 0 && !page.anchor) return remember(false)
    // The failed status and its diagnostic can arrive in either order. Only
    // redirect a reader who's still following when both first become known.
    const justFailed = failure && !previous?.failure && page.seen == null &&
      !range() && !searching() && !state.stream && state.attempt == null
    if (target === "default" || justFailed) {
      if (phase() === "failed" && cause() >= 0) {
        return reveal(cause(), 0, focus() ? Math.min(size().height * .16, 64) : undefined)
      }
      return end()
    }
    const saved = page.anchor
    if (!saved) return end()
    // Resizing or showing search leaves the bookmarked row in place.
    const row = rows[saved.row]?.line === saved.line ? saved.row : anchorRow(rows, saved.line)
    if (row < 0 || (page.seen ?? 0) > lines().length) return end()
    const lastWrap = y()[row + 1] - y()[row] - lineHeight
    viewport.scrollTop = inset + y()[row] + Math.min(saved.offset, lastWrap + saved.offset % lineHeight)
    viewport.scrollLeft = saved.left
    remember(false)
  }))

  function find(query: string) {
    jump = query ? "match" : undefined
    update(s => { s.query = query; s.hit = 0 })
  }
  function openSearch() {
    if (focus()) setSearching(true)
    onSettled(() => {
      search.focus()
      search.select()
    })
  }
  function closeSearch() {
    find("")
    if (!focus()) return search.focus()
    setSearching(false)
    searchToggle.focus({ preventScroll: true })
  }
  function next(delta: number) {
    if (!hits().length) return
    const i = (hit() + delta + hits().length) % hits().length
    if (i === hit()) return reveal(hits()[i].row, hits()[i].column)
    jump = "match"
    update(s => { s.hit = i })
  }
  function filter(stream: string, attempt: number | undefined) {
    jump = state.query ? "match" : "default"
    page.seen = undefined
    update(s => { s.stream = stream; s.attempt = attempt; s.hit = 0 })
    if (range()) location.hash = href(scope, undefined, p.inspector)
  }
  function keydown(e: KeyboardEvent) {
    const open = (e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "f" ||
      e.key === "/" && !(e.target instanceof HTMLInputElement)
    if (!open && e.key !== "F3" && e.key !== "Escape" && e.key !== "Enter") return
    if (focus() && (e.defaultPrevented || e.altKey || e.target instanceof HTMLInputElement && e.target !== search)) return
    if (e.isComposing || p.logs.modal?.() || e.target instanceof Element && e.target.closest("textarea,select,[contenteditable]")) return
    if (open || e.key === "F3" && focus() && !searching()) {
      e.preventDefault()
      e.stopPropagation()
      openSearch()
    } else if (e.key === "F3" || e.key === "Enter" && e.target === search) {
      e.preventDefault()
      next(e.shiftKey ? -1 : 1)
    } else if (e.key === "Escape" && (e.target === search || p.full || focus() && searching())) {
      e.preventDefault()
      e.stopPropagation()
      if (focus()) closeSearch()
      else if (e.target === search && state.query) find("")
      else if (p.full) p.fullscreen()
      else viewport.focus()
    }
  }
  // Keep the virtual list to one line-link tab stop. Arrow keys move that
  // focus into the overscan rows, scrolling the next window into view.
  function moveFocus(e: KeyboardEvent) {
    if (!(e.target instanceof HTMLAnchorElement) || !e.target.classList.contains("log-number")) return
    const row = e.target.parentElement!
    const next = e.key === "ArrowDown" ? row.nextElementSibling : e.key === "ArrowUp" ? row.previousElementSibling : null
    if (!next) return
    e.preventDefault()
    next.querySelector<HTMLAnchorElement>(".log-number")?.focus()
  }
  onSettled(() => {
    const ro = new ResizeObserver(() => {
      const unitWidth = unit.getBoundingClientRect().width / 20
      if (!unitWidth || !viewport.clientHeight) return
      resize({ height: viewport.clientHeight, columns: Math.max(1, Math.floor(measure.clientWidth / unitWidth)), unit: unitWidth })
    })
    for (const el of [viewport, measure, unit]) ro.observe(el)
    window.addEventListener("keydown", keydown, true)
    return () => { ro.disconnect(); window.removeEventListener("keydown", keydown, true) }
  })

  function select(e: MouseEvent, line: LogLine) {
    if (e.metaKey || e.ctrlKey || e.altKey) return
    e.preventDefault()
    const anchor = range()
    const from = e.shiftKey && anchor?.id === line.id ? anchor.from : line.number
    const selected = anchor?.id === line.id && anchor.from === line.number && anchor.to === line.number
      ? undefined : { id: line.id, from, to: line.number }
    page.link = linkKey(selected)
    remember(false)
    location.hash = href(scope, selected, p.inspector)
  }
  function fold(line: LogLine) {
    const next = new Set(page.expanded())
    if (!next.delete(key(line))) next.add(key(line))
    page.toggle(next)
  }
  const markers = createMemo(() => {
    const ticks = new Set<number>()
    for (const { row } of hits()) ticks.add(Math.round(1000 * y()[row] / height()))
    return Array.from(ticks, tick => `M0 ${tick}h1`).join("")
  })
  function contents() {
    const output = state.query ? index().rows.filter(row => row.matches.length).map(row => row.line) : lines()
    return output.map(line =>
      (state.time ? stamp(line.at) + " " : "") +
      (scope == null ? `[${name(line.id)}] ` : "") + line.text).join("\n")
  }
  const searchBox = <div class="log-search" hidden={focus() && !searching()}>
    <Search />
    <input ref={search} type="search" value={state.query} aria-label="Search logs" placeholder="Search logs"
      onInput={e => find(e.currentTarget.value)} />
    <Show when={focus() || state.query} fallback={<kbd>/</kbd>}>
      <span role="status">{state.query && (hits().length ? `${hit() + 1} / ${hits().length}` : "No results")}</span>
      <button class="tiny" title="Previous match (Shift+Enter)" disabled={!hits().length} onClick={() => next(-1)}><ChevronUp /></button>
      <button class="tiny" title="Next match (Enter)" disabled={!hits().length} onClick={() => next(1)}><ChevronDown /></button>
      <button class="tiny" title={focus() ? "Close search" : "Clear search"} onClick={closeSearch}><X /></button>
    </Show>
  </div>
  return <>
    <div class="log-tools">
      {p.focusTabs}
      <div class="log-filters" hidden={focus() && !source().length}>
        <Show when={!p.inspector}>
          <Show when={steps().length <= 200} fallback={
            <input class="log-jump" type="number" min="1" placeholder="All steps" aria-label="Log step number"
              value={scope ?? ""} onChange={e => {
                const id = e.currentTarget.valueAsNumber
                if (!e.currentTarget.value || steps().includes(id)) location.hash = href(id || undefined)
                else e.currentTarget.value = String(scope ?? "")
              }} />
          }>
          <label class="picker log-scope"><span>{scope == null ? "All steps" : name(scope)}</span><ChevronDown />
            <select aria-label="Log step" value={scope ?? ""} onChange={e => {
              const value = e.currentTarget.value
              location.hash = href(value ? Number(value) : undefined)
            }}>
              <option value="">All steps</option>
              <For each={steps()}>{id =>
                <option value={id}>#{number(id)} {name(id)}</option>
              }</For>
            </select>
          </label>
          </Show>
        </Show>
        <label class="picker"><span>{state.stream || <>All<span class="log-long"> streams</span></>}</span><ChevronDown />
          <select aria-label="Log stream" value={state.stream} onChange={e => filter(e.currentTarget.value, focus() ? state.attempt : attempt())}>
            <option value="">All streams</option>
            <For each={options().streams}>{stream => <option>{stream}</option>}</For>
          </select>
        </label>
        <Show when={attempts().length > 1} fallback={
          <Show when={scope != null && attempts().length && (!focus() || attempts()[0] > 1)}>
            <span class="log-attempt"><span class="log-long">Attempt </span><span class="log-short">#</span>{attempts()[0]}</span>
          </Show>
        }>
          <label class="picker">
            <span class="log-long">{attempt() ? `Attempt ${attempt()}` : "All attempts"}</span>
            <span class="log-short">{attempt() ? `#${attempt()}` : "All"}</span><ChevronDown />
            <select aria-label="Log attempt" value={attempt()} onChange={e => filter(state.stream, Number(e.currentTarget.value))}>
              <option value="0">All attempts</option>
              <For each={attempts()}>{n => <option value={n}>Attempt {n}</option>}</For>
            </select>
          </label>
        </Show>
        <Show when={p.inspector && !focus()}>
          <button class="link log-expand" onClick={() => { location.hash = href(scope, range()) }}>Expand <ArrowUpRight /></button>
        </Show>
      </div>
      {!focus() && searchBox}
      <div class="log-options">
        <Show when={focus()}>
          <button ref={searchToggle} class="tiny" title="Search logs (/)" aria-label="Search logs" aria-keyshortcuts="/"
            aria-expanded={searching() ? "true" : "false"} onClick={() => searching() ? closeSearch() : openSearch()}><Search /></button>
        </Show>
        <button class="tiny" title="Timestamps (UTC)" aria-pressed={state.time ? "true" : "false"} onClick={() => update(s => { s.time = !s.time })}><Clock3 /></button>
        <button class="tiny" title="Wrap lines" aria-pressed={state.wrap ? "true" : "false"} onClick={() => update(s => { s.wrap = !s.wrap })}><WrapText /></button>
        <Show when={focus()}>
          <button class="tiny" title="Expand logs" onClick={() => { location.hash = href(scope, range()) }}><Maximize /></button>
        </Show>
        <Show when={!p.inspector}>
          <button class="tiny" title={p.full ? "Exit fullscreen" : "Fullscreen"} onClick={p.fullscreen}>
            <Show when={p.full} fallback={<Maximize />}><Minimize /></Show>
          </button>
        </Show>
      </div>
    </div>
    {focus() && searchBox}
    <div class="log-body" data-all={scope == null} data-time={state.time} data-wrap={state.wrap} data-partial={p.partial}
      style={{ "--row-height": `${lineHeight}px`, "--repeat": `${foldWidth}ch`, "--inset": `${inset}px`,
        "--digits": `${String(lines().at(-1)?.number ?? "").length}ch` }}>
      <div class="log-scroll" ref={viewport} tabindex={0} role="region" aria-label="Log output" onKeyDown={moveFocus} onScroll={onScroll}>
        <div class="log-measure" ref={measure}><span ref={unit} /></div>
        <div class="log-surface" style={{ height: `${height()}px`, "--longest": `${index().longest}ch`, "--columns": `${size().columns}ch` }}>
          <For each={visible()}>{row => {
            const { line } = row
            const matches = createMemo(() => highlights(row, hit()))
            const single = { id: line.id, from: line.number, to: line.number }
            return <div class="log-line" data-tone={line.tone} data-stream={line.stream} data-selected={includes(range(), line)}
              data-cause={row.index === cause()} data-current={currentHit()?.row === row.index} style={{ top: `${y()[row.index]}px` }}>
              <Show when={!p.partial}>
                <a class="log-number" href={href(scope, single, p.inspector)} tabindex={first() === row.index ? 0 : -1}
                  title={`${name(line.id)} · Attempt ${line.attempt} · ${line.stream} · ${stamp(line.at)} UTC\nLink to line ${line.number} · Shift-click for a range`}
                  onClick={e => select(e, line)}>{line.number}</a>
              </Show>
              <Show when={state.time}><time>{stamp(line.at)}</time></Show>
              <Show when={scope == null}>
                <a class="log-source" href={href(line.id, single)} title={`View ${name(line.id)} logs`} tabindex={-1}>
                  <span>{name(line.id)}</span><small>#{number(line.id)}</small>
                </a>
              </Show>
              <Show when={row.count > 1}>
                <button class="log-fold" title={row.open ? "Collapse repeated lines" : "Show repeated lines"}
                  disabled={row.locked} aria-expanded={row.open ? "true" : "false"}
                  onClick={() => fold(line)}>×{row.count}</button>
              </Show>
              <code title={line.progress ? "Latest progress update" : undefined}>
                <Show when={row.matches.length} fallback={line.text}>
                  {line.text.slice(0, matches()[0])}
                  <For each={matches()}>{(at, n) => <>
                    <mark data-active={currentHit()?.row === row.index && currentHit()?.column === at}>{line.text.slice(at, at + state.query.length)}</mark>
                    {line.text.slice(at + state.query.length, matches()[n() + 1])}
                  </>}</For>
                </Show>
              </code>
            </div>
          }}</For>
        </div>
        <Show when={!lines().length}>
          <div class="log-empty">{source().length ? "No lines match these filters." : p.logs.loading?.() ? "Loading logs…" : live() ? "Waiting for output…" : "No logs recorded."}
            <Show when={source().length}><button class="link" onClick={() => filter("", 0)}>Clear filters</button></Show>
          </div>
        </Show>
      </div>
      <svg class="log-markers" aria-hidden="true" viewBox="0 0 1 1000" preserveAspectRatio="none">
        <path d={markers()} vector-effect="non-scaling-stroke" />
        <Show when={cause() >= 0}><path class="log-cause" d={`M0 ${1000 * y()[cause()] / height()}h1`} vector-effect="non-scaling-stroke" /></Show>
      </svg>
      <Show when={unread() > 0}><button class="log-new" onClick={end}><ArrowDown />{unread()} new {unread() === 1 ? "line" : "lines"}</button></Show>
    </div>
    <div class="log-foot">
      <span>{lines().length.toLocaleString("en-US")} {lines().length === 1 ? "line" : "lines"}</span>
      <Show when={live()}>
        <button class="log-live" data-paused={paused() != null} onClick={() => paused() == null ? remember(false) : end()}
          title={paused() == null ? "Pause following" : "Follow latest output"}>
          <Circle fill="currentColor" />{paused() == null ? "Live" : "Paused"}
        </button>
      </Show>
      <Show when={cause() >= 0}>
        <button class="log-error" title="Jump to first error" onClick={() => reveal(cause())}><CircleAlert /><span>First error</span></button>
      </Show>
      <LogExport contents={contents} link={range() && href(scope, range())}
        name={p.logs.filename + (scope == null ? "" : "-" + name(scope))} matching={!!state.query}
        empty={state.query ? !hits().length : !lines().length} />
    </div>
  </>
}

function LogExport(p: { contents: () => string; name: string; link?: string; matching: boolean; empty: boolean }) {
  const [copied, setCopied] = createSignal("")
  let reset: number
  onCleanup(() => clearTimeout(reset))
  const label = () => p.matching ? "matching lines" : "all lines"
  let tools!: HTMLDivElement
  async function copy(what: "link" | "logs") {
    const text = what === "link" ? new URL(p.link!, location.href).href : p.contents()
    try {
      await navigator.clipboard.writeText(text)
    } catch {
      const el = document.createElement("textarea")
      el.value = text
      el.style.cssText = "position:fixed;opacity:0"
      tools.append(el)
      el.select()
      const ok = document.execCommand("copy")
      el.remove()
      if (!ok) return
    }
    setCopied(what)
    clearTimeout(reset)
    reset = window.setTimeout(() => setCopied(""), 1600)
  }
  function download() {
    const anchor = document.createElement("a")
    anchor.href = URL.createObjectURL(new Blob([p.contents()], { type: "text/plain;charset=utf-8" }))
    anchor.download = `${p.name}${p.matching ? "-matches" : ""}.log`
    anchor.click()
    setTimeout(() => URL.revokeObjectURL(anchor.href), 1000)
  }
  return <div class="log-export" ref={tools}>
    <Show when={p.link}>
      <button class="tiny" title={copied() === "link" ? "Copied" : "Copy link to selection"} onClick={() => copy("link")}>
        <Show when={copied() === "link"} fallback={<Link2 />}><Check /></Show>
        <span>Copy link</span>
      </button>
    </Show>
    <button class="tiny" title={copied() === "logs" ? "Copied" : `Copy ${label()}`} disabled={p.empty} onClick={() => copy("logs")}>
      <Show when={copied() === "logs"} fallback={<Copy />}><Check /></Show>
      <span>{p.matching ? "Copy matches" : "Copy"}</span>
    </button>
    <button class="tiny" title={`Download ${label()}`} disabled={p.empty} onClick={download}>
      <Download /><span>{p.matching ? "Download matches" : "Download"}</span>
    </button>
  </div>
}
