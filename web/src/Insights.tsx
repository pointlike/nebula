import { createEffect, createMemo, createSignal, Errored, For, Match, onSettled, Show, Switch } from "solid-js"
import type { JSX } from "@solidjs/web"
import { ArrowRight } from "@lucide/solid"
import { href as pipelineHref, type Identity } from "./catalog"
import type { Run } from "./model"
import { ownsKeyboard } from "./keyboard"
import { Inspector } from "./cluster/Inspector"
import { RunAnalysis } from "./insights/Analysis"
import { Comparison } from "./insights/Compare"
import { Revisions } from "./insights/Revisions"
import { BucketDetail, Invocation, RecoveryDetail } from "./insights/Details"
import { Filters, intervalLabel } from "./insights/Filters"
import { PerformanceInspector, performanceTitle } from "./insights/Performance"
import { System, SystemAlerts } from "./insights/System"
import { Trends } from "./insights/Trends"
import { intervalRows, normalize, range, reportURL, route, selectedInterval, type Response } from "./insights/report"
import { createRunRequest, RequestStatus } from "./insights/runRequest"
import { metrics, type View, type Window } from "./insights/types"
import "./inspector.css"
import "./cluster.css"
import "./insights.css"
import "./insights/trends.css"

type Props = {
  hash: string; runs: Run[]; coordinator: boolean; pipelines?: Identity[]
  pipe?: Identity; children?: JSX.Element
}

const reports = [["overview", "Overview"], ["performance", "Performance"]] as const
const tabs = [...reports, ["compare", "Compare"], ["system", "System"]] as const
const now = () => Date.now() * 1000

function Workspace(p: Props) {
  const current = createMemo(() => route(p.hash, p.pipe))
  const page = createMemo(() => current().page)
  const query = () => current().query
  const performance = createMemo(() => current().performance)
  const active = () => page() !== "trends" ? page() : performance() ? "performance" : "overview"
  const revisions = createMemo(() => p.coordinator && page() === "compare" && query().get("compareBy") === "revisions")
  const view: View = {
    get query() { return query() },
    get runs() { return p.runs },
    get coordinator() { return p.coordinator },
    href: (change, target) => current().href(change, target),
    compare: (first, second) => current().href({ first, second, inspect: "" }, "compare"),
    analyze: (id, step) => current().href({ id, inspect: step ? `invocation:${step}` : "" }, "run"),
    narrow: ({ project, pipeline }) => current().href({ project, pipeline }, "trends"),
  }
  const metric = createMemo(() => metrics.find(k => k === query().get("metric")) ?? "duration")
  const selected = createMemo(() => query().get("inspect") || "")
  const runId = createMemo(() => query().get("id"))
  const [detailVersion, reloadDetail] = createSignal(1)
  const close = () => location.replace(view.href({ inspect: "" }))
  const zoom = ({ from, to }: Window) => { location.hash = view.href({ from: String(from), to: String(to) }) }
  const [end, advance] = createSignal(now())
  // Stable range identity through chart, picker and table interactions.
  const interval = createMemo(() => range(query(), end()), {
    equals: (a, b) => a.from === b.from && a.to === b.to && a.preset === b.preset,
  })
  const prior = () => ({ from: 2 * interval().from - interval().to, to: interval().from })
  const previous = createMemo(() => query().get("previous") !== "off")
  const overview = createRunRequest<Response>(() => page() === "trends"
    ? reportURL(query(), interval(), previous() ? "previous" : "explore") : "")
  const report = createMemo(() => overview.data && normalize(overview.data))
  const pin = createMemo(() => {
    const data = report()
    return data && selectedInterval(query(), data)
  }, { equals: (a, b) => a?.bucket === b?.bucket && a?.url === b?.url })
  const filtered = createRunRequest<Response>(() => pin()?.url || "")
  const breakdown = createMemo(() => {
    const selection = pin(), data = report()
    if (!selection || !data) return data
    return selection.url ? filtered.data && normalize(filtered.data) : intervalRows(data, selection.bucket)
  })
  const options = createMemo(() => [...p.pipelines || [], ...report()?.pipelines || []])
  const scopedPipeline = createMemo(() => {
    if (p.pipe || page() !== "trends") return
    const project = query().get("project"), pipeline = query().get("pipeline")
    if (project && pipeline) return p.pipelines?.find(r => r.project === project && r.pipeline === pipeline)
  })
  function refresh() {
    if (page() === "trends" && interval().preset === "custom") {
      overview.refresh()
      if (pin()?.url) filtered.refresh()
    }
    advance(now())
  }
  function tabHref(id: typeof tabs[number][0]) {
    if (id === "overview" || id === "performance") return view.href({ section: id, inspect: "" }, "trends")
    const run = query().get("id")
    if (id === "compare" && run && !query().has("second")) return view.href({ second: run }, id)
    return view.href({ inspect: "" }, id)
  }
  const panel = document.createElement("div")
  panel.className = "ix-panel"
  const selection = createMemo(() => {
    const [kind, id] = selected().split(":")
    if (page() === "trends") {
      const full = report()
      if (!full) return
      if (kind === "bucket") {
        const bucket = full.series[Number(id)]
        const data = pin()?.bucket === bucket ? breakdown() : full
        if (bucket && data) return {
          title: "Run activity", body: () => <BucketDetail {...view} report={data} bucket={bucket} zoom={zoom} />,
        }
        return
      }
      if (kind !== "pipeline" && kind !== "step" && kind !== "finding") return
      const data = breakdown()
      if (data && pin()?.bucket.count !== 0) return {
        title: performanceTitle(selected()), body: () => <PerformanceInspector {...view} report={data} />,
      }
    }
    if (page() === "system" && p.coordinator && kind === "recovery") return {
      title: "Recovered runs", body: () => <RecoveryDetail {...view} window={interval()} />,
    }
    const run = runId(), step = Number(id)
    if (page() === "run" && kind === "invocation" && run && Number.isSafeInteger(step) && step > 0) return {
      title: `Step #${step}`, body: () => <Show when={detailVersion()} keyed>{_version =>
        <Invocation {...view} id={run} invocation={step} />
      }</Show>,
    }
  })
  let scroll!: HTMLDivElement
  let pendingTrend = ""
  function focusTrend() {
    const trend = scroll.querySelector<HTMLElement>(".io-trend")
    trend?.focus({ preventScroll: true })
    trend?.scrollIntoView({ block: "nearest" })
  }
  function showTrend(href: string, rescope: boolean) {
    // Filtering to a finding's pipeline replaces the chart after the fetch.
    if (rescope) pendingTrend = href
    location.hash = href
    if (!rescope) focusTrend()
  }
  const positions = new Map<string, number>()
  const scrollKey = createMemo(() => {
    if (page() === "trends") return report() && active() + reportURL(query(), interval(), "explore")
    return page() + ":" + (query().get("id") || "")
  })
  createEffect(scrollKey, key => {
    if (!key) return
    scroll.scrollTop = positions.get(key) || 0
    if (pendingTrend && pendingTrend === location.hash) focusTrend()
    pendingTrend = ""
  })
  onSettled(() => {
    const escape = (e: KeyboardEvent) => {
      if (e.key === "Escape" && selected() && !e.defaultPrevented && !ownsKeyboard(e)) close()
    }
    window.addEventListener("keydown", escape)
    return () => window.removeEventListener("keydown", escape)
  })

  return <div class="cx-main ix-page">
    <div class={"catalog scroll" + (p.pipe ? " pipelines" : "")} ref={scroll}
      onScroll={() => { const key = scrollKey(); if (key) positions.set(key, scroll.scrollTop) }}>
      <div class="catalog-body">
        {p.children}
        <div class="ix-tools">
          <Show when={!p.pipe}><h1 class="sr-only">{page() === "run" ? "Run analysis" : "Insights"}</h1></Show>
          <nav class="subnav" aria-label="Insights">
            <For each={p.pipe ? reports : tabs}>{([id,name]) =>
              <a href={tabHref(id)} aria-current={active() === id ? "page" : undefined}>{name}</a>
            }</For>
          </nav>
          <Show when={page() === "trends" || page() === "system" || revisions()}>
            <div class="ix-controls" role="group" aria-label="Report filters">
              <Filters {...view} options={options()} period={interval()} system={page() !== "trends"} pinned={!!p.pipe}
                refresh={refresh} loading={overview.loading} zoom={zoom} />
              <Show when={page() === "trends"}>
                <label title={prior().from >= 0 ? intervalLabel(prior()) : "No complete preceding period"}>
                  <input type="checkbox" checked={previous()}
                    onChange={e => location.hash = view.href({ previous: e.currentTarget.checked ? "" : "off" })} />
                  Previous period
                </label>
              </Show>
              <Show when={p.pipe}>
                <a class="link" href={tabHref("compare")}>Compare runs <ArrowRight /></a>
                <a class="link" href={view.href({ project: "", pipeline: "" })}>All insights <ArrowRight /></a>
              </Show>
              <Show when={scopedPipeline()}>{pipe =>
                <a class="link" href={pipelineHref(pipe())}>Open pipeline <ArrowRight /></a>
              }</Show>
            </div>
          </Show>
        </div>
        <Switch>
          <Match when={page() === "trends"}>
            <Show when={p.coordinator}><SystemAlerts link={tabHref("system")} refreshKey={end()} /></Show>
            <RequestStatus request={overview} loading="Loading insights…" />
            <Show when={report()}>{data =>
              <Trends {...view} performance={performance()} report={data()} metric={metric()} zoom={zoom}
                showTrend={showTrend} pinned={pin()?.index} breakdown={breakdown()}>
                <RequestStatus request={filtered} loading="Loading interval…" />
              </Trends>
            }</Show>
          </Match>
          <Match when={page() === "compare"}>
            <Show when={p.coordinator}>
              <nav class="perf-switch ix-compare-mode" aria-label="Compare by">
                <a href={view.href({ compareBy: "" })} aria-current={!revisions() ? "page" : undefined}>Runs</a>
                <a href={view.href({ compareBy: "revisions" })} aria-current={revisions() ? "page" : undefined}>Revisions</a>
              </nav>
            </Show>
            <Show when={revisions()} fallback={<Comparison {...view} />}>
              <Show when={end()} keyed>{_stamp => <Revisions {...view} window={interval()} options={options()} />}</Show>
            </Show>
          </Match>
          <Match when={page() === "system"}>
            <System {...view} window={interval()} live={p.coordinator && interval().preset !== "custom"}
              zoom={zoom} refresh={refresh} refreshKey={end()} panel={panel} />
          </Match>
          <Match when={page() === "run"}><RunAnalysis {...view} refreshDetail={() => reloadDetail(n => n + 1)} /></Match>
        </Switch>
      </div>
    </div>
    {panel}
    <Inspector open={selection() ? selected() : ""} agent={false} title={selection()?.title || "Details"}
      widthKey="nebula.insightsInspectorWidth" close={close}>
      <Show when={selection()} keyed>{item => item.body()}</Show>
    </Inspector>
  </div>
}

export default function Insights(p: Props) {
  return <Errored fallback={(err, reset) => <div class="error" role="alert">
    {String(err())} <button class="link" onClick={reset}>Retry</button>
  </div>}>
    <Workspace {...p} />
  </Errored>
}
