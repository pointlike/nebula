import { createSignal, Errored, onSettled, Show } from "solid-js"
import { ArrowRight, CalendarDays, History } from "@lucide/solid"
import { dateTime, type Run } from "./model"
import { HistoryFilters, number, periods, Report } from "./InsightUI"
import { ScenarioEditor } from "./ScenarioEditor"
import { Notices, SimulationResults } from "./SimulationResults"
import { type Draft, type Previous, type SimulationReport, type Workload } from "./simulation"
import "./insights.css"
import "./simulations.css"

type Props = { hash: string; runs: Run[]; user?: string }

function Workspace(p: { workload: Workload; url: string; user?: string }) {
  const [last, setLast] = createSignal<{ draft: Draft; report: SimulationReport; name: string }>()
  const [editing, edit] = createSignal(true)
  const [previous, setPrevious] = createSignal<Previous[]>([])
  let revision = 0
  let panel!: HTMLDivElement
  function switchView(editor: boolean) {
    edit(editor)
    onSettled(() => {
      panel.focus({ preventScroll: true })
      panel.scrollIntoView({ block: "start" })
    })
  }
  function finish(draft: Draft, report: SimulationReport) {
    const prior = last()
    if (prior) {
      // Retain just the measurements. Traces can dwarf the rest of the report.
      const { trace, series, agents, steps, pipelines, waiting, warnings, ...metrics } = prior.report.candidate
      const { seed, durationUs } = prior.report
      setPrevious(rows => [{ name: prior.name, metrics, seed, durationUs }, ...rows.slice(0, 4)])
    }
    setLast({ draft, report, name: `#${++revision} · ${draft.name || "Candidate"}` })
    switchView(false)
  }
  return <div ref={panel} tabindex={-1} class="sim-panel" role="region" aria-label={editing() ? "Scenario editor" : "Simulation results"}>
    <Show when={!editing() && last()} keyed fallback={
      <ScenarioEditor workload={p.workload} url={p.url} user={p.user} initial={last()?.draft}
        finish={finish} back={last() && (() => switchView(false))} />
    }>{result => <SimulationResults {...result} history={p.workload} previous={previous()} edit={() => switchView(true)} />}</Show>
  </div>
}

function Page(p: Props) {
  const query = new URLSearchParams(p.hash.split("?")[1])
  const period = periods.find(([key]) => key === query.get("range")) || periods[1]
  const project = query.get("project") || "", pipeline = query.get("pipeline") || ""
  function scope(project: string, pipeline: string) {
    const params = new URLSearchParams()
    if (project) params.set("project", project)
    if (pipeline) params.set("pipeline", pipeline)
    return params
  }
  function link(range: string, project: string, pipeline: string, base = "#@simulations") {
    const params = scope(project, pipeline)
    params.set("range", range)
    return `${base}?${params}`
  }
  function endpoint(from: number, to: number) {
    const params = scope(project, pipeline)
    params.set("from", String(from))
    params.set("to", String(to))
    return `/api/simulations?${params}`
  }
  function url() {
    const to = Date.now() * 1000
    return endpoint(to - period[2] * 3600e6, to)
  }
  return <div class="catalog scroll sim-catalog"><div class="catalog-body insights simulations">
    <div class="catalog-title">
      <h1>Simulations</h1>
      <a class="link" href={link(period[0], project, pipeline, "#@insights")}>Insights <ArrowRight /></a>
    </div>
    <p>Replay recorded runs in virtual time to test traffic, capacity and failures without executing pipeline code.</p>
    <Report<Workload> url={url} loadingText="Loading workload…" tools={
      <>
        <h2><History />Run history</h2>
        <HistoryFilters range={period[0]} project={project} pipeline={pipeline} runs={p.runs} link={link} />
      </>
    }>{w => <>
      <div class="sim-source">
        <Show when={w.runs}>
          <span><strong>{number(w.runs)}</strong> {w.runs === 1 ? "run" : "runs"}</span>
          <span><strong>{number(w.steps)}</strong> {w.steps === 1 ? "step" : "steps"}</span>
          <span><strong>{number(w.pipelines?.length || 0)}</strong> {w.pipelines?.length === 1 ? "pipeline" : "pipelines"}</span>
          <span><strong>{number(w.agents?.length || 0)}</strong> {w.agents?.length === 1 ? "agent" : "agents"}</span>
        </Show>
        <span class="sim-range"><CalendarDays />{dateTime(w.from)} – {dateTime(w.to)}</span>
        <Show when={project || pipeline}><a class="link" href={link(period[0], "", "")}>Clear filters</a></Show>
      </div>
      <Show when={w.runs || w.rejected}>
        <Notices items={[...w.rejected ? [`${number(w.rejected)} runs excluded from this workload.`] : [], ...w.warnings || []]} />
      </Show>
      <Show when={w.runs} fallback={<div class="sheet empty-report">
        <History /><strong>No runs to simulate in this period</strong>
        <p>Try a wider range, clear the filters or check <a class="link" href="#@runs">run history</a>.</p>
      </div>}>
        <Workspace workload={w} url={endpoint(w.from, w.to)} user={p.user} />
      </Show>
    </>}</Report>
  </div></div>
}

export default function Simulations(p: Props) {
  return <Show when={p.hash} keyed>{hash =>
    <Errored fallback={(err, reset) => <div class="error" role="alert">{String(err())} <button onClick={reset}>Retry</button></div>}>
      <Page {...p} hash={hash} />
    </Errored>
  }</Show>
}
