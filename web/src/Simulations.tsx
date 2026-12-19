import { createSignal, Errored, Show } from "solid-js"
import { ChartSpline, History, ListFilter } from "@lucide/solid"
import { post, type Identity } from "./catalog"
import type { Run } from "./model"
import { Filters, intervalLabel } from "./insights/Filters"
import { periods, range } from "./insights/report"
import { createRunRequest, RequestStatus } from "./insights/runRequest"
import { defaults, scenario, type SimulationReport, type Workload } from "./simulation"
import { experiments, type Engine, type Study } from "./simulations/study"
import { Workspace } from "./simulations/Workspace"
import "./insights/trends.css"
import "./simulations/live.css"

type Props = { hash: string; runs: Run[]; user?: string; pipelines?: Identity[] }

// One coordinator study at a time. Abort both on cancel and on scope change,
// and guard against a response already queued when the user stopped the run.
function coordinator(url: string, w: Workload): Engine {
  let job: AbortController | undefined
  return {
    run({ draft }, finish) {
      const body = scenario(draft, w)
      job = new AbortController()
      const { signal } = job
      post<SimulationReport>(url, body, signal).then(
        report => { if (!signal.aborted) finish({ report }) },
        error => { if (!signal.aborted) finish({ error: error.message }) },
      )
    },
    stop() { job?.abort() },
  }
}

type DraftBuffer = { last?: { hash: string; study: Study } }

function Page(p: Props & { buffer: DraftBuffer }) {
  const query = new URLSearchParams(p.hash.split("?")[1])
  if (!periods.some(([key]) => key === query.get("range"))) query.set("range", "24h")
  const [end, setEnd] = createSignal(Date.now() * 1000)
  const period = () => range(query, end())
  function href(change: Record<string, string>) {
    const next = new URLSearchParams(query)
    for (const [k, v] of Object.entries(change)) v ? next.set(k, v) : next.delete(k)
    return `#@simulations?${next}`
  }
  function scope({ from, to }: Workload | ReturnType<typeof range>) {
    const params = new URLSearchParams({ from: String(from), to: String(to) })
    for (const name of ["project", "pipeline"]) if (query.get(name)) params.set(name, query.get(name)!)
    return params
  }
  const workload = createRunRequest<Workload>(() => `/api/simulations?${scope(period())}`)
  const [expanded, toggle] = createSignal(false)
  const active = query.get("project") || query.get("pipeline") || period().preset === "custom"
  function Heading() {
    return <>
      <h1>Simulations</h1>
      <button class="launch-link sw-filter" aria-label="History filters" aria-expanded={expanded() ? "true" : "false"} data-active={active ? "" : undefined}
        onClick={() => toggle(!expanded())}><ListFilter /></button>
      <div class="catalog sw-filters" data-open={expanded() ? "" : undefined}>
        <Filters query={query} runs={p.runs} options={p.pipelines || []} period={period()} loading={workload.loading}
          pinned={false} system={false} href={href} narrow={({ project, pipeline }) => href({ project, pipeline })}
          zoom={({ from, to }) => location.hash = href({ from: String(from), to: String(to) })}
          refresh={() => period().preset === "custom" ? workload.refresh() : setEnd(Date.now() * 1000)} />
      </div>
      <a class="launch-link sw-insights" title="Open this window in Insights" aria-label="Open in Insights" href={`#@insights?${scope(period())}`}><ChartSpline /><span>Insights</span></a>
    </>
  }
  function Header() {
    return <header class="sw-top"><Heading /></header>
  }
  return <Show when={workload.data} keyed fallback={<div class="sw-shell">
    <Header />
    <div class="blank"><RequestStatus request={workload} loading="Loading run history…" /></div>
  </div>}>{w => {
    const url = `/api/simulations?${scope(w)}`
    // Refresh keeps unsaved settings. A different scope may no longer
    // contain their targets, so offer to restore them instead of applying.
    const last = p.buffer.last
    const initial = last?.hash === p.hash ? last.study : { source: "history", draft: { ...defaults(), name: "History replay" } }
    return <Show when={w.runs} fallback={<div class="sw-shell">
      <Header />
      <div class="blank">
        <History /><strong>No runs to simulate in this period</strong>
        <p>Try a wider range, clear the filters or check <a class="link" href="#@runs">run history</a>.</p>
        <Show when={w.rejected}><p>{w.rejected} submissions rejected in this window.</p></Show>
        <Show when={active}><a class="link" href="#@simulations">Clear filters</a></Show>
      </div>
    </div>}>
      <Show when={workload.error}><RequestStatus request={workload} loading="Refreshing…" /></Show>
      <Workspace initial={initial} templates={experiments(w)} user={p.user}
        restore={last?.hash !== p.hash ? last?.study : undefined}
        onChange={study => { p.buffer.last = { hash: p.hash, study } }}
        engine={coordinator(url, w)} describe={() => w} capture={`${url}&capture=1`}
        heading={<Heading />} window={intervalLabel(w)} />
    </Show>
  }}</Show>
}

export default function Simulations(p: Props) {
  const buffer: DraftBuffer = {}
  return <Show when={p.hash} keyed>{hash =>
    <Errored fallback={(err, reset) => <div class="error" role="alert">{String(err())} <button onClick={reset}>Retry</button></div>}>
      <Page {...p} hash={hash} buffer={buffer} />
    </Errored>
  }</Show>
}
