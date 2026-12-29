import { createMemo, createSignal, For, Show } from "solid-js"
import {
  ArrowRight, ChartSpline, ChevronDown, ChevronLeft, ChevronRight, CircleCheck, CircleX, Clock3, Funnel,
  ListChecks, MemoryStick, RotateCw, Timer, Workflow,
} from "@lucide/solid"
import { duration, Status } from "../model"
import { findingGroups, findingValues, highest, measures, percent, preview } from "./overviewData"
import { findingId, pipelineId, spark, stepId } from "./performance"
import { scope, type Finding, type MetricKey, type Overview, type Recent, type Row, type View } from "./types"

type Props = View & { report: Overview }
const filters = ["All", "Regressions", "Improvements"] as const
const kinds = {
  failures: { title: "Frequent failures", icon: CircleX, tone: "red", metric: "success" },
  duration: { title: "Slower runs", icon: Timer, tone: "amber", metric: "median" },
  improvement: { title: "Faster runs", icon: CircleCheck, tone: "green", metric: "median" },
  retries: { title: "More retries", icon: RotateCw, tone: "amber", metric: "firstPass" },
  queue: { title: "Longer queue waits", icon: Clock3, tone: "amber", metric: "queue" },
  memory: { title: "Higher memory use", icon: MemoryStick, tone: "amber", metric: undefined },
} as const

function impact(f: Finding) {
  const now = f.recent.value, before = f.previous?.value
  if (f.kind === "failures") return `${now} of ${f.recent.samples.length} failed`
  if (f.kind === "memory") return `${percent(now)} of request`
  if (f.kind === "retries") return `${now} retries`
  if (before == null) return `${duration(now)} median`
  return `${now < before ? "−" : "+"}${duration(Math.abs(now - before))} median`
}

function detail(f: Finding) {
  const n = f.recent.samples.length
  const top = f.changes[0]
  if (f.kind === "failures") {
    return `Of the last ${n} non-canceled runs, ${f.recent.value} failed.` +
      (top ? ` ${top.name} failed in ${top.now} of those runs.` : "")
  }
  const prev = f.previous?.samples.length
  const group = `the last ${n} successful runs${prev ? ` versus the previous ${prev}` : ""}.`
  switch (f.kind) {
    case "memory": return `Median peak usage rose as a share of requested memory in ${group}`
    case "queue": return `Median time queued across all attempts rose in ${group}`
    case "retries": {
      const retried = (g: Finding["recent"]) => g.samples.filter(s => s.value > 0).length
      return `${retried(f.recent)} of the last ${n} successful runs needed retries` +
        (f.previous ? `, up from ${retried(f.previous)} of the previous ${prev}.` : ".")
    }
    default: return `Median duration ${f.kind === "improvement" ? "fell" : "rose"} in ${group}` +
      (top ? ` Median execution for ${top.name} went from ${duration(top.before)} to ${duration(top.now)}.` : "")
  }
}

export function OverviewFindings(p: Props & { focusTrend: (metric: MetricKey, pipe?: Finding) => void }) {
  let list!: HTMLDivElement
  const [filter, choose] = createSignal<typeof filters[number]>("All")
  const [more, expand] = createSignal(false)
  const groups = createMemo(() => findingGroups(p.report.findings))
  const matches = () => groups()[filter()]
  const visible = createMemo(() => more() ? matches() : matches().slice(0, preview))
  function reveal() {
    const opening = !more()
    expand(opening)
    if (opening) requestAnimationFrame(() => list.children[preview]?.querySelector("button")?.focus())
  }
  function empty() {
    if (filter() !== "All") return `No ${filter().toLowerCase()} in this selection.`
    if (p.report.pipelines.some(r => r.passed + r.failed >= 10)) return "No findings crossed the investigation thresholds."
    return "Findings need at least 10 passed or failed runs in one pipeline. Try a longer range."
  }
  return <section class="io-feed" aria-label="Findings">
    <div class="io-head">
      <h2>Findings</h2>
      <div class="perf-switch io-filters" role="group" aria-label="Filter findings">
        <For each={filters}>{name =>
          <button type="button" aria-pressed={name === filter() ? "true" : "false"} onClick={() => { choose(name); expand(false) }}>
            {name}<span>{groups()[name].length}</span>
          </button>
        }</For>
      </div>
    </div>
    <div class="io-timeline" ref={list}>
      <For each={visible()} fallback={<p role="status" class="io-empty">{empty()}</p>}>{(f, i) => {
        const [expanded, toggle] = createSignal<boolean>()
        const open = () => expanded() ?? i() === 0
        const { icon: Icon, tone, title, metric } = kinds[f.kind]
        const inspect = findingId(f)
        const selected = () => p.query.get("inspect") === inspect
        const scoped = () => (p.query.get("project") || "") === f.project && (p.query.get("pipeline") || "") === f.pipeline
        const values = findingValues(f)
        const line = spark(values)
        const format = f.kind === "memory" ? percent : f.kind === "retries" ? String : duration
        const label = f.kind === "memory" ? "Peak" : f.kind === "retries" ? "Retries" : f.kind === "queue" ? "Queue" : "Median"
        return <article class="io-entry" data-tone={tone} data-current={selected() ? "" : undefined}>
          <h3>
            <button type="button" class="io-summary" aria-current={selected() ? "true" : undefined}
              aria-expanded={open() ? "true" : "false"} onClick={() => toggle(!open())}>
              <span class="io-symbol"><Icon /></span>
              <span class="io-subject">
                <span class="sr-only">{tone === "green" ? "Improvement" : "Regression"}: </span>
                <strong>{title}</strong>
                <span class="io-path">{scope(f).replace("/", " / ")}{f.name && ` / ${f.name}`}</span>
              </span>
              <svg class="io-spark" viewBox="0 0 80 22" preserveAspectRatio="none" aria-hidden="true">
                <Show when={line}>{g => <>
                  <path d={g().path} vector-effect="non-scaling-stroke" />
                  <circle cx={g().x(values.length - 1)} cy={g().y(values[values.length - 1])} r="2" />
                </>}</Show>
              </svg>
              <span class="io-impact">
                <strong>{impact(f)}</strong>
                <Show when={f.kind !== "failures"} fallback={<span>Excludes canceled runs</span>}>
                  <span>{label}
                    <Show when={f.previous}>{before => <>
                      <span class="sr-only">Previous:</span>{format(before().value)}<ArrowRight />
                    </>}</Show>
                    <span class="sr-only">Recent:</span>{format(f.recent.value)}
                  </span>
                </Show>
              </span>
              <ChevronDown class="io-chevron" />
            </button>
          </h3>
          <Show when={open()}>
            <div class="io-detail">
              <p>{detail(f)} <a href={p.compare(f.previous?.example ?? "", f.recent.example)}>Compare runs</a></p>
              <div class="io-actions">
                <a href={p.href({ inspect })}>Investigate<ArrowRight /></a>
                <Show when={scoped() || f.pipeline ? metric : undefined}>{key =>
                  <button type="button" title={`View ${measures[key()].title} trend for ${scope(f)}`}
                    onClick={() => p.focusTrend(key(), scoped() ? undefined : f)}><ChartSpline />View trend</button>
                }</Show>
                <Show when={f.pipeline && !scoped()}>
                  <a href={p.narrow(f)}><Funnel />Filter to pipeline</a>
                </Show>
              </div>
            </div>
          </Show>
        </article>
      }}</For>
    </div>
    <Show when={matches().length > preview}>
      <button type="button" class="io-more" aria-expanded={more() ? "true" : "false"} onClick={reveal}>
        <ChevronDown class="io-chevron" />{more() ? "Show fewer findings" : `Show ${matches().length - preview} more`}
      </button>
    </Show>
    <Show when={p.report.findings.length >= 20}>
      <p class="hint">Limited to 20 findings. Filter by pipeline or time range to see others.</p>
    </Show>
  </section>
}

const groups = ["Runs", "Steps", "Pipelines"] as const
const runSorts = { new: "Latest", slow: "Slowest", failed: "Failed", retries: "Most retries", queue: "Longest queue" }
const rowSorts = { p95Us: "P95 duration", failed: "Failed", retries: "Retries", queueUs: "Total queue", executionUs: "Total work" }
const stamp = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" })
const pageSize = 4

export function Evidence(p: Props) {
  const [group, switchTo] = createSignal<typeof groups[number]>("Runs")
  const [rowOrder, orderRows] = createSignal<keyof typeof rowSorts>("p95Us")
  const [offset, go] = createSignal(0)
  const runs = () => group() === "Runs"
  const steps = () => group() === "Steps"
  const runOrder = createMemo(() => p.query.get("failed") === "1" ? "failed"
    : (Object.keys(runSorts) as (keyof typeof runSorts)[]).find(k => k === p.query.get("order")) ?? "new")
  const rowLabels = createMemo(() => steps() ? { ...rowSorts, p95Us: "P95 execution" } : rowSorts)
  const orders = () => runs() ? runSorts : rowLabels()
  const sort = () => runs() ? runSorts[runOrder()] : rowLabels()[rowOrder()]
  const items = createMemo<(Recent | Row)[]>(() => {
    if (!runs()) return highest(steps() ? p.report.steps : p.report.pipelines, r => r[rowOrder()])
    const list = p.report.recent
    switch (runOrder()) {
      case "failed": return list.filter(r => r.status === "failed")
      case "slow": return highest(list, r => r.durationUs)
      case "queue": return highest(list, r => r.queueUs)
      case "retries": return highest(list, r => r.retries)
      default: return list
    }
  })
  const total = () => runs() ? p.report.totals.count : steps() ? p.report.stepCount : p.report.pipelineCount
  const limit = () => runs() ? p.report.recent.length : items().length
  const start = () => {
    const n = runs() ? Number(p.query.get("start")) : offset()
    // Older links used pages of ten. Keep the bookmarked run in view.
    return Number.isInteger(n) && n >= 0 && n < items().length ? n - n % pageSize : 0
  }
  const page = createMemo(() => items().slice(start(), start() + pageSize))
  function move(n: number) {
    if (runs()) location.hash = p.href({ start: n ? String(n) : "" })
    else go(n)
  }
  function choose(key: string) {
    if (runs()) location.hash = p.href({ order: key === "failed" ? "" : key, failed: key === "failed" ? "1" : "", start: "" })
    else { orderRows(key as keyof typeof rowSorts); go(0) }
  }
  function value(item: Recent | Row) {
    if ("id" in item) return runOrder() === "retries" ? `${item.retries} ${item.retries === 1 ? "retry" : "retries"}`
      : duration(runOrder() === "queue" ? item.queueUs : item.durationUs)
    return rowOrder() === "failed" ? item.failed.toLocaleString() : rowOrder() === "retries" ? item.retries.toLocaleString()
      : duration(item[rowOrder()])
  }
  return <section class="io-evidence" aria-label="Explore runs, steps and pipelines">
    <div class="io-head">
      <div class="perf-switch" role="group" aria-label="Explore">
        <For each={groups}>{g =>
          <button type="button" aria-pressed={group() === g ? "true" : "false"} onClick={() => { switchTo(g); go(0) }}>{g}</button>
        }</For>
      </div>
      <label class="ic-choice">
        {sort()}<ChevronDown />
        <select aria-label={`Order ${group().toLowerCase()}`} value={runs() ? runOrder() : rowOrder()}
          onChange={e => choose(e.currentTarget.value)}>
          <For each={Object.entries(orders())}>{([key, name]) => <option value={key}>{name}</option>}</For>
        </select>
      </label>
    </div>
    <Show when={total() > limit()}>
      <p class="hint">Showing the {runs() ? `latest ${limit()} runs` : steps() ? `${limit()} steps with most work` : `${limit()} busiest pipelines`} of {total().toLocaleString()}. Sorting applies to these results.</p>
    </Show>
    <For each={page()} fallback={<p class="io-empty" role="status">
      No {runs() && runOrder() === "failed" ? "failed " : ""}{group().toLowerCase()} in this selection.
    </p>}>{item => {
      if ("id" in item) return <a class="io-item" href={p.analyze(item.id)}
        title={`Analyze ${item.id} · ${scope(item)} · ${duration(item.executionUs)} execution · ${duration(item.queueUs)} queued · ${item.revision}`}>
        <Status value={item.status} />
        <span><strong>{scope(item)}</strong><span><code>{item.id}</code> · {stamp.format(item.startedAt / 1000)}</span></span>
        <span>{value(item)}</span><ChevronRight />
      </a>
      const inspect = item.name == null ? pipelineId(item) : stepId(item, item.name)
      return <a class="io-item" href={p.href({ inspect })} aria-current={p.query.get("inspect") === inspect ? "true" : undefined}
        title={item.name ? `${scope(item)} / ${item.name}` : scope(item)}>
        {item.name == null ? <Workflow /> : <ListChecks />}
        <span><strong>{item.name ?? scope(item)}</strong>
          <span>{item.name != null && `${scope(item)} · `}{item.count.toLocaleString()} {item.name == null ? "run" : "call"}{item.count !== 1 && "s"}</span>
        </span>
        <span>{value(item)}</span><ChevronRight />
      </a>
    }}</For>
    <div class="io-pager">
      <Show when={!runs()}>
        <a href={p.href({
          section: "performance", perfGroup: steps() ? "steps" : "pipelines", perfSearch: "", perfPage: "", inspect: "",
          perfView: rowOrder() === "failed" || rowOrder() === "retries" ? "Reliability" : "Timing",
          perfSort: `-${rowOrder()}`, perfField: "", perfExtra: "",
        })}>
          Performance <ArrowRight />
        </a>
      </Show>
      <Show when={items().length > pageSize}>
        <span role="status">{start() + 1}–{start() + page().length} of {items().length.toLocaleString()}</span>
        <button type="button" disabled={!start()} aria-label={`Previous ${group().toLowerCase()}`} onClick={() => move(start() - pageSize)}><ChevronLeft /></button>
        <button type="button" disabled={start() + pageSize >= items().length} aria-label={`Next ${group().toLowerCase()}`} onClick={() => move(start() + pageSize)}><ChevronRight /></button>
      </Show>
    </div>
  </section>
}
