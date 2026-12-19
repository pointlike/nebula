import { createEffect, createMemo, createSignal, For, Repeat, Show } from "solid-js"
import {
  ChevronDown, ChevronLeft, ChevronRight, Folder, GitCommitHorizontal, ListFilter, Play, Search, SquareDashed, Terminal, X,
} from "@lucide/solid"
import { boundaryHref } from "./admin/routes"
import { canRun, description, href, key, short, title, type Catalog, type Pipeline } from "./catalog"
import { age, CopyButton, elapsed, label, request, runHref, runPhase, RunStart, Status, type Run } from "./model"
import { historySize, recentPage, type Batch, type RecentPage, type RecentRun } from "./pipelineHistory"
import { ProjectIcon } from "./ProjectIcon"
import { runNote } from "./RunPhase"
import "./pipelineCatalog.css"

const root = "#@pipelines"
const pageSize = 50
const refreshDelay = 15_000
const count = (n: number, noun: string) => `${n} ${noun}${n === 1 ? "" : "s"}`
type Props = {
  catalog: Catalog; runs: Run[]; hasMore: boolean; hash: string; now: number; admin: boolean; managed?: boolean
}

function createHistory(p: Props, visible: () => string[]) {
  const [batch, receive] = createSignal<Batch>()
  const [failed, fail] = createSignal(false)
  const [attempt, retry] = createSignal(0)
  const page = createMemo<RecentPage>(prev => recentPage(visible(), p.runs, p.hasMore, prev, batch()))
  // Keep the request alive across live updates. Poll only unfinished runs
  // outside the feed, and only after completing the initial backfill.
  const plan = createMemo(() => {
    const { missing, pending } = page()
    return { watch: !missing.size, keys: missing.size ? [...missing] : pending }
  }, { equals: (a, b) => a.watch === b.watch && a.keys.length === b.keys.length && a.keys.every((k, i) => k === b.keys[i]) })
  createEffect(() => [plan(), attempt()] as const, ([{ keys, watch }, attempt], previous) => {
    fail(false)
    if (!keys.length) return
    const controller = new AbortController()
    const params = new URLSearchParams()
    for (const k of keys) params.append("key", k)
    let timer: number
    async function read() {
      if (document.hidden) {
        document.addEventListener("visibilitychange", read, { once: true, signal: controller.signal })
        return
      }
      const { generation, rows } = page()
      try {
        const data = await request<Record<string, RecentRun[]>>(`/api/pipelines/recent?${params}`, { signal: controller.signal })
        if (controller.signal.aborted) return
        // A whole window was replaced during the request. Coalesce any
        // number of such bursts into a single follow-up.
        if (generation !== page().generation) {
          timer = window.setTimeout(read, 500)
          return
        }
        const known = new Set([...rows.values()].flat().map(r => r.id))
        receive({ known, rows: new Map(keys.map(k => [k, data[k] || []])) })
        if (watch) timer = window.setTimeout(read, refreshDelay)
      } catch {
        if (!controller.signal.aborted) fail(true)
      }
    }
    const delay = previous?.[1] !== attempt ? 0 : watch ? refreshDelay : 100
    timer = window.setTimeout(read, delay)
    return () => { clearTimeout(timer); controller.abort() }
  })
  return { page, failed, retry: () => retry(n => n + 1) }
}

function Publish() {
  const command = `nebula publish --server ${location.origin}`
  return <div class="sheet howto">
    <strong>From your project directory</strong>
    <p>Publish entries from <code>nebula.json</code> to this coordinator.</p>
    <div class="command"><code>{command}</code><CopyButton value={command} what="command" /></div>
    <p>Or start a local coordinator with <code>nebula serve --project .</code> to follow edits.</p>
  </div>
}

function Outcomes(p: { pipe: Pipeline; runs: RecentRun[]; now: number }) {
  // One tab stop, newest at the right. Keep all twelve slots fixed while
  // older results load or the live feed inserts a new run.
  const [index, select] = createSignal<number>()
  const description = () => p.runs.map(r => label(runPhase(r))).reverse().join(", ")
  function tooltip() {
    const i = index()
    const run = i == null ? undefined : p.runs[i]
    if (!run) return ""
    const phase = label(runPhase(run))
    if (!run.startedAt) return phase
    const start = `${age(p.now - run.startedAt)} ago`
    return `${phase} · ${run.endedAt ? `${start} · ${elapsed(run, run.endedAt)}` : `Started ${start}`}`
  }
  return <a class="pc-strip" href={href(p.pipe) + "/runs"} aria-label={`Run history for ${key(p.pipe)}`}
    aria-description={`Oldest to newest: ${description()}. Use the left and right arrow keys to inspect runs.`}
    onFocus={() => select(0)} onBlur={() => select()} onMouseLeave={() => select()}
    onKeyDown={e => {
      if (e.key === "Escape") return select()
      if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(e.key)) return
      e.preventDefault()
      if (e.key === "Home") return select(p.runs.length - 1)
      if (e.key === "End") return select(0)
      select(i => Math.max(0, Math.min(p.runs.length - 1, (i ?? 0) + (e.key === "ArrowRight" ? -1 : 1))))
    }}>
    <Repeat count={historySize}>{slot => {
      const i = historySize - 1 - slot
      return <i data-phase={p.runs[i] && runPhase(p.runs[i])} data-selected={index() === i && p.runs[i] ? "" : undefined}
        onMouseEnter={() => select(p.runs[i] ? i : undefined)} />
    }}</Repeat>
    <span role="status">{tooltip()}</span>
  </a>
}

function PipelineRow(p: { pipe: Pipeline; history: ReturnType<typeof createHistory>; now: number; admin: boolean }) {
  const path = () => href(p.pipe)
  const runs = createMemo(() => p.history.page().rows.get(key(p.pipe)) || [])
  const loading = () => p.history.page().missing.has(key(p.pipe))
  return <div class="pc-row">
    <a class="pc-name" href={path()} title={`${key(p.pipe)} · ${description(p.pipe)}`}>
      <strong>{p.pipe.pipeline}</strong><p>{description(p.pipe)}</p>
    </a>
    <a class="hash pc-revision" href={path() + "/revisions"} title={`Current revision · ${p.pipe.current}`}
      aria-label={`Revision history for ${key(p.pipe)}, current ${short(p.pipe.current)}`}>
      <GitCommitHorizontal />{short(p.pipe.current)}
    </a>
    <Show when={runs()[0]} fallback={
      <span class="pc-latest">{loading() ? p.history.failed() ? "Unavailable" : "Loading…" : "No runs yet"}</span>
    }>{run => <>
      <Outcomes pipe={p.pipe} runs={runs()} now={p.now} />
      <a class="pc-latest" href={runHref(run().id)} title={run().id}
        aria-description={`Latest run for ${key(p.pipe)}: ${run().id}`}>
        <Status value={runPhase(run())} badge />
        <span>
          <Show when={runNote(run())} keyed fallback={<>
            {!run().endedAt && "Started "}<RunStart at={run().startedAt} now={p.now} />
            {run().endedAt && ` · ${elapsed(run(), run().endedAt ?? p.now)}`}
          </>}>{note => note}</Show>
        </span>
      </a>
    </>}</Show>
    <Show when={canRun(p.pipe, p.admin)} fallback={
      <small class="pc-action">{p.pipe.state === "active" ? "Unavailable" : label(p.pipe.state)}</small>
    }>
      <a class="pc-action primary" href={path() + "/run"} aria-label={`Run ${key(p.pipe)}`}
        title={`Run ${p.pipe.pipeline} at ${short(p.pipe.current)}`}><Play /> Run</a>
    </Show>
  </div>
}

export function PipelineCatalog(p: Props) {
  const [publishing, publish] = createSignal(() => !p.catalog.pipelines.length)
  const canPublish = createMemo(() => p.admin || Object.values(p.catalog.permissions || {}).some(actions => actions.includes("publish")))
  const project = createMemo(() => p.hash.split("?")[0].split("/")[1] || "")
  const projects = createMemo(() => [...new Set(p.catalog.pipelines.map(pipe => pipe.project))])
  const [query, search] = createSignal("")
  const [state, filter] = createSignal("all")
  let input!: HTMLInputElement
  const searchable = createMemo(() => p.catalog.pipelines.map(pipe =>
    `${key(pipe)} ${title(pipe)} ${pipe.metadata.description || ""} ${pipe.entry} ${pipe.current}`.toLowerCase()
  ), { lazy: true })
  const filters = createMemo(() => ({ project: project(), value: state(), q: query().trim().toLowerCase() }))
  const matches = createMemo(() => {
    const { project, value, q } = filters()
    const index = q ? searchable() : undefined
    const counts = new Map<string, number>()
    const rows = p.catalog.pipelines.filter((pipe, i) => {
      if (project && pipe.project !== project) return false
      if (value === "all" ? pipe.state === "archived" : pipe.state !== value) return false
      if (index && !index[i].includes(q)) return false
      counts.set(pipe.project, (counts.get(pipe.project) || 0) + 1)
      return true
    })
    return { rows, counts }
  })
  const total = () => matches().rows.length
  // Reset on a new search, but keep the current page and disclosure state
  // when a publication updates an existing pipeline.
  const [offset, move] = createSignal(() => { filters(); return 0 })
  const start = createMemo(() => Math.min(offset(), Math.max(0, Math.ceil(total() / pageSize) - 1) * pageSize))
  const [closed, collapse] = createSignal(() => { filters(); start(); return new Set<string>() })
  const groups = createMemo(() => {
    const page = new Map<string, Pipeline[]>()
    for (const pipe of matches().rows.slice(start(), start() + pageSize)) {
      if (!page.has(pipe.project)) page.set(pipe.project, [])
      page.get(pipe.project)!.push(pipe)
    }
    return page
  })
  const visible = createMemo(() => {
    const keys: string[] = []
    for (const [name, rows] of groups()) if (!closed().has(name)) keys.push(...rows.map(key))
    return keys
  })
  const history = createHistory(p, visible)
  function summary() {
    const result = count(total(), "pipeline")
    if (project()) return `${result} in ${project()}`
    const n = matches().counts.size
    return n ? `${result} in ${count(n, "project")}` : result
  }
  function toggle(name: string) {
    const next = new Set(closed())
    if (!next.delete(name)) next.add(name)
    collapse(next)
  }
  function clearSearch() {
    search("")
    input.focus()
  }
  function changePage(offset: number) {
    move(offset)
    input.focus()
  }
  return <>
    <div class="pc-title">
      <h1>Pipelines</h1>
      <Show when={canPublish()}>
        <button class="launch-link publish-toggle" aria-expanded={publishing() ? "true" : "false"} onClick={() => publish(!publishing())}>
          <Terminal /> Publish a project <ChevronDown />
        </button>
      </Show>
      <p role="status">{summary()}</p>
    </div>
    <Show when={canPublish() && publishing()}><Publish /></Show>
    <Show when={p.catalog.pipelines.length} fallback={<p class="missing">No pipelines published yet.</p>}>
      <div class="pc-tools">
        <div class="search"><Search />
          <input ref={input} type="search" aria-label="Search pipelines" aria-description="Press Enter to open the first result."
            placeholder={project() ? "Search pipelines…" : "Search projects and pipelines…"}
            value={query()} onInput={e => search(e.currentTarget.value)}
            onKeyDown={e => {
              if (e.isComposing) return
              if (e.key === "Escape") clearSearch()
              if (e.key === "Enter" && total()) location.hash = href(matches().rows[start()])
            }} />
          <Show when={query()}><button class="icon" aria-label="Clear search" onClick={clearSearch}><X /></button></Show>
        </div>
        <label><Folder />
          <select aria-label="Project" value={project()} onChange={e => {
            const name = e.currentTarget.value
            location.hash = name ? `${root}/${name}` : root
          }}>
            <option value="">All projects</option>
            <For each={projects()}>{name => <option value={name}>{name}</option>}</For>
          </select>
          <ChevronDown />
        </label>
        <label><ListFilter />
          <select aria-label="Pipeline state" value={state()} onChange={e => filter(e.currentTarget.value)}>
            <option value="all">Non-archived</option><option value="active">Active</option>
            <option value="disabled">Disabled</option><option value="archived">Archived</option>
          </select>
          <ChevronDown />
        </label>
      </div>
      <Show when={history.failed()}><div role="alert" class="error">
        Could not load recent runs. <button onClick={history.retry}>Retry</button>
      </div></Show>
      <For each={[...groups().keys()]} fallback={
        <div class="sheet pipeline-empty">
          <strong>No matching pipelines</strong>
          <Show when={project() || query() || state() !== "all"} fallback={
            <button class="link" onClick={() => filter("archived")}>Show archived pipelines</button>
          }>
            <p>Try a different search, project or pipeline state.</p>
            <button class="link" onClick={() => { clearSearch(); filter("all"); location.hash = root }}>Clear filters</button>
          </Show>
        </div>
      }>{name => {
        const open = () => !closed().has(name)
        return <section class="sheet pc-group">
          <div class="pc-heading">
            <h2>
              <button class="icon" aria-expanded={open() ? "true" : "false"} onClick={() => toggle(name)}
                aria-label={`${open() ? "Collapse" : "Expand"} ${name}`}><ChevronDown /></button>
              <a href={`${root}/${name}`} title={name}><ProjectIcon project={name} /><span>{name}</span></a>
              <small>{matches().counts.get(name)}</small>
              <Show when={p.admin && p.managed}>
                <a class="icon pc-boundary project-boundary" href={boundaryHref(name)} title="Project boundary"
                  aria-label={`Project boundary for ${name}`}><SquareDashed /></a>
              </Show>
            </h2>
            <Show when={open()}>
              <span class="pc-revision">Current revision</span><span>Last {historySize} runs</span><span>Latest run</span>
            </Show>
          </div>
          <Show when={open()}><For each={groups().get(name)} keyed={pipe => pipe.pipeline}>{pipe =>
            <PipelineRow pipe={pipe()} history={history} admin={p.admin} now={p.now} />
          }</For></Show>
        </section>
      }}</For>
      <Show when={total() > pageSize}>
        <div class="history-pager pc-pager">
          <button disabled={!start()} onClick={() => changePage(start() - pageSize)}><ChevronLeft /> Previous</button>
          <span>{start() + 1}–{Math.min(start() + pageSize, total())} of {total()}</span>
          <button disabled={start() + pageSize >= total()} onClick={() => changePage(start() + pageSize)}>Next <ChevronRight /></button>
        </div>
      </Show>
    </Show>
  </>
}
