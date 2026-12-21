import { createMemo, For, Show } from "solid-js"
import {
  ArrowDown, ArrowRight, ArrowUp, ArrowUpRight, ChevronLeft, ChevronRight, CircleX, Clock3,
  GitCompareArrows, MemoryStick, RotateCw, Search, TrendingUp, Workflow,
} from "@lucide/solid"
import type { Identity } from "../catalog"
import { duration, size, Status } from "../model"
import { RunList } from "./Details"
import { rate, scope, type Finding, type MetricKey, type Overview, type Row, type Stats, type View } from "./types"
import {
  findingId, performanceItem, perspectives, rank, spark, stepId, tableOrder, tablePage, type Column, type Perspective,
} from "./performance"
import "./performance.css"

const kinds = {
  duration: { icon: TrendingUp, tone: "amber", title: "Duration increase", measure: "Median duration" },
  failures: { icon: CircleX, tone: "red", title: "Frequent failures", measure: "Failures" },
  retries: { icon: RotateCw, tone: "blue", title: "More retries", measure: "Total retries" },
  queue: { icon: Clock3, tone: "amber", title: "Longer queues", measure: "Median queue time" },
  memory: { icon: MemoryStick, tone: "violet", title: "Memory pressure", measure: "Median peak as % of requested memory" },
}
const percent = (n?: number) => n == null ? "—" : `${+n.toFixed(1)}%`
const count = new Intl.NumberFormat()
const stamp = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" })
const measure = (f: Finding, n: number) => f.kind === "memory" ? percent(n)
  : f.kind === "retries" || f.kind === "failures" ? count.format(n) : duration(n)

export function performanceTitle(inspect: string): string {
  const [type, kind] = inspect.split(":", 2)
  if (type === "step") return "Step performance"
  return type === "finding" && Object.hasOwn(kinds, kind) ? kinds[kind as Finding["kind"]].title : "Investigation"
}

function summary(f: Finding) {
  const now = f.recent.value
  if (f.kind === "failures") return `${now} of the last ${f.recent.samples.length} runs failed`
  if (f.kind === "memory") return `${f.name || "Step"}: median peak reached ${percent(now)} of requested memory`
  if (!f.previous) return `${kinds[f.kind].measure}: ${measure(f, now)}`
  const before = f.previous.value
  if (f.kind === "retries") return `Retries increased from ${before} to ${now}`
  const increase = before ? percent(100 * (now - before) / before) : duration(now)
  return `${kinds[f.kind].measure} up ${increase} · ${duration(before)} → ${duration(now)}`
}

function Findings(p: View & { items: Finding[]; enough: boolean }) {
  const expanded = createMemo(() => p.query.get("perfMore") === "1")
  const shown = createMemo(() => expanded() ? p.items : p.items.slice(0, 3))
  return <section class="perf-findings">
    <h2>Changes worth investigating
      <Show when={p.items.length}><small>{p.items.length}</small></Show>
      <Show when={p.items.length > 3}>
        <a href={p.href({ perfMore: expanded() ? "" : "1" })} aria-expanded={expanded() ? "true" : "false"}>
          {expanded() ? "Show fewer" : `Show all ${p.items.length}`}
        </a>
      </Show>
    </h2>
    <div>
      <For each={shown()} fallback={<p class="perf-empty">{p.enough
        ? "No changes crossed the investigation thresholds in this range."
        : "At least 10 passed or failed runs in one pipeline are needed. Try a wider time range."}</p>}>
        {f => {
          const { icon: Icon, tone } = kinds[f.kind]
          const inspect = findingId(f)
          return <a class="cx-row perf-finding" href={p.href({ inspect })}
            aria-current={p.query.get("inspect") === inspect ? "true" : undefined}>
            <span class="cx-tile" data-tone={tone}><Icon /></span>
            <strong>{scope(f)}</strong>
            <span>{summary(f)}</span>
            <span class="cx-note">{f.kind === "failures" ? "Canceled runs excluded" : "Last 5 passes vs. previous 5"}</span>
            <span class="perf-open"><span>Investigate</span><ArrowRight /></span>
          </a>
        }}
      </For>
    </div>
    <Show when={p.items.length === 20}>
      <p class="hint perf-note">Results are limited to 20 findings. Filter by pipeline or time range to see others.</p>
    </Show>
  </section>
}

const labels = {
  name: "Pipeline", count: "Runs", success: "Success", p50Us: "P50", p95Us: "P95", p99Us: "P99",
  queueUs: "Total queue", executionUs: "Total work", passed: "Passed", failed: "Failed", canceled: "Canceled",
  blocked: "Blocked", retries: "Retries", recoveries: "Recoveries", preemptions: "Preemptions",
  cpuUs: "CPU time", peakMemoryBytes: "Peak memory", throttledUs: "Throttled", readBytes: "Read", writtenBytes: "Written",
}
const views = Object.keys(perspectives) as Perspective[]

function format(s: Stats, col: Column) {
  if (col === "success") return percent(rate(s))
  if (col === "name") return ""
  const n = s[col]
  return n == null ? "—" : col.endsWith("Us") ? duration(n) : col.endsWith("Bytes") ? size(n) : count.format(n)
}

function Spark(p: { row: Row; view: Perspective; label: string }) {
  const items = createMemo(() => [...p.row.samples].reverse())
  const points = createMemo(() => {
    const memory = p.view === "Resources"
    const values = items().map(s => memory ? s.peakMemoryBytes : s.durationUs)
    const line = spark(values)
    if (!line) return
    const render = memory ? size : duration
    const range = line.min === line.max ? render(line.min) : `${render(line.min)} – ${render(line.max)}`
    const summary = `${p.label}: ${line.count} of ${values.length} measured, ${range}. Latest: ${render(values.at(-1))}`
    return { path: line.path, summary }
  }, { lazy: true })
  const outcomes = () => `${p.label}: ${items().map(s => s.status).join(", ")}`
  return <Show when={p.view === "Reliability" && items().length} fallback={
    <Show when={points()} fallback={<span role="img" aria-label={`${p.label}: no measurements`}>—</span>}>{line =>
      <svg class="perf-spark" viewBox="0 0 80 22" role="img" aria-label={line().summary}>
        <title>{line().summary}</title>
        <path d={line().path} fill="none" stroke="currentColor" stroke-linecap="round" stroke-linejoin="round" />
      </svg>
    }</Show>
  }>
    <span class="perf-outcomes" role="img" aria-label={outcomes()} title={outcomes()}>
      <For each={items()}>{s => <i data-status={s.status} />}</For>
    </span>
  </Show>
}

type ReportView = View & { report: Overview }

export function Performance(p: ReportView & { metric: MetricKey }) {
  let section!: HTMLElement
  const steps = createMemo(() => {
    const group = p.query.get("perfGroup")
    return group === "steps" || (group !== "pipelines" && !!p.query.get("pipeline"))
  })
  const view = createMemo(() => views.find(v => v === p.query.get("perfView")) ||
    (p.metric === "success" ? "Reliability" : p.metric === "runs" && !p.query.has("perfSort") ? "Summary" : "Timing"))
  const summary = () => view() === "Summary"
  const columns = createMemo<Column[]>(() => ["count", "success", ...perspectives[view()].filter(c => steps() || c !== "blocked")])
  const label = (c: Column) => steps() && c === "name" ? "Step" : steps() && c === "count" ? "Calls" : labels[c]
  const order = createMemo(() => tableOrder(p.query.get("perfSort"), columns(), view(), p.metric))
  const sortedBy = createMemo(() => order().replace(/^-/, "") as Column)
  const descending = () => order().startsWith("-")
  const sortBy = (c: Column) => {
    const desc = sortedBy() === c ? !descending() : c !== "name" && c !== "success"
    return p.href({ perfSort: (desc ? "-" : "") + c, perfView: view(), perfPage: "" })
  }
  const rows = createMemo(() => (steps() ? p.report.steps : p.report.pipelines)
    .map(r => ({ ...r, group: scope(r), success: rate(r) })))
  const total = () => steps() ? p.report.stepCount : p.report.pipelineCount
  const ranked = createMemo(() => rank(rows(), order()))
  const search = createMemo(() => p.query.get("perfSearch") || "")
  const result = createMemo(() => tablePage(ranked(), search(), p.query.get("perfPage")))
  const page = () => result().page
  function trend() {
    if (view() === "Resources") return "Peak memory"
    if (view() === "Reliability") return steps() ? "Worst outcome per run" : "Outcomes"
    return steps() ? "Execution per run" : "Duration"
  }
  const note = () => `${trend()} · up to 12 recent runs, oldest first`
  function showPage(e: MouseEvent) {
    if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return
    section.focus({ preventScroll: true })
    section.scrollIntoView({ block: "start" })
  }
  function heading(c: Column) {
    return <th scope="col" aria-sort={sortedBy() === c ? descending() ? "descending" : "ascending" : undefined}>
      <a href={sortBy(c)} title={`Sort by ${label(c).toLowerCase()}`}>
        {label(c)}
        <Show when={sortedBy() === c}><Show when={descending()} fallback={<ArrowUp />}><ArrowDown /></Show></Show>
      </a>
    </th>
  }
  return <>
    <div class={summary() ? "perf-reports ix-pair" : "perf-reports"}>
      <section class="perf-breakdown" ref={section} tabindex={-1} aria-label="Performance breakdown">
        <div class="perf-tools">
          <nav class="perf-switch" aria-label="Group performance by">
            <For each={["Pipelines", "Steps"]}>{group =>
              <a href={p.href({ perfGroup: group.toLowerCase(), perfSearch: "", perfPage: "" })}
                aria-current={steps() === (group === "Steps") ? "true" : undefined}>{group}</a>
            }</For>
          </nav>
          <label class="search"><Search />
            <input type="search" aria-label={`Search ${steps() ? "steps" : "pipelines"}`}
              placeholder={steps() ? "Search steps…" : "Search pipelines…"} value={search()}
              onInput={e => location.replace(p.href({ perfSearch: e.currentTarget.value, perfPage: "" }))} />
          </label>
          <select aria-label="Performance perspective" value={view()}
            onChange={e => location.hash = p.href({ perfView: e.currentTarget.value, perfSort: "", perfPage: "" })}>
            <For each={views}>{v => <option>{v}</option>}</For>
          </select>
          <div class="perf-mobile-sort">
            <label>Sort by
              <select value={sortedBy()} onChange={e => location.hash = sortBy(e.currentTarget.value as Column)}>
                <For each={["name" as const, ...columns()]}>{c => <option value={c}>{label(c)}</option>}</For>
              </select>
            </label>
            <a class="launch-link" href={sortBy(sortedBy())} aria-label={`Sort ${descending() ? "ascending" : "descending"}`}>
              <Show when={descending()} fallback={<ArrowUp />}><ArrowDown /></Show>
            </a>
          </div>
        </div>
        <Show when={total() > rows().length}>
          <p class="hint perf-limit">Search and sort apply to the {count.format(rows().length)} {steps()
            ? "steps with the most total work" : "busiest pipelines"} ({count.format(total())} total).</p>
        </Show>
        <div class="perf-table">
          <Show when={result().visible.length} fallback={<p class="perf-empty" role="status">
            {search() ? <>No matching {steps() ? "steps" : "pipelines"}. <a class="link"
              href={p.href({ perfSearch: "", perfPage: "" })}>Clear search</a></> : "No results for this range."}
          </p>}>
            <table aria-label={`${steps() ? "Step" : "Pipeline"} performance by ${view().toLowerCase()}`}>
              <thead><tr>{heading("name")}<Show when={!summary()}><th scope="col" title={note()}>Trend</th></Show><For each={columns()}>{heading}</For></tr></thead>
              <tbody><For each={result().visible}>{r => {
                const inspect = r.name != null ? stepId(r, r.name) : undefined
                return <tr data-selected={inspect && p.query.get("inspect") === inspect ? "" : undefined}>
                  <th scope="row">
                    <a class="perf-name" href={inspect ? p.href({ inspect }) : p.narrow(r)}
                      aria-current={inspect && p.query.get("inspect") === inspect ? "true" : undefined}>
                      <strong>{r.name ?? r.group}</strong>
                      <Show when={inspect}><span>{r.group}</span></Show>
                    </a>
                  </th>
                  <Show when={!summary()}><td class="perf-trend"><Spark row={r} view={view()} label={note()} /></td></Show>
                  <For each={columns()}>{c =>
                    <td data-sorted={sortedBy() === c ? "" : undefined} class={c === "failed" && r.failed ? "perf-bad" : ""}>
                      <span class="perf-label">{label(c)}</span>{format(r, c)}
                    </td>
                  }</For>
                </tr>
              }}</For></tbody>
            </table>
            <footer class="perf-footer">
              <span>{summary() ? "" : note()}</span>
              <span role="status">{result().start + 1}–{result().start + result().visible.length} of {result().total}</span>
              <Show when={result().pages > 1}>
                <a aria-label="Previous page" aria-disabled={page() === 1 ? "true" : undefined}
                  onClick={e => page() > 1 && showPage(e)}
                  href={page() > 1 ? p.href({ perfPage: String(page() - 1) }) : undefined}><ChevronLeft /></a>
                <a aria-label="Next page" aria-disabled={page() === result().pages ? "true" : undefined}
                  onClick={e => page() < result().pages && showPage(e)}
                  href={page() < result().pages ? p.href({ perfPage: String(page() + 1) }) : undefined}><ChevronRight /></a>
              </Show>
            </footer>
          </Show>
        </div>
        <p class="hint perf-note">
          Success excludes {steps() ? "canceled and blocked calls" : "canceled runs"}.
          <Show when={view() === "Timing" || summary()}>
            {" "}Percentiles use {steps() ? "execution per timed call" : "run duration"}.
            <Show when={!summary()}> Total work sums execution across attempts.
              <Show when={steps()}> Trends sum calls within each run.</Show>
            </Show>
          </Show>
          <Show when={view() === "Resources"}> Peak memory is the largest reported peak. Dashes indicate missing measurements.</Show>
        </p>
      </section>
      <RunList {...p} total={p.report.totals.count} rows={p.report.recent} recent />
    </div>
    <Findings {...p} items={p.report.findings} enough={p.report.pipelines.some(r => r.passed + r.failed >= 10)} />
  </>
}

function PipelineLink(p: { view: View; pipe: Identity }) {
  return <a class="perf-pipeline" href={p.view.narrow(p.pipe)} title="Filter Insights to this pipeline">
    <Workflow />{scope(p.pipe)}<ArrowUpRight />
  </a>
}

function distribution(view: View, f: Finding) {
  const groups = f.previous ? [f.previous, f.recent] : [f.recent]
  const max = Math.max(1, ...groups.flatMap(g => g.samples.map(s => s.value)))
  return <div class="perf-distribution">
    <h3>{kinds[f.kind].measure}</h3>
    <For each={groups}>{g => <div>
      <div class="perf-pair">
        <span>{f.kind === "failures" ? "Last 10 non-canceled runs" : g === f.recent ? "Last 5 passes" : "Previous 5 passes"}</span>
        <strong>{measure(f, g.value)}</strong>
      </div>
      <div class="perf-samples" data-previous={g === f.previous ? "" : undefined}>
        <For each={[...g.samples].reverse()}>{s =>
          <a href={view.analyze(s.id)} title={`${s.id} · ${stamp.format(s.startedAt / 1000)} · ${s.status}`}
            aria-label={`Analyze ${s.id}, ${f.kind === "failures" ? s.status : measure(f, s.value)}`}>
            <Show when={f.kind !== "failures"} fallback={<Status value={s.status} />}>
              <i style={{ height: `${Math.max(1, 28 * s.value / max)}px` }} />{measure(f, s.value)}
            </Show>
          </a>
        }</For>
      </div>
    </div>}</For>
    <p>Oldest first within each group. Select a run to analyze it.</p>
  </div>
}

function reason(f: Finding) {
  if (f.kind === "failures") return "Two failures in ten runs trigger a finding. Canceled runs are excluded."
  if (!f.previous) return
  const delta = f.recent.value - f.previous.value
  switch (f.kind) {
    case "duration": return `The median rose by ${duration(delta)} between two groups of five successful runs. The threshold is 30% and 100 ms.`
    case "queue": return `Median time queued across all attempts rose by ${duration(delta)} compared with the previous five successful runs.`
    case "memory": return `Median peak usage rose by ${+delta.toFixed(1)} percentage points compared with the previous five successful runs.`
    case "retries": {
      const retried = (g: Finding["recent"]) => g.samples.filter(s => s.value > 0).length
      return `${retried(f.recent)} of the last 5 successful runs needed retries, compared with ${retried(f.previous)} of the previous 5.`
    }
  }
}

function investigation(view: ReportView, f: Finding) {
  const candidate = f.recent.example
  const baseline = f.previous?.example || ""
  return <>
    <PipelineLink view={view} pipe={f} />
    <strong class="perf-headline">{summary(f)}</strong>
    <p>{reason(f)}</p>
    <div class="run-actions">
      <a class="primary" href={view.compare(baseline, candidate)}><GitCompareArrows />Compare runs</a>
      <a class="launch-link" href={view.analyze(candidate)}>Analyze run<ArrowUpRight /></a>
    </div>
    <Show when={baseline} fallback={<p class="perf-examples">
      Compare <a href={view.analyze(candidate)}>{candidate}</a> with the previous successful run, when available.
    </p>}>
      <p class="perf-examples">
        {f.kind === "retries" ? "Most retries in each group" : "Runs at each median"}:{" "}
        <a href={view.analyze(baseline)}>{baseline}</a> → <a href={view.analyze(candidate)}>{candidate}</a>
      </p>
    </Show>
    {distribution(view, f)}
    <h3>{f.kind === "failures" ? "Failed steps" : "Largest step changes"}</h3>
    <p>{f.kind === "failures" ? "Number of runs with a failure at each step." :
      `${f.kind === "duration" ? "Median execution" : kinds[f.kind].measure} for steps measured in all ten runs.`}</p>
    <For each={f.changes} fallback={<p>No matching steps with a change.</p>}>{c => {
      const delta = c.now - c.before
      const title = `Analyze ${c.name} in ${c.id}`
      // Findings cover the entire range; a changed step can be outside the top rows.
      const inspect = stepId(f, c.name)
      const available = createMemo(() => performanceItem(view.report, inspect))
      return <div class="perf-change">
        <a href={available() ? view.href({ inspect }) : view.analyze(c.id, c.invocation)}
          title={available() ? "Inspect step performance" : title}>{c.name}</a>
        <Show when={f.previous}>
          <span>{measure(f, c.before)} → {measure(f, c.now)}</span>
        </Show>
        <strong>{f.kind === "failures" ? `${c.now} ${c.now === 1 ? "run" : "runs"}` :
          (delta > 0 ? "+" : "−") + (f.kind === "memory" ? `${+Math.abs(delta).toFixed(1)} pp` : measure(f, Math.abs(delta)))}</strong>
        <Show when={available()}>
          <a href={view.analyze(c.id, c.invocation)} aria-label={title} title={title}><ArrowUpRight /></a>
        </Show>
      </div>
    }}</For>
  </>
}

function stepDetails(view: View, r: Row) {
  const latest = r.samples[0]
  const success = rate(r)
  return <>
    <PipelineLink view={view} pipe={r} />
    <strong class="perf-headline">{r.name}</strong>
    <p>
      {count.format(r.count)} {r.count === 1 ? "call" : "calls"} · {success == null ? "No decided calls" : `${percent(success)} success`} ·{" "}
      {count.format(r.retries)} {r.retries === 1 ? "retry" : "retries"}
    </p>
    <Show when={latest}>{s =>
      <div class="run-actions">
        <a class="primary" href={view.analyze(s().id, s().invocation)}>Analyze latest<ArrowUpRight /></a>
        <a class="launch-link" href={view.compare("", s().id)} title={`Compare ${s().id} to the previous success`}>
          <GitCompareArrows />Compare runs
        </a>
      </div>
    }</Show>
    <h3>Execution per call</h3>
    <div class="perf-quantiles">
      <For each={["p50Us", "p95Us", "p99Us"] as const}>{c =>
        <div><span>{labels[c]}</span><strong>{duration(r[c])}</strong></div>
      }</For>
    </div>
    <p>{count.format(r.timed)} timed · {duration(r.executionUs)} total work · {duration(r.queueUs)} queued</p>
    <h3>Recent executions</h3>
    <Show when={latest}><p>Each run shows total execution and the worst outcome across calls.</p></Show>
    <For each={r.samples.slice(0, 5)} fallback={<p>No recent samples in this range.</p>}>{s =>
      <a class="perf-execution" href={view.analyze(s.id, s.invocation)}>
        <Status value={s.status} />
        <span><strong>{s.id}{s.invocation != null ? ` · #${s.invocation}` : ""}</strong><time>{stamp.format(s.startedAt / 1000)}</time></span>
        <span>{duration(s.durationUs)}<Show when={s.calls != null}><span>{s.calls} {s.calls === 1 ? "call" : "calls"}</span></Show></span>
        <ChevronRight />
      </a>
    }</For>
    <h3>Resources</h3>
    <dl class="perf-facts">
      <For each={perspectives.Resources}>{c => <div><dt>{labels[c]}</dt><dd>{format(r, c)}</dd></div>}</For>
      <Show when={latest?.peakMemoryBytes != null}>
        <div><dt>Latest peak</dt><dd>{size(latest?.peakMemoryBytes)}</dd></div>
      </Show>
    </dl>
    <h3>Reliability</h3>
    <dl class="perf-facts">
      <For each={perspectives.Reliability}>{c => <div><dt>{labels[c]}</dt><dd>{format(r, c)}</dd></div>}</For>
    </dl>
  </>
}

export function PerformanceInspector(p: ReportView) {
  const selected = createMemo(() => performanceItem(p.report, p.query.get("inspect")))
  return <div class="perf-detail">
    <Show when={selected()} keyed fallback={<p>This selection is unavailable for the current filters.</p>}>
      {item => "kind" in item ? investigation(p, item) : stepDetails(p, item)}
    </Show>
  </div>
}
