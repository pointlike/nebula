import { createEffect, createMemo, createSignal, For, Show } from "solid-js"
import { ArrowLeftRight, ArrowUpRight, ChevronDown, GitCommitHorizontal, GitCompare, Workflow } from "@lucide/solid"
import { key, short, type Identity } from "../catalog"
import { dateTime, label, Status } from "../model"
import { revisionMetrics, revisionPipelines, revisionURL, stepMedian, type RevisionReport } from "./revisionData"
import { createRunRequest, RequestStatus } from "./runRequest"
import type { View, Window } from "./types"
import "./revisions.css"

type Props = View & { window: Window; options: Identity[] }
const date = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric", year: "numeric" })
const count = new Intl.NumberFormat().format
const runs = (n: number) => `${count(n)} ${n === 1 ? "run" : "runs"}`
const reset = { baseRevision: "", candidateRevision: "" }

function createComparison(p: Props, pipe: () => Identity | undefined) {
  const base = () => p.query.get("baseRevision") || ""
  const candidate = () => p.query.get("candidateRevision") || ""
  const url = createMemo(() => revisionURL(pipe(), p.window, base(), candidate()))
  // Pin inferred selections in the hash without a second scan. Only the
  // current response can serve the equivalent, explicitly pinned URL.
  const [pin, setPin] = createSignal<{ explicit: string; original: string }>()
  const source = createMemo(() => pin()?.explicit === url() ? pin()!.original : url())
  createEffect(source, () => { setPin(undefined) })
  const request = createRunRequest<RevisionReport>(source)
  createEffect(() => {
    const data = request.data, item = pipe()
    if (!data || !item) return
    const baseRevision = data.baseline?.revision || base()
    const candidateRevision = data.candidate?.revision || candidate()
    const inferred = !p.query.get("project") || !p.query.get("pipeline")
    if (!inferred && base() === baseRevision && candidate() === candidateRevision) return
    return {
      href: p.href({ ...(inferred ? item : {}), baseRevision, candidateRevision }, "compare"),
      explicit: revisionURL(item, p.window, baseRevision, candidateRevision), original: url(),
    }
  }, result => {
    if (!result) return
    setPin(result)
    location.replace(result.href)
  })
  return request
}

function Picker(p: { view: View; data: RevisionReport; baseline?: boolean }) {
  const group = p.baseline ? p.data.baseline : p.data.candidate
  const side = p.baseline ? "Baseline" : "Candidate"
  const selected = group?.revision || p.view.query.get(p.baseline ? "baseRevision" : "candidateRevision") || ""
  const other = (p.baseline ? p.data.candidate : p.data.baseline)?.revision
  const choose = (id: string) => {
    location.hash = p.view.href({ [p.baseline ? "baseRevision" : "candidateRevision"]: id }, "compare")
  }
  return <section class="sheet cmp-card">
    <div class="cmp-label">
      <span data-tone={p.baseline ? "blue" : "violet"}>{p.baseline ? "A" : "B"}</span>{side}
      <Show when={group}>{g =>
        <a class="link" href={p.view.analyze(g().latest)} title={`${g().latest} · ${dateTime(g().lastAt)}`}
          aria-label={`${side} latest run: ${g().latest}, ${label(g().latestStatus)}`}>
          <Status value={g().latestStatus} />Latest run<ArrowUpRight />
        </a>
      }</Show>
    </div>
    <div class="ix-filters">
      <label title={selected}>
        <GitCommitHorizontal /><code>{selected ? short(selected) : "Select revision"}</code><ChevronDown />
        <select aria-label={`${side} revision`} value={selected} disabled={!p.data.revisions.some(r => r.revision !== other)}
          onChange={e => choose(e.currentTarget.value)}>
          <Show when={!group}><option value={selected} disabled>{selected ? `${short(selected)} · No runs` : "Select revision"}</option></Show>
          <For each={p.data.revisions}>{r =>
            <option value={r.revision} title={r.revision} disabled={r.revision === other}>
              {short(r.revision)} · {date.format(r.lastAt / 1000)} · {runs(r.count)}
            </option>
          }</For>
        </select>
      </label>
    </div>
    <div class="rv-summary">
      <Show when={group} fallback={selected ? "No runs in this range." : "No other revision in this range."}>{g => <>
        <span>{date.formatRange(g().firstAt / 1000, g().lastAt / 1000)}</span>
        <span title={`${count(g().passed)} passed, ${count(g().failed)} failed, ${count(g().canceled)} canceled`}>{runs(g().count)}</span>
      </>}</Show>
    </div>
  </section>
}

type Row = ReturnType<typeof revisionMetrics>[number] & { baselineTitle?: string; candidateTitle?: string }
function Differences(p: { label: string; rows: Row[] }) {
  return <div class="sheet ia-table rv-table">
    <table aria-label={`${p.label} differences by revision`}>
      <thead><tr><th>{p.label}</th><th>Baseline</th><th>Candidate</th><th>Change</th></tr></thead>
      <tbody>
        <For each={p.rows}>{r =>
          <tr>
            <th scope="row">{r.name}</th>
            <td title={r.baselineTitle}>{r.baseline}</td>
            <td title={r.candidateTitle}>{r.candidate}</td>
            <td data-tone={r.delta?.tone}>{r.delta?.text || "—"}</td>
          </tr>
        }</For>
      </tbody>
    </table>
  </div>
}

function Results(p: { view: View; data: RevisionReport }) {
  const { baseline: a, candidate: b, revisions, steps, stepCount } = p.data
  const missing = (!a && p.view.query.get("baseRevision")) || (!b && p.view.query.get("candidateRevision"))
  return <>
    <Show when={revisions.length}>
      <div class="cmp-pair">
        <Picker view={p.view} data={p.data} baseline />
        {a && b ?
          <a class="cmp-swap" title="Swap revisions" aria-label="Swap revisions"
            href={p.view.href({ baseRevision: b.revision, candidateRevision: a.revision }, "compare")}>
            <ArrowLeftRight />
          </a> : <span />}
        <Picker view={p.view} data={p.data} />
      </div>
    </Show>
    <Show when={p.data.truncated}><p class="hint">Showing recent revisions and any selected older revisions. Narrow the time range to see others.</p></Show>
    {a && b ? <>
      <div class="rv-note">
        <p class="hint">All completed runs on each revision in this range. Step times show the median per timed call.</p>
        <a class="link" href={p.view.compare(a.latest, b.latest)}><GitCompare />Compare latest runs</a>
      </div>
      <Differences label="Metric" rows={revisionMetrics(a, b)} />
      <Show when={steps.length} fallback={<p class="hint">Neither revision recorded worker steps.</p>}>
        <Differences label="Step" rows={steps.map(stepMedian)} />
        <Show when={steps.length < stepCount}>
          <p class="hint">Showing {count(steps.length)} of {count(stepCount)} steps by total execution time across both revisions.</p>
        </Show>
      </Show>
    </> : <p role="status">
      {!revisions.length ? "No runs with recorded revisions in this range." : revisions.length === 1
        ? "Only one revision has runs in this range. Try a wider time range."
        : "A selected revision has no runs in this range. Choose another revision or widen the time range."}
      <Show when={missing}> <a class="link" href={p.view.href(reset, "compare")}>Use latest revisions</a></Show>
    </p>}
  </>
}

export function Revisions(p: Props) {
  const pipelines = createMemo(() => revisionPipelines(p.query, p.options, p.runs))
  const selected = () => pipelines().selected
  const current = createMemo(() => selected() ? key(selected()!) : "")
  const request = createComparison(p, selected)
  function choose(value: string) {
    const item = pipelines().options.find(r => key(r) === value)
    if (item) location.hash = p.href({ ...item, ...reset }, "compare")
  }
  return <div class="cmp-compare rv-comparison">
    <div class="ix-filters rv-scope">
      <label title={current()}>
        <Workflow /><span>{current() || "Choose pipeline"}</span><ChevronDown />
        <select aria-label="Comparison pipeline" disabled={!pipelines().options.length} onChange={e => choose(e.currentTarget.value)}>
          <Show when={!selected()}><option value="" selected disabled>Choose pipeline</option></Show>
          <For each={pipelines().options.map(key)}>{value =>
            <option value={value} selected={value === current()}>{value}</option>
          }</For>
        </select>
      </label>
    </div>
    <Show when={!selected()}><p role="status">{pipelines().options.length
      ? "Choose a project and pipeline to compare revisions." : "No pipelines available for comparison."}</p></Show>
    <Show when={p.query.get("baseRevision") && p.query.get("baseRevision") === p.query.get("candidateRevision")}>
      <p role="status">Choose two different revisions. <a class="link" href={p.href(reset, "compare")}>Use latest revisions</a></p>
    </Show>
    <RequestStatus request={request} loading="Comparing revisions…" />
    <Show when={request.data} keyed>{data => <Results view={p} data={data} />}</Show>
  </div>
}
