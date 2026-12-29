import { createMemo, createSignal, For, Show } from "solid-js"
import {
  ArrowDown, ArrowUp, ArrowUpRight, ChevronDown, ChevronLeft, ChevronRight, Columns3,
  GitCommitHorizontal, GitCompareArrows, ListFilterPlus, ListTree, Search, Workflow, X,
} from "@lucide/solid"
import type { Identity } from "../catalog"
import { duration, size, Status } from "../model"
import { projectColor } from "../ProjectIcon"
import { FindingEvidence } from "./FindingEvidence"
import { intervalLabel } from "./Filters"
import { scope, type MetricKey, type Overview, type Row, type Stats, type View } from "./types"
import {
  change, fields, isRate, performanceItem, perspective, pipelineId, rank, resources, spark,
  stepId, tableOrder, tablePage, value, type Column, type Field,
} from "./performance"
import "./performance.css"

export { performanceTitle } from "./performance"

type ReportView = View & { report: Overview }
const count = new Intl.NumberFormat().format
const stamp = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" })
const views = ["Timing", "Reliability", "Efficiency", "Resources"] as const
const labels = {
  name: "Pipeline", change: "Change", count: "Runs", success: "Success", p50Us: "Median", p95Us: "P95 duration",
  p99Us: "P99", p95QueueUs: "P95 queue", queueUs: "Total queue", executionUs: "Total work", criticalRate: "Critical path",
  firstPass: "First pass", passed: "Passed", failed: "Failed", canceled: "Canceled", blocked: "Blocked",
  retries: "Retries", retryTimeUs: "Retry time", recoveries: "Recoveries", preemptions: "Preemptions",
  cacheHits: "Hits", cacheMisses: "Misses", cache: "Cache hit rate",
  cpuUs: "CPU time", peakMemoryBytes: "Peak memory", throttledUs: "Throttled", readBytes: "Read", writtenBytes: "Written",
}
const short: Partial<Record<Column, string>> = {
  p95Us: "P95", p95QueueUs: "Queue", executionUs: "Work", criticalRate: "Critical", cache: "Cache", peakMemoryBytes: "Peak",
}
const metrics: Partial<Record<Column, MetricKey>> = {
  count: "runs", success: "success", firstPass: "firstPass", p50Us: "median", p95Us: "duration",
  p95QueueUs: "queue", executionUs: "execution", cache: "cache",
}

function format(s: Stats, c: Field) {
  const n = value(s, c)
  if (n == null) return "—"
  return isRate(c) ? `${+n.toFixed(1)}%` : c.endsWith("Us") ? duration(n) : c.endsWith("Bytes") ? size(n) : count(n)
}

function Change(p: { row: Row; field: Field }) {
  const delta = createMemo(() => {
    const n = change(p.row, p.field)
    if (n == null) return
    const rounded = +n.toFixed(1)
    const good = isRate(p.field) ? rounded > 0 :
      ["p50Us", "p95Us", "p99Us", "p95QueueUs", "failed", "retries", "retryTimeUs"].includes(p.field) ? rounded < 0 : undefined
    return {
      tone: !rounded || good == null ? undefined : good ? "green" : "red",
      text: (rounded > 0 ? "+" : rounded < 0 ? "−" : "") + Math.abs(rounded) + (isRate(p.field) ? " pp" : "%"),
    }
  })
  const before = () => p.row.previous ? format(p.row.previous, p.field) : "—"
  return <span class="perf-change" data-tone={delta()?.tone} title={`${labels[p.field]} · Previous period: ${before()}`}>
    <span class="sr-only">{labels[p.field]}, previous period: {before()}, change: </span>{delta()?.text ?? "—"}
  </span>
}

type Trend = "Duration" | "Execution" | "Peak memory" | "Outcomes"

// The report includes actual runs, newest first. Show them chronologically,
// including gaps, and link each reading to its own run or invocation.
function Spark(p: { row: Row; trend: Trend; tab: number; analyze: View["analyze"] }) {
  const items = createMemo(() => [...p.row.samples].reverse())
  const memory = () => p.trend === "Peak memory"
  const outcomes = () => p.trend === "Outcomes"
  const values = createMemo(() => items().map(s => memory() ? s.peakMemoryBytes : s.durationUs))
  const line = createMemo(() => outcomes() ? undefined : spark(values()))
  const [cursor, move] = createSignal<number | undefined>(() => { items(); return undefined })
  const last = () => items().length - 1
  const index = () => cursor() ?? last()
  const run = () => items()[index()]
  const reading = () => {
    const s = run()
    const amount = outcomes() ? "" : ` · ${memory() ? size(s.peakMemoryBytes) : duration(s.durationUs)}`
    return `${stamp.format(s.startedAt / 1000)} · ${s.status}${amount}`
  }
  function point(e: PointerEvent) {
    const rect = (e.currentTarget as HTMLElement).getBoundingClientRect()
    const x = (e.clientX - rect.left) / rect.width
    const i = line()?.nearest(x) ?? Math.floor(x * items().length)
    move(Math.min(last(), Math.max(0, i)))
  }
  function navigate(e: KeyboardEvent) {
    if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey || e.key !== "ArrowLeft" && e.key !== "ArrowRight") return
    e.preventDefault()
    move(Math.max(0, Math.min(last(), index() + (e.key === "ArrowLeft" ? -1 : 1))))
  }
  return <Show when={items().length && (outcomes() || line())} fallback="—">
    <a class="perf-spark" tabindex={p.tab} href={p.analyze(run().id, run().invocation)}
      aria-label={`Analyze ${run().id}, ${p.trend} · ${reading()}`}
      aria-description="Use the left and right arrow keys to select a run. Enter opens its analysis."
      onPointerMove={point} onPointerDown={point} onPointerLeave={e => { if (e.pointerType === "mouse") move(undefined) }}
      onFocus={() => move(index())} onBlur={() => move(undefined)} onKeyDown={navigate}>
      <Show when={line()} fallback={<span class="perf-outcomes" aria-hidden="true">
        <For each={items()}>{(s, i) => <i data-status={s.status} data-active={cursor() === i() ? "" : undefined} />}</For>
      </span>}>{g =>
        <svg viewBox="0 0 80 22" preserveAspectRatio="none" aria-hidden="true">
          <path d={g().path} />
          <Show when={cursor() != null}><line x1={g().x(index())} x2={g().x(index())} y1="0" y2="22" /></Show>
          <Show when={values()[index()] != null}>
            <circle cx={g().x(index())} cy={g().y(values()[index()]!)} r="1.8" />
          </Show>
        </svg>
      }</Show>
      <Show when={cursor() != null}><span class="perf-tip" role="tooltip">{reading()}</span></Show>
    </a>
  </Show>
}

function scoped(view: View, r: Identity) {
  return r.pipeline === (view.query.get("pipeline") || "") && r.project === (view.query.get("project") || "")
}

function drill(view: View, r: Identity) {
  // Retain an embedded route when the pipeline is already selected.
  return view.href({
    ...(!scoped(view, r) && r.pipeline ? { project: r.project, pipeline: r.pipeline } : {}),
    section: "performance", perfGroup: "steps", perfSearch: "", perfPage: "", inspect: "",
  })
}

export function Performance(p: ReportView & { metric: MetricKey }) {
  let section!: HTMLElement
  let input!: HTMLInputElement
  let body!: HTMLTableSectionElement
  const steps = createMemo(() => {
    const group = p.query.get("perfGroup")
    return group === "steps" || group !== "pipelines" && !!p.query.get("pipeline")
  })
  const entity = () => steps() ? "Step" : "Pipeline"
  const plural = () => steps() ? "steps" : "pipelines"
  const view = createMemo(() => perspective(p.query.get("perfView"), p.metric))
  const label = (c: Column) => c === "name" ? entity() : steps() && c === "count" ? "Calls" :
    steps() && c === "p95Us" ? "P95 execution" : labels[c]
  const brief = (c: Column) => short[c] ?? label(c)
  const rows = createMemo(() => (steps() ? p.report.steps : p.report.pipelines).map(r => ({
    ...r, group: scope(r), id: r.name == null ? pipelineId(r) : stepId(r, r.name),
  })))
  const total = () => steps() ? p.report.stepCount : p.report.pipelineCount
  const compare = createMemo(() => !steps() && p.query.get("previous") !== "off" && rows().some(r => r.previous))
  const set = createMemo(() => fields(view(), steps()))
  const choices = createMemo<Column[]>(() => {
    const list: Column[] = [...set().main, ...set().extra]
    if (compare()) list.push("change")
    return list
  })
  const order = createMemo(() => tableOrder(p.query.get("perfSort"), choices(), view(), p.metric))
  const sortedBy = createMemo(() => order().replace(/^-/, "") as Column)
  const descending = () => order().startsWith("-")
  const field = createMemo(() => {
    const c = sortedBy()
    if (c !== "name" && c !== "change") return c
    const saved = p.query.get("perfField")
    return [...set().main, ...set().extra].find(k => k === saved) ??
      tableOrder(null, choices(), view(), p.metric).replace(/^-/, "") as Field
  })
  // Keep old detailed sort links visible without crowding the default table.
  const expanded = createMemo(() => p.query.get("perfExtra") === "1" || set().extra.includes(field()))
  const columns = createMemo(() => expanded() ? [...set().main, ...set().extra] : set().main)
  const extraTitle = () => `${expanded() ? "Hide" : "Show"} extra columns: ${set().extra.map(label).join(", ")}`
  const switchView = (v: string) => p.href({
    perfView: v, perfSort: "", perfField: "", perfPage: "", perfExtra: "",
    metric: v === "Reliability" ? "success" : v === "Efficiency" ? "cache" : "duration",
  })
  const more = () => set().extra.includes(field()) ? switchView(view()) : p.href({ perfExtra: expanded() ? "" : "1" })
  function sortBy(c: Column) {
    const desc = sortedBy() === c ? !descending() : c !== "name" && !isRate(c === "change" ? field() : c)
    return p.href({
      perfSort: (desc ? "-" : "") + c, perfView: view(), perfPage: "",
      perfField: c === "change" || c === "name" ? field() : "", perfExtra: expanded() ? "1" : "",
      ...(metrics[c] && { metric: metrics[c] }),
    })
  }
  const trend = createMemo<Trend>(() => view() === "Reliability" ? "Outcomes" :
    view() === "Resources" || field() === "peakMemoryBytes" ? "Peak memory" : steps() ? "Execution" : "Duration")
  const note = () => `${trend()} · up to 12 recent runs, oldest first`
  const ranked = createMemo(() => rank(rows(), order(), field()))
  const search = createMemo(() => p.query.get("perfSearch") || "")
  const requested = createMemo(() => p.query.get("perfPage"))
  const result = createMemo(() => tablePage(ranked(), search(), requested()))
  const page = () => result().page
  const selected = createMemo(() => p.query.get("inspect"))
  const [focused, focus] = createSignal(() => selected())
  const stop = createMemo(() => result().visible.find(r => r.id === focused())?.id ?? result().visible[0]?.id)
  function showPage(e: MouseEvent) {
    if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return
    section.focus({ preventScroll: true })
    section.scrollIntoView({ block: "start" })
  }
  function updateSearch(text: string) {
    location.replace(p.href({ perfSearch: text, perfPage: "" }))
  }
  function clear() { updateSearch(""); input.focus() }
  function navigate(e: KeyboardEvent) {
    if (e.altKey || e.metaKey || e.ctrlKey || e.shiftKey || e.isComposing) return
    const fromSearch = e.target === input
    if (fromSearch && e.key === "Escape" && search()) {
      e.preventDefault()
      clear()
      return
    }
    const length = result().visible.length
    if (!length) return
    if (fromSearch && e.key === "Enter") {
      e.preventDefault()
      body.rows[0].querySelector("a")?.click()
      return
    }
    const i = (e.target as HTMLElement).closest("tr")?.sectionRowIndex ?? (e.key === "ArrowDown" ? -1 : length)
    const next = e.key === "ArrowDown" ? i + 1 : e.key === "ArrowUp" ? i - 1 :
      !fromSearch && e.key === "Home" ? 0 : !fromSearch && e.key === "End" ? length - 1 : undefined
    if (next == null) return
    e.preventDefault()
    if (next < 0) input.focus()
    else body.rows[next]?.querySelector("a")?.focus()
  }
  function heading(c: Column) {
    const full = () => c === "change" ? `Change in ${label(field())} vs. previous period` : label(c)
    return <th scope="col" aria-sort={sortedBy() === c ? descending() ? "descending" : "ascending" : undefined}>
      <a href={sortBy(c)} title={`Sort by ${full()}`} aria-label={`Sort by ${full()}`}>
        <Show when={sortedBy() === c}><Show when={descending()} fallback={<ArrowUp />}><ArrowDown /></Show></Show>
        <span class="perf-long">{label(c)}</span><span class="perf-short">{brief(c)}</span>
      </a>
    </th>
  }
  return <section class="perf-breakdown" ref={section} tabindex={-1} aria-label="Performance breakdown">
    <div class="perf-tools">
      <nav class="perf-switch" aria-label="Group performance by">
        <For each={["Pipelines", "Steps"]}>{group =>
          <a href={p.href({ perfGroup: group.toLowerCase(), perfSearch: "", perfPage: "", inspect: "" })}
            aria-current={steps() === (group === "Steps") ? "true" : undefined}>
            {group} <span>{count(group === "Steps" ? p.report.stepCount : p.report.pipelineCount)}</span>
          </a>
        }</For>
      </nav>
      <div class="perf-views">
        <nav class="perf-switch" aria-label="Performance perspective">
          <For each={views}>{v =>
            <a href={switchView(v)} aria-current={view() === v ? "true" : undefined}>{v}</a>
          }</For>
        </nav>
        <label class="perf-picker">{view()}<ChevronDown />
          <select aria-label="Performance perspective" value={view()}
            onChange={e => location.hash = switchView(e.currentTarget.value)}>
            <For each={views}>{v => <option>{v}</option>}</For>
          </select>
        </label>
        <Show when={set().extra.length}>
          <a class="icon perf-extra" href={more()} aria-label={extraTitle()} title={extraTitle()}
            aria-expanded={expanded() ? "true" : "false"}><Columns3 /></a>
        </Show>
      </div>
      <div class="search">
        <Search />
        <input ref={input} type="search" aria-label={`Search ${plural()}`} placeholder={`Search ${plural()}…`}
          aria-description="Use arrow keys to navigate, or Enter to inspect the first match." value={search()}
          onInput={e => updateSearch(e.currentTarget.value)} onKeyDown={navigate} />
        <Show when={search()}><button class="icon" aria-label="Clear search" onClick={clear}><X /></button></Show>
      </div>
      <div class="perf-mobile-sort">
        <label class="perf-picker"><span>{brief(sortedBy())}</span><ChevronDown />
          <select aria-label="Sort by" value={sortedBy()} onChange={e => location.hash = sortBy(e.currentTarget.value as Column)}>
            <option value="name">{entity()}</option>
            <For each={columns()}>{c => <option value={c}>{label(c)}</option>}</For>
            <Show when={compare()}><option value="change">Change in {label(field())}</option></Show>
          </select>
        </label>
        <a class="icon" href={sortBy(sortedBy())} aria-label={`Sort ${descending() ? "ascending" : "descending"}`}>
          <Show when={descending()} fallback={<ArrowUp />}><ArrowDown /></Show>
        </a>
      </div>
    </div>
    <Show when={total() > rows().length}>
      <p class="hint perf-limit">Search and sort apply to the {count(rows().length)} {steps()
        ? "steps with the most total work" : "busiest pipelines"} ({count(total())} total).</p>
    </Show>
    <Show when={result().visible.length} fallback={<p class="perf-empty" role="status">
      {search() ? <>No matching {plural()}. <button class="link" onClick={clear}>Clear search</button></> : "No results for this range."}
    </p>}>
      <div class="perf-table">
        <table aria-label={`${entity()} performance by ${view().toLowerCase()}`}
          aria-description="Use up and down arrows to move between rows. Enter inspects a row. Tab moves to its trend and actions.">
          <thead><tr>
            {heading("name")}<For each={columns()}>{heading}</For>
            <th scope="col" class="perf-trend" title={note()}>{trend()}</th>
            <Show when={compare()}>{heading("change")}</Show>
            <Show when={!steps() || !p.query.get("pipeline")}><th scope="col"><span class="sr-only">Drill down</span></th></Show>
          </tr></thead>
          <tbody ref={body} onKeyDown={navigate}>
            <For each={result().visible} keyed={r => r.id}>{row => {
              const tab = () => stop() === row().id ? 0 : -1
              const active = () => selected() === row().id
              const action = () => `${steps() ? "Filter to" : "Show steps for"} ${row().group}`
              const inspect = () => `Inspect ${row().group}${steps() ? ` / ${row().name}` : ""}`
              return <tr data-selected={active() ? "" : undefined} onFocusIn={() => focus(row().id)}
                onClick={e => {
                  if (e.target.closest("a")) return
                  const link = e.currentTarget.querySelector("a")!
                  link.focus({ preventScroll: true })
                  link.click()
                }}>
                <th scope="row">
                  <a class="perf-name" tabindex={tab()} href={p.href({ inspect: row().id })}
                    title={inspect()} aria-current={active() ? "true" : undefined}>
                    <span class="sr-only">Inspect </span>
                    <Show when={row().project}>
                      <i class="pc-mark" aria-hidden="true" style={{ "--mark": projectColor(row().project) }} />
                    </Show>
                    <span><strong>{row().name ?? (row().pipeline || row().group)}</strong>
                      <Show when={steps() ? !p.query.get("pipeline") : !p.query.get("project") && row().pipeline}>
                        <span>{steps() ? row().group : row().project}</span>
                      </Show>
                    </span>
                  </a>
                </th>
                <For each={columns()}>{c =>
                  <td class="perf-stat" data-active={field() === c ? "" : undefined}
                    title={compare() && row().previous ? `Previous period: ${format(row().previous!, c)}` : label(c)}>
                    <span>{label(c)}</span>{format(row(), c)}
                  </td>
                }</For>
                <td class="perf-trend"><Spark row={row()} trend={trend()} tab={tab()} analyze={p.analyze} /></td>
                <Show when={compare()}><td class="perf-diff"><Change row={row()} field={field()} /></td></Show>
                <Show when={!steps() || !p.query.get("pipeline")}>
                  <td class="perf-drill">
                    <Show when={!steps() || row().pipeline}>
                      <a class="icon" tabindex={tab()} href={drill(p, row())} title={action()} aria-label={action()}>
                        <Show when={steps()} fallback={<ListTree />}><ListFilterPlus /></Show>
                      </a>
                    </Show>
                  </td>
                </Show>
              </tr>
            }}</For>
          </tbody>
        </table>
      </div>
      <footer class="perf-footer">
        <span>{note()}. Select a point to analyze the run.</span>
        <span role="status">{result().start + 1}–{result().start + result().visible.length} of {count(result().total)}{" "}
          {result().total === 1 ? entity().toLowerCase() : plural()}</span>
        <Show when={result().pages > 1}>
          <a class="icon" role="link" aria-label="Previous page" aria-disabled={page() === 1 ? "true" : undefined}
            onClick={e => page() > 1 && showPage(e)}
            href={page() > 1 ? p.href({ perfPage: String(page() - 1) }) : undefined}><ChevronLeft /></a>
          <a class="icon" role="link" aria-label="Next page" aria-disabled={page() === result().pages ? "true" : undefined}
            onClick={e => page() < result().pages && showPage(e)}
            href={page() < result().pages ? p.href({ perfPage: String(page() + 1) }) : undefined}><ChevronRight /></a>
        </Show>
      </footer>
      <p class="hint perf-note">
        <Show when={view() === "Timing"}>
          {steps() ? "P95 queue measures wait per timed call. Critical path shows the share of timed calls on that path. Execution trends sum calls per run."
            : "P95 queue measures time with work queued and nothing executing. Total work sums execution across attempts."}
        </Show>
        <Show when={view() === "Reliability"}>
          Success excludes {steps() ? "canceled and blocked calls. Trends show the worst outcome per run." : "canceled runs."}
          {" "}First pass counts successes without retries.
        </Show>
        <Show when={view() === "Efficiency"}>Cache hit rate counts hits among recorded lookups. Total work sums execution across attempts.</Show>
        <Show when={view() === "Resources"}>Peak memory is the largest reported peak.</Show>
        {" "}A dash means no measurement or comparison.
      </p>
    </Show>
  </section>
}

function Actions(p: { view: View; pipe: Identity; candidate?: string; baseline?: string; invocation?: number; step?: boolean }) {
  return <div class="run-actions">
    <Show when={p.candidate}>{id => <>
      <a class="primary" href={p.view.compare(p.baseline ?? "", id())}
        title={p.baseline ? `Compare ${p.baseline} to ${id()}` : `Compare ${id()} to the previous success`}>
        <GitCompareArrows />Compare runs
      </a>
      <a class="launch-link" href={p.view.analyze(id(), p.invocation)}>
        {p.baseline == null ? "Analyze latest" : "Analyze run"}<ArrowUpRight />
      </a>
    </>}</Show>
    <Show when={!p.step && p.view.coordinator && p.pipe.project && p.pipe.pipeline}>
      <a class="link" href={p.view.href({ project: p.pipe.project, pipeline: p.pipe.pipeline, compareBy: "revisions" }, "compare")}>
        <GitCommitHorizontal />Compare revisions
      </a>
    </Show>
  </div>
}

function RowDetails(p: { view: ReportView; row: Row }) {
  const r = p.row
  const step = r.name != null
  const latest = r.samples[0]
  const [failed, filter] = createSignal(false)
  const samples = createMemo(() => failed() ? r.samples.filter(s => s.status === "failed") : r.samples)
  const steps = createMemo(() => p.view.report.steps.filter(s =>
    s.project === r.project && s.pipeline === r.pipeline && s.name != null))
  function facts(list: readonly Field[]) {
    return <dl class="perf-facts"><For each={list}>{c =>
      <div><dt>{labels[c]}</dt><dd>
        {format(r, c)}
        <Show when={r.previous}><Change row={r} field={c} /></Show>
      </dd></div>
    }</For></dl>
  }
  return <>
    <Show when={step}><strong class="perf-headline">{r.name}</strong></Show>
    <p>{intervalLabel(p.view.report)} · {count(r.count)} {step ? r.count === 1 ? "call" : "calls" : r.count === 1 ? "run" : "runs"}</p>
    <Actions view={p.view} pipe={r} candidate={latest?.id} invocation={latest?.invocation} step={step} />
    <h3>{step ? "Execution per call" : "Run duration"}</h3>
    <div class="perf-quantiles">
      <For each={["p50Us", "p95Us", "p99Us"] as const}>{c =>
        <div><span>{c === "p95Us" ? "P95" : labels[c]}</span><strong>{duration(r[c])}</strong>
          <Show when={r.previous}><Change row={r} field={c} /></Show>
        </div>
      }</For>
    </div>
    <p>{count(r.timed)} timed · {duration(r.executionUs)} total work · {duration(r.queueUs)} total queue</p>
    <Show when={r.previous}><p>Changes compare with the previous period.</p></Show>
    {facts(["p95QueueUs", ...(step ? ["criticalRate" as const] : []), "success", "firstPass", "retries", "retryTimeUs", "cache"])}
    <Show when={!step}>
      <h3>Steps by total work</h3>
      <For each={steps().slice(0, 5)} fallback={<p>No steps for this pipeline in the returned rows.</p>}>{s =>
        <a class="perf-step" href={p.view.href({ inspect: stepId(s, s.name!) })}>
          <span>{s.name}</span><strong>{duration(s.executionUs)}</strong><ChevronRight />
        </a>
      }</For>
      <a class="link" href={drill(p.view, r)}>View step performance <ListTree /></a>
    </Show>
    <div class="perf-pair">
      <h3>{step ? "Recent executions" : "Recent runs"}</h3>
      <label><input type="checkbox" checked={failed()} onChange={e => filter(e.currentTarget.checked)} />Failed only</label>
    </div>
    <Show when={step && latest}><p>Each run shows total execution and the worst outcome across calls.</p></Show>
    <For each={samples()} fallback={<p>{failed() ? "No failures among these samples." : "No recent samples in this range."}</p>}>{s =>
      <a class="perf-execution" href={p.view.analyze(s.id, s.invocation)}>
        <Status value={s.status} />
        <span><strong>{s.id}{s.invocation != null ? ` · #${s.invocation}` : ""}</strong><time>{stamp.format(s.startedAt / 1000)}</time></span>
        <span>{duration(s.durationUs)}<Show when={s.calls != null}><span>{s.calls} {s.calls === 1 ? "call" : "calls"}</span></Show></span>
        <ChevronRight />
      </a>
    }</For>
    <h3>Outcomes</h3>
    {facts(["passed", "failed", "canceled", ...(step ? ["blocked" as const] : []), "recoveries", "preemptions"])}
    <h3>Resources</h3>
    {facts(["cacheHits", "cacheMisses", ...resources])}
    <Show when={latest?.peakMemoryBytes != null}>
      <div class="perf-pair"><span>Latest peak</span><strong>{size(latest?.peakMemoryBytes)}</strong></div>
    </Show>
  </>
}

export function PerformanceInspector(p: ReportView) {
  const selected = createMemo(() => performanceItem(p.report, p.query.get("inspect")))
  return <div class="perf-detail">
    <Show when={selected()} keyed fallback={<p>This selection is unavailable for the current filters.</p>}>
      {item => <>
        <Show when={scoped(p, item)} fallback={
          <a class="perf-pipeline" href={p.narrow(item)} title="Filter Insights to this pipeline">
            <Workflow />{scope(item)}<ArrowUpRight />
          </a>
        }>
          <Show when={"kind" in item || item.name != null} fallback={<strong class="perf-headline">{scope(item)}</strong>}>
            <a class="perf-pipeline" href={p.href({ inspect: pipelineId(item) })} title="Inspect pipeline performance">
              <Workflow />{scope(item)}<ArrowUpRight />
            </a>
          </Show>
        </Show>
        {"kind" in item ? <FindingEvidence view={p} finding={item}>
          <Actions view={p} pipe={item} candidate={item.recent.example} baseline={item.previous?.example ?? ""} />
        </FindingEvidence> : <RowDetails view={p} row={item} />}
      </>}
    </Show>
  </div>
}
