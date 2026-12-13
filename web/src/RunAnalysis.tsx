import { createQuery } from "./query"
import { createSignal, For, Show } from "solid-js"
import { Tabs } from "./Tabs"
import { ArrowLeft, ArrowLeftRight, ArrowRight, ChartSpline, GitCompare, Layers3, Route, SquareTerminal } from "@lucide/solid"
import { href, short, type Identity } from "./catalog"
import { dateTime, duration, recoveryCount, request, size, Status, type Run, type Usage } from "./model"
import { analysisHref } from "./insightRoutes"
import { DataTable, Measures, number, Report, runHref, type SignalStats, SignalSummary, type Work } from "./InsightUI"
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
const pathSteps = (a: Analysis) => {
  const steps = new Map(a.steps?.map(s => [s.id,s]))
  return (a.criticalPath || []).map(id => steps.get(id)).filter((s): s is Step => !!s)
}
const pathTime = (steps: Step[]) => steps.reduce((sum,s) => sum + s.durationUs, 0)

function Performance(p: { run: Analysis }) {
  const a = p.run
  const path = pathSteps(a), critical = new Set(a.criticalPath)
  const [onlyPath, setOnlyPath] = createSignal(false)
  const [resources, setResources] = createSignal(false)
  const [expanded, setExpanded] = createSignal(false)
  return <>
    <h2><Route />Critical path <Show when={path.length}><small>{duration(pathTime(path))}</small></Show></h2>
    <Show when={path.length} fallback={<p>No timed dependency chain recorded.</p>}>
      <div class="sheet critical-path">
        <p>Longest chain by execution time, excluding queue and backoff.</p>
        <ol>
          <For each={expanded() ? path : path.slice(0,20)}>{s =>
            <li title={`#${s.id} ${s.name}`}>
              <Status value={s.status} /><strong>{s.name}</strong><span>{duration(s.durationUs)}</span>
            </li>
          }</For>
          <Show when={!expanded() && path.length > 20}><li><button class="link" onClick={() => setExpanded(true)}>Show {path.length-20} more</button></li></Show>
        </ol>
      </div>
    </Show>
    <div class="section-tools">
      <h2><Layers3 />Steps <small>{a.steps?.length || 0}</small></h2>
      <Show when={path.length}><label><input type="checkbox" checked={onlyPath()} onChange={e => setOnlyPath(e.currentTarget.checked)} /> Critical path only</label></Show>
      <select aria-label="Step statistics" onChange={e => setResources(e.currentTarget.value === "Resources")}>
        <option>Timing</option><option>Resources</option>
      </select>
    </div>
    <DataTable rows={onlyPath() ? path : a.steps || []} columns={resources()
      ? ["Step", "CPU time", "Peak memory", "Read", "Written", "Throttled"]
      : ["Step", "Execution", "Queue", "Attempts", ...a.recoveries ? ["Retries", "Recoveries"] : [], "Agent"]}>{s => <>
      <td><div class="report-run"><Status value={s.status} /><span>{s.name}</span></div>
        <p class="hint">#{s.id} <Show when={critical.has(s.id)}><Route aria-label="On critical path" /></Show></p></td>
      <Show when={resources()} fallback={<>
        <td>{duration(s.durationUs)}</td><td>{duration(s.queueUs)}</td><td>{s.attempts}</td>
        <Show when={a.recoveries}><td>{s.retries}</td><td>{s.recoveries ?? 0}</td></Show>
        <td>{s.agent || "—"}</td>
      </>}>
        <td>{duration(s.cpuUs)}</td><td>{size(s.peakMemoryBytes)}</td><td>{size(s.readBytes)}</td>
        <td>{size(s.writtenBytes)}</td><td>{duration(s.throttledUs)}</td>
      </Show>
    </>}</DataTable>
  </>
}

function AnalysisView(p: { run: Analysis; coordinator?: boolean; tab: string; select: (value: string) => void }) {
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
      <Status value={a.status} badge />
      <Show when={a.pipeline}><a class="link" href={pipeline}>{pipeName(a)}</a></Show>
      <Show when={a.revision}><code title={a.revision}>{short(a.revision)}</code></Show>
      <Show when={a.startedAt}><time>{dateTime(a.startedAt)}</time></Show>
    </div>
    <Measures items={[
      ["Duration", duration(["running", "waiting", "interrupted"].includes(a.status) ? undefined : a.durationUs), counts.filter(Boolean).join(" · ")],
      ["Total execution", duration(a.executionUs), `${duration(a.queueUs)} queued`],
      ["CPU time", duration(a.cpuUs), a.throttledUs != null ? `${duration(a.throttledUs)} throttled` : ""],
      ["Peak memory", size(a.peakMemoryBytes), a.readBytes != null || a.writtenBytes != null ? `${size(a.readBytes)} read · ${size(a.writtenBytes)} written` : ""],
    ]} />
    <Show when={a.recoveries}>
      <p class="hint">Recoveries count repeats scheduled after unknown outcomes. Execution and queue totals include only recorded timings.</p>
    </Show>
    <SignalSummary stats={a} />
    <Tabs.Root class="analysis-tabs" value={p.tab} onValueChange={e => p.select(e.value)}>
      <Tabs.List>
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
  return <>
    <div class="eyebrow"><a href="#@insights"><ArrowLeft /> Insights</a></div>
    <h1>Run analysis</h1>
    <Report<Analysis> url={() => `/api/insights/run?${new URLSearchParams({ id: p.id })}`} tools={<>
      <a class="report-id" href={runHref(p.id)}><code>{p.id}</code> View run <ArrowRight /></a>
      <a class="launch-link" href={compareHref(baseline(),p.id)}><GitCompare />Compare runs</a>
    </>}>{run => <AnalysisView run={run} coordinator={p.coordinator} tab={tab()} select={select} />}</Report>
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
    <Show when={p.a}> ({sign}{+(Math.abs(delta / p.a) * 100).toFixed(1)}%)</Show>
  </span>
}

function Differences(p: { data: Comparison }) {
  const { baseline: a, candidate: b, steps } = p.data
  const rows: [string, number | undefined, number | undefined, Format][] = [
    ["Duration", a.durationUs, b.durationUs, duration], ["Total execution", a.executionUs, b.executionUs, duration],
    ["Total queue", a.queueUs, b.queueUs, duration], ["CPU time", a.cpuUs, b.cpuUs, duration],
    ["Peak memory", a.peakMemoryBytes, b.peakMemoryBytes, size], ["Retries", a.retries, b.retries, number],
    ["Recoveries", a.recoveries ?? 0, b.recoveries ?? 0, number],
    ["Preemptions", a.preemptions, b.preemptions, number],
  ]
  const ordered = [...steps || []].sort((x,y) => Math.abs(y.candidateUs - y.baselineUs) - Math.abs(x.candidateUs - x.baselineUs))
  const longest = ordered.reduce((n,s) => Math.max(n,s.baselineUs,s.candidateUs),1)
  return <>
    <div class="trend-pair">
      <For each={[a,b]}>{(r,i) => {
        const path = pathSteps(r)
        return <div class="sheet comparison-run">
          <div class="analysis-title"><strong>{i() ? "Candidate" : "Baseline"}</strong><Status value={r.status} badge /></div>
          <a class="link" href={runHref(r.id)}><code>{r.id}</code></a>
          <p>{pipeName(r)} <code title={r.revision}>{r.revision && short(r.revision)}</code></p>
          <time>{r.startedAt && dateTime(r.startedAt)}</time>
          <Show when={path.length}><details><summary>Critical path · {duration(pathTime(path))}</summary>
            <p>{path.map(s => s.name).join(" → ")}</p>
          </details></Show>
          <a class="link analyze" href={analysisHref(r.id)}><ChartSpline />Run analysis</a>
        </div>
      }}</For>
    </div>
    <h2><GitCompare />Run differences</h2>
    <DataTable rows={rows} columns={["Metric","Baseline","Candidate","Change"]}>{([name,x,y,format]) => <>
      <td>{name}</td><td>{x == null ? "—" : format(x)}</td><td>{y == null ? "—" : format(y)}</td>
      <td><Change a={x} b={y} format={format} /></td>
    </>}</DataTable>
    <h2><Layers3 />Step duration</h2>
    <DataTable rows={ordered} columns={["Step","Baseline","Candidate","Change"]}>{s => {
      const added = s.candidateId && !s.baselineId, removed = s.baselineId && !s.candidateId
      return <>
        <td>{s.name} {s.occurrence && s.occurrence > 1 ? `#${s.occurrence}` : ""}</td>
        <td>{added ? "—" : duration(s.baselineUs)}<i class="duration-bar" style={{width: `${100 * s.baselineUs / longest}%`}} /></td>
        <td>{removed ? "—" : duration(s.candidateUs)}<i class="duration-bar" style={{width: `${100 * s.candidateUs / longest}%`}} /></td>
        <td>{added ? "Added" : removed ? "Removed" : <Change a={s.baselineUs} b={s.candidateUs} format={duration} />}</td>
      </>
    }}</DataTable>
  </>
}

export function Comparison(p: { runs: Run[]; first: string; second: string }) {
  const [first, setFirst] = createSignal(() => p.first)
  const [second, setSecond] = createSignal(() => p.second)
  const valid = () => first() && second() && first() !== second()
  function swap() {
    const before = first()
    setFirst(second())
    setSecond(before)
  }
  return <>
    <form class="sheet compare-form" onSubmit={e => { e.preventDefault(); if (valid()) location.hash = compareHref(first(),second()) }}>
      <datalist id="run-options"><For each={p.runs}>{r =>
        <option value={r.id}>{r.name || r.pipeline} · {r.status}</option>
      }</For></datalist>
      <label>Baseline<input list="run-options" placeholder="Choose a recent run or enter an ID" required value={first()} onInput={e => setFirst(e.currentTarget.value)} /></label>
      <button type="button" class="icon" title="Swap runs" onClick={swap}><ArrowLeftRight /></button>
      <label>Candidate<input list="run-options" placeholder="Choose a recent run or enter an ID" required value={second()} onInput={e => setSecond(e.currentTarget.value)} /></label>
      <button type="submit" class="primary" disabled={!valid()}>Compare</button>
    </form>
    <Show when={first() && first() === second()}><p role="status">Choose two different runs.</p></Show>
    <Show when={p.first && p.second && p.first !== p.second}>
      <Report<Comparison> url={() => `/api/insights/compare?${new URLSearchParams({first:p.first,second:p.second})}`}
        tools={<p>Changes are relative to the baseline.</p>}>{data => <Differences data={data} />}</Report>
    </Show>
  </>
}
