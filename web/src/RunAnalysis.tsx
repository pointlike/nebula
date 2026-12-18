import { createQuery } from "./query"
import { createMemo, createSignal, For, Show } from "solid-js"
import { Tabs } from "./Tabs"
import { ArrowLeft, ArrowLeftRight, ArrowRight, ArrowUpRight, ChartSpline, CircleAlert, Clock3, GitCommitHorizontal, GitCompare, Layers3, Route, SquareTerminal, Timer } from "@lucide/solid"
import { href, short, type Identity } from "./catalog"
import { dateTime, duration, label, recoveryCount, request, runPhase, size, Status, type Run, type Usage } from "./model"
import { runLabel } from "./RunPhase"
import { analysisHref } from "./insightRoutes"
import { DataTable, Measures, number, Report, runHref, type SignalStats, SignalSummary, TimingBar, type Work } from "./InsightUI"
import { AppMetrics, type Observation, StructuredLogs } from "./AppTelemetry"

type Step = Usage & Work & {
  id: number; name: string; status: string; durationUs: number; attempts: number; agent?: string
}
type Analysis = Identity & Usage & Work & SignalStats & {
  id: string; revision: string; status: string; startedAt: number; durationUs: number
  criticalPath: number[]; steps: Step[]; observations: Observation[]
}
type Comparison = {
  baseline: Analysis; candidate: Analysis
  steps: { name: string; occurrence?: number; baselineId?: number; candidateId?: number; baselineUs: number; candidateUs: number }[]
}
const compareHref = (first: string, second: string) => `#@insights/compare?${new URLSearchParams({first, second})}`
const pipeName = (a: Analysis) => [a.project, a.pipeline].filter(Boolean).join("/")
const wallTime = (a: Analysis) => ["running", "waiting", "interrupted"].includes(a.status) ? undefined : a.durationUs
const reportPhase = (a: Analysis, runs: Run[]) => a.status === "running" || a.status === "waiting"
  ? runPhase(runs.find(r => r.id === a.id) ?? a) : runPhase(a)
const indexSteps = (a: Analysis) => {
  const byId = new Map<number, Step>()
  for (const step of a.steps || []) byId.set(step.id,step)
  const path = (a.criticalPath || []).map(id => byId.get(id)).filter((s): s is Step => !!s)
  return { byId, path, pathTime: path.reduce((sum,s) => sum + s.durationUs, 0) }
}

function PathSteps(p: { id: string; path: Step[] }) {
  const [count, setCount] = createSignal(12)
  return <ol class="critical-path">
    <For each={p.path.slice(0, count())}>{s => <li>
      <a href={runHref(p.id,s.id)} title={`Inspect #${s.id} ${s.name}`} data-status={s.status}
        aria-label={`Step ${s.id}, ${s.name}, ${label(s.status)}, ${duration(s.durationUs)}`}>
        <Status value={s.status} /><strong>{s.name}</strong><span>{duration(s.durationUs)}</span>
      </a>
      <ArrowRight />
    </li>}</For>
    <Show when={p.path.length > count()}><li>
      <button class="link" onClick={() => setCount(n => n + 12)}>Show more · {count()} of {p.path.length}</button>
    </li></Show>
  </ol>
}

function Performance(p: { run: Analysis }) {
  const a = p.run, steps = a.steps || []
  const { path, pathTime } = indexSteps(a), critical = new Set(a.criticalPath)
  const failed: Step[] = []
  let slowest: Step | undefined, peak = 0
  for (const step of steps) {
    if (step.status === "failed") failed.push(step)
    if (step.status === "passed" && step.durationUs > (slowest?.durationUs || 0)) slowest = step
    peak = Math.max(peak, step.durationUs, step.queueUs)
  }
  const repeats = a.retries || a.recoveries
  const [onlyPath, setOnlyPath] = createSignal(false)
  const [resources, setResources] = createSignal(false)
  const [order, setOrder] = createSignal("default")
  const rows = createMemo(() => {
    const list = onlyPath() ? path : steps
    switch (order()) {
      case "failed": return onlyPath() ? path.filter(s => s.status === "failed") : failed
      case "duration": return [...list].sort((a,b) => b.durationUs - a.durationUs)
      case "queue": return [...list].sort((a,b) => b.queueUs - a.queueUs)
      default: return list
    }
  })
  return <Show when={steps.length} fallback={<p class="missing">No worker steps recorded for this run.</p>}>
    <Show when={failed.length || slowest}>
      <div class="step-focus">
        <Show when={failed[0]}>{s => <a href={runHref(a.id,s().id)} class="failure-count">
          <CircleAlert />{failed.length === 1 ? "Failed step" : `First of ${number(failed.length)} failed steps`}
          <strong>{s().name} · {duration(s().durationUs)}</strong><ArrowUpRight />
        </a>}</Show>
        <Show when={slowest}>{s => <a href={runHref(a.id,s().id)}>
          <Timer />Slowest successful step <strong>{s().name} · {duration(s().durationUs)}</strong><ArrowUpRight />
        </a>}</Show>
      </div>
    </Show>
    <h2><Route />Critical path <Show when={path.length}><small>{duration(pathTime)}</small></Show></h2>
    <Show when={path.length} fallback={<p>No timed dependency chain recorded.</p>}>
      <p class="hint">Longest chain by execution time, excluding queue and backoff. Select a step to inspect it.</p>
      <PathSteps id={a.id} path={path} />
    </Show>
    <div class="section-tools">
      <h2><Layers3 />Steps <small>{number(rows().length)} of {number(steps.length)}</small></h2>
      <Show when={path.length}><label><input type="checkbox" checked={onlyPath()} onChange={e => setOnlyPath(e.currentTarget.checked)} />Critical path only</label></Show>
      <select aria-label="Order or filter steps" onChange={e => setOrder(e.currentTarget.value)}>
        <option value="default">{onlyPath() ? "Path order" : "Step order"}</option>
        <option value="duration">Longest execution</option><option value="queue">Longest queue</option>
        <Show when={failed.length}><option value="failed">Failed only</option></Show>
      </select>
      <select aria-label="Step statistics" onChange={e => setResources(e.currentTarget.value === "Resources")}>
        <option>Timing</option><option>Resources</option>
      </select>
    </div>
    <p class="hint table-note">{resources() ? "Peak memory is the largest measured attempt peak. A dash means no measurement."
      : "Execution and queue times are summed across recorded attempts, including parallel work."}</p>
    <DataTable label="Run steps" rows={rows()} empty="No failed steps on the critical path. Clear the path filter to see all failures." columns={resources()
      ? ["Step", "CPU time", "Peak memory", "Read", "Written", "Throttled"]
      : ["Step", "Execution", "Queue", "Attempts", ...repeats ? ["Retries", "Recoveries"] : [], "Agent"]}>{s => <>
      <th scope="row"><a class="report-run" href={runHref(a.id,s.id)}><Status value={s.status} /><span>{s.name}</span></a>
        <p class="hint">#{s.id} · {label(s.status)} <Show when={critical.has(s.id)}> · Critical path</Show></p></th>
      <Show when={resources()} fallback={<>
        <td>{duration(s.durationUs)}<TimingBar us={s.durationUs} max={peak} /></td>
        <td>{duration(s.queueUs)}<TimingBar us={s.queueUs} max={peak} muted /></td><td>{s.attempts}</td>
        <Show when={repeats}><td>{s.retries}</td><td>{s.recoveries ?? 0}</td></Show>
        <td>{s.agent || "—"}</td>
      </>}>
        <td>{duration(s.cpuUs)}</td><td>{size(s.peakMemoryBytes)}</td><td>{size(s.readBytes)}</td>
        <td>{size(s.writtenBytes)}</td><td>{duration(s.throttledUs)}</td>
      </Show>
    </>}</DataTable>
  </Show>
}

function AnalysisView(p: { run: Analysis; runs: Run[]; coordinator?: boolean; tab: string; select: (value: string) => void }) {
  const a = p.run
  const metrics: Observation[] = [], logs: Observation[] = []
  for (const entry of a.observations || []) (entry.kind === "log" ? logs : metrics).push(entry)
  const pipeline = p.coordinator && a.project ? `${href(a)}/insights` :
    `#@insights?${new URLSearchParams({ project: a.project || "", pipeline: a.pipeline })}`
  const counts = [
    `${a.retries} ${a.retries === 1 ? "retry" : "retries"}`,
    a.recoveries ? recoveryCount(a.recoveries) : "",
    `${a.preemptions} preemption${a.preemptions === 1 ? "" : "s"}`,
  ]
  return <>
    <div class="analysis-title">
      <Status value={reportPhase(a, p.runs)} badge />
      <Show when={a.pipeline}><a class="link" href={pipeline}>{pipeName(a)}</a></Show>
      <Show when={a.revision}><span class="hash"><GitCommitHorizontal /><code title={a.revision}>{short(a.revision)}</code></span></Show>
      <Show when={a.startedAt}><time><Clock3 />{dateTime(a.startedAt)}</time></Show>
    </div>
    <Measures items={[
      ["Run duration", duration(wallTime(a)), counts.filter(Boolean).join(" · ")],
      ["Total execution", duration(a.executionUs), `${duration(a.queueUs)} queued`],
      ["CPU time", duration(a.cpuUs), a.throttledUs != null ? `${duration(a.throttledUs)} throttled` : ""],
      ["Peak memory", size(a.peakMemoryBytes), a.readBytes != null || a.writtenBytes != null ? `${size(a.readBytes)} read · ${size(a.writtenBytes)} written` : ""],
    ]} />
    <Show when={a.recoveries}>
      <p class="hint">Recoveries count repeats scheduled after unknown outcomes. Execution and queue totals include only recorded timings.</p>
    </Show>
    <SignalSummary stats={a} />
    <Tabs.Root class="analysis-tabs" value={p.tab} onValueChange={e => p.select(e.value)}>
      <Tabs.List aria-label="Run analysis">
        <Tabs.Trigger value="performance"><Route />Performance</Tabs.Trigger>
        <Tabs.Trigger value="metrics"><ChartSpline />App metrics <small>{metrics.length}</small></Tabs.Trigger>
        <Tabs.Trigger value="logs"><SquareTerminal />Structured logs <small>{logs.length}</small></Tabs.Trigger>
      </Tabs.List>
      <Tabs.Content value="performance"><Performance run={a} /></Tabs.Content>
      <Tabs.Content value="metrics"><AppMetrics entries={metrics} /></Tabs.Content>
      <Tabs.Content value="logs"><StructuredLogs entries={logs} /></Tabs.Content>
    </Tabs.Root>
  </>
}

export function RunAnalysis(p: { id: string; runs: Run[]; coordinator?: boolean }) {
  const [tab, select] = createSignal("performance")
  // Suggest a baseline from one preceding window, even on a direct link.
  // Comparison also accepts arbitrary IDs, independent of the suggestion.
  const previous = createQuery(() => p.id || false, async id => {
    const page = (q: Record<string,string>) => request<{ runs: Run[] }>(`/api/runs?${new URLSearchParams(q)}`)
    const i = p.runs.findIndex(r => r.id === id)
    const run = i < 0 ? (await page({id})).runs[0] : p.runs[i]
    if (!run) return
    const matches = (r: Run) => r.endedAt && r.project === run.project && (r.pipeline || r.name) === (run.pipeline || run.name)
    const visible = i >= 0 && p.runs.slice(i+1).find(matches)
    if (visible) return visible.id
    const older = await page({ project: run.project || "", pipeline: run.pipeline || "", before: String(run.startedAt || 0), beforeID: id })
    return older.runs.find(matches)?.id
  })
  const baseline = () => previous.loading || previous.error ? "" : previous.data || ""
  if (!p.id) return <div class="sheet empty-report"><strong>No run selected</strong><a class="link" href="#@insights">Choose a recent run</a></div>
  return <>
    <div class="eyebrow"><a href="#@insights"><ArrowLeft /> Insights</a></div>
    <Report<Analysis> url={() => `/api/insights/run?${new URLSearchParams({ id: p.id })}`} tools={<>
      <h1>Run analysis</h1>
      <a class="report-id" href={runHref(p.id)}><code>{p.id}</code> View run <ArrowRight /></a>
      <a class="primary" href={compareHref(baseline(),p.id)}><GitCompare />Compare runs</a>
    </>}>{run => <AnalysisView run={run} runs={p.runs} coordinator={p.coordinator} tab={tab()} select={select} />}</Report>
  </>
}

type Format = (n: number) => string
function Change(p: { a?: number; b?: number; format: Format }) {
  if (p.a == null || p.b == null) return "—"
  const delta = p.b - p.a
  if (!delta) return "No change"
  const sign = delta > 0 ? "+" : "−"
  return <span class={delta > 0 ? "increase" : "decrease"}>
    {sign}{p.format(Math.abs(delta))}
    <Show when={p.a}> <span>({sign}{+(Math.abs(delta / p.a) * 100).toFixed(1)}%)</span></Show>
  </span>
}

function ComparedStep(p: { run: string; side: string; step?: Step; us: number; max: number }) {
  const s = p.step
  if (!s) return "—"
  return <>
    <a class="compare-value" href={runHref(p.run,s.id)} title={`Inspect ${p.side.toLowerCase()} step #${s.id}`}
      aria-label={`${p.side} ${s.name}, step ${s.id}, ${label(s.status)}, ${duration(p.us)}`}>
      <Status value={s.status} />{duration(p.us)}
    </a>
    <TimingBar us={p.us} max={p.max} muted={p.side === "Baseline"} />
  </>
}

function Differences(p: { data: Comparison; runs: Run[] }) {
  const { baseline: a, candidate: b, steps } = p.data
  const baseline = indexSteps(a), candidate = indexSteps(b)
  const rows: [string, number | undefined, number | undefined, Format][] = [
    ["Run duration", wallTime(a), wallTime(b), duration], ["Total execution", a.executionUs, b.executionUs, duration],
    ["Total queue", a.queueUs, b.queueUs, duration], ["CPU time", a.cpuUs, b.cpuUs, duration],
    ["Peak memory", a.peakMemoryBytes, b.peakMemoryBytes, size], ["Retries", a.retries, b.retries, number],
    ["Recoveries", a.recoveries ?? 0, b.recoveries ?? 0, number],
    ["Preemptions", a.preemptions, b.preemptions, number],
  ]
  const ordered = [...steps || []].sort((x,y) => Math.abs(y.candidateUs - y.baselineUs) - Math.abs(x.candidateUs - x.baselineUs))
  const longest = ordered.reduce((n,s) => Math.max(n,s.baselineUs,s.candidateUs),0)
  const [filter, setFilter] = createSignal("all")
  const visible = createMemo(() => {
    switch (filter()) {
      case "failed": return ordered.filter(s => s.candidateId && candidate.byId.get(s.candidateId)?.status === "failed")
      case "longer": return ordered.filter(s => s.baselineId && s.candidateId && s.candidateUs > s.baselineUs)
      case "unmatched": return ordered.filter(s => !s.baselineId || !s.candidateId)
      default: return ordered
    }
  })
  return <div class="comparison-data">
    <div class="trend-pair">
      <For each={[[a,baseline,"Baseline"], [b,candidate,"Candidate"]] as const}>{([r,index,side]) =>
        <div class="sheet comparison-run">
          <div class="analysis-title"><strong>{side}</strong><Status value={reportPhase(r, p.runs)} badge />
            <strong>{duration(wallTime(r))}</strong></div>
          <a class="link" href={runHref(r.id)}><code>{r.id}</code> <ArrowUpRight /></a>
          <p>{pipeName(r)} <code title={r.revision}>{r.revision && short(r.revision)}</code></p>
          <Show when={r.startedAt}><time>{dateTime(r.startedAt)}</time></Show>
          <Show when={index.path.length}><details><summary>Critical path · {duration(index.pathTime)}</summary>
            <PathSteps id={r.id} path={index.path} />
          </details></Show>
          <a class="link analyze" aria-label={`Run analysis for ${r.id}`} href={analysisHref(r.id)}><ChartSpline />Run analysis</a>
        </div>
      }</For>
    </div>
    <h2><GitCompare />Run differences</h2>
    <p class="hint table-note">Duration is elapsed time for a completed run. Execution and queue totals include parallel attempts. A dash means unavailable.</p>
    <DataTable label="Run differences" rows={rows} columns={["Metric","Baseline","Candidate","Change"]}>{([name,x,y,format]) => <>
      <th scope="row">{name}</th><td>{x == null ? "—" : format(x)}</td><td>{y == null ? "—" : format(y)}</td>
      <td><Change a={x} b={y} format={format} /></td>
    </>}</DataTable>
    <div class="section-tools">
      <h2><Layers3 />Step duration <small>{number(visible().length)} of {number(ordered.length)}</small></h2>
      <select aria-label="Filter step differences" onChange={e => setFilter(e.currentTarget.value)}>
        <option value="all">All steps</option><option value="longer">Longer in candidate</option>
        <option value="failed">Failed in candidate</option><option value="unmatched">Added or removed</option>
      </select>
    </div>
    <p class="hint table-note">Matched by name and occurrence, largest execution changes first. Select a duration to inspect that step.</p>
    <DataTable label="Step duration differences" rows={visible()} columns={["Step","Baseline","Candidate","Change"]}
      empty={ordered.length ? "No steps match this filter." : "Neither run recorded worker steps."}>{s => <>
      <th scope="row">{s.name} {s.occurrence && s.occurrence > 1 ? `#${s.occurrence}` : ""}</th>
      <td><ComparedStep side="Baseline" run={a.id} step={s.baselineId ? baseline.byId.get(s.baselineId) : undefined} us={s.baselineUs} max={longest} /></td>
      <td><ComparedStep side="Candidate" run={b.id} step={s.candidateId ? candidate.byId.get(s.candidateId) : undefined} us={s.candidateUs} max={longest} /></td>
      <td>{!s.baselineId ? "Added" : !s.candidateId ? "Removed" : <Change a={s.baselineUs} b={s.candidateUs} format={duration} />}</td>
    </>}</DataTable>
  </div>
}

export function Comparison(p: { runs: Run[]; first: string; second: string }) {
  const [first, setFirst] = createSignal(() => p.first)
  const [second, setSecond] = createSignal(() => p.second)
  const valid = () => first() && second() && first() !== second()
  const dirty = () => first() !== p.first || second() !== p.second
  function swap() {
    const before = first()
    setFirst(second())
    setSecond(before)
  }
  return <>
    <form class="sheet compare-form" aria-label="Compare runs" onSubmit={e => { e.preventDefault(); if (valid()) location.hash = compareHref(first(),second()) }}>
      <datalist id="run-options"><For each={p.runs}>{r =>
        <option value={r.id}>{r.name || r.pipeline} · {runLabel(r)}{r.startedAt ? ` · ${dateTime(r.startedAt)}` : ""}</option>
      }</For></datalist>
      <label>Baseline<input list="run-options" placeholder="Select or enter a run ID" required value={first()} onInput={e => setFirst(e.currentTarget.value)} /></label>
      <button type="button" class="icon" aria-label="Swap runs" title="Swap runs" onClick={swap}><ArrowLeftRight /></button>
      <label>Candidate<input list="run-options" placeholder="Select or enter a run ID" required value={second()} onInput={e => setSecond(e.currentTarget.value)} /></label>
      <button type="submit" class="primary" disabled={!valid() || !dirty()}><GitCompare />Compare</button>
    </form>
    <Show when={first() && first() === second()}><p class="comparison-note" role="status">Choose two different runs.</p></Show>
    <Show when={!p.first || !p.second}>
      <p class="comparison-note">Select two recent runs or enter their IDs to compare timing, resource use and individual steps.</p>
    </Show>
    <Show when={p.first && p.second && p.first !== p.second}>
      <Report<Comparison> url={() => `/api/insights/compare?${new URLSearchParams({first:p.first,second:p.second})}`}
        tools={<p role="status">{dirty() ? "Showing the last comparison. Select Compare to apply your changes." : "Change = candidate − baseline. Percentages are relative to the baseline."}</p>}>{data => <Differences data={data} runs={p.runs} />}</Report>
    </Show>
  </>
}
