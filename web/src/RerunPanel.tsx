import { createMemo, createSignal, For, onCleanup, onSettled, Show } from "solid-js"
import { ArrowRight, ChevronLeft, ChevronRight, FlaskConical, Play, RotateCw, Search, X } from "@lucide/solid"
import { launchRerun, post } from "./catalog"
import { StepSheet } from "./InspectorLayout"
import { createAction, label, Status, stepStatus, type Detail, type Step } from "./model"
import { createQuery } from "./query"
import { impact, selectableStep, selectiveRequest, type RerunDraft, type RerunPlan, type RerunRequest } from "./rerun"
import "./rerun.css"

type Page = { count: number; offset: number; limit: number; page: (id: number) => void }
type Props = Page & {
  source: string; draft: RerunDraft; run: Detail; nodes: Step[]; compact: boolean; close: () => void
}

function Pager(p: Page) {
  return <Show when={p.count > p.limit}>
    <div class="history-pager">
      <button disabled={!p.offset} onClick={() => p.page(p.offset)}><ChevronLeft />Previous</button>
      <span>{p.offset + 1}–{Math.min(p.count, p.offset + p.limit)} of {p.count}</span>
      <button disabled={p.offset + p.limit >= p.count} onClick={() => p.page(p.offset + p.limit + 1)}>Next<ChevronRight /></button>
    </div>
  </Show>
}

// Each review owns a snapshot of the exact request being authorized. Editing
// the selection or changing scope disposes that review and its pending read.
function Review(p: { request: RerunRequest; busy: boolean; launch: () => void; back: () => void }) {
  const lifetime = new AbortController()
  onCleanup(() => lifetime.abort())
  const request = p.request
  const preview = createQuery(() => request, value =>
    post<RerunPlan>("/api/rerun", { ...value, dryRun: true }, lifetime.signal))
  const decisions = createMemo(() => preview.error ? [] : preview.data?.decisions ?? [])
  const totals = createMemo(() => impact(decisions()))
  const [offset, setOffset] = createSignal(0)
  const limit = 100
  const diagnostic = request.mode === "selected" && request.only
  let list!: HTMLDivElement
  return <>
    <div class="scroll rerun-scroll" ref={list}>
      <Show when={!preview.loading} fallback={<p role="status">Checking impact…</p>}>
        <Show when={preview.error}>{error =>
          <div class="error" role="alert">{error().message} <button class="link" onClick={preview.refetch}>Retry</button></div>
        }</Show>
        <Show when={!preview.error}>
          <h3>Impact preview</h3>
          <div class="rerun-counts" role="status">
            <span>{totals().run} run</span><span>{totals().reuse} reuse</span><span>{totals().skip} skip</span>
          </div>
          <Show when={!totals().run} fallback={
            <Show when={!diagnostic}><p>Based on the source run. New branches may change which steps run.</p></Show>
          }><p>No steps would run.</p></Show>
          <Pager count={decisions().length} limit={limit} offset={offset()}
            page={id => { setOffset(Math.floor((id - 1) / limit) * limit); list.scrollTop = 0 }} />
          <For each={decisions().slice(offset(), offset() + limit)}>{d =>
            <div class="rerun-decision">
              <span><strong>#{d.id} · {d.name}</strong>{d.reason}</span>
              <small data-action={d.action}>{label(d.action)}</small>
            </div>
          }</For>
        </Show>
      </Show>
    </div>
    <footer class="run-actions">
      <button disabled={p.busy} onClick={p.back}>{request.mode === "selected" ? "Edit selection" : "Cancel"}</button>
      <button class="primary" disabled={p.busy || preview.loading || !totals().run} onClick={p.launch}>
        <Play />{p.busy ? "Starting…" : diagnostic ? "Start diagnostic" : "Start rerun"}
      </button>
    </footer>
  </>
}

export function RerunPanel(p: Props) {
  const draft = p.draft
  const step = draft.mode === "selected" && draft.step
  const [selected, setSelected] = createSignal(new Set(step ? [step] : []))
  const [downstream, include] = createSignal(true)
  const [reviewing, review] = createSignal(draft.mode === "failed" || !!step)
  const [search, setSearch] = createSignal("")
  const request = createMemo(() => reviewing() && selectiveRequest(p.source, draft, selected(), downstream()))
  const steps = createMemo(() => p.nodes.filter(n => n.kind === "step"))
  const filtered = createMemo(() => {
    const term = search().trim().toLowerCase()
    return term ? steps().filter(n => `#${n.id} ${n.name}`.toLowerCase().includes(term)) : steps()
  })
  const action = createAction()
  const lifetime = new AbortController()
  onCleanup(() => lifetime.abort())
  function toggle(id: number) {
    const next = new Set(selected())
    if (!next.delete(id)) next.add(id)
    setSelected(next)
  }
  function back() {
    action.clearError()
    if (draft.mode === "failed") p.close()
    else review(false)
  }
  const title = draft.mode === "failed" ? "Rerun failed" : "Rerun selected"
  let close!: HTMLButtonElement
  onSettled(() => close.focus({ preventScroll: true }))
  const panel = <section class="inspector rerun-panel" aria-label={title}>
    <header>
      <h2><RotateCw />{title}</h2>
      <button class="icon" ref={close} disabled={action.busy()} aria-label="Close rerun" onClick={p.close}><X /></button>
    </header>
    <Show when={draft.mode === "selected"} fallback={<p>Failed steps and their downstream steps.</p>}>
      <label class="rerun-scope">
        <input type="checkbox" checked={downstream()} disabled={action.busy()} onChange={e => {
          action.clearError()
          include(e.currentTarget.checked)
        }} />
        Include downstream steps
      </label>
      <Show when={!downstream()}>
        <p class="rerun-diagnostic"><FlaskConical /><span><strong>Isolated diagnostic.</strong> Only selected steps run, using recorded inputs.</span></p>
      </Show>
    </Show>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <Show when={request()} keyed fallback={<>
      <div class="rerun-selection">
        <strong role="status">{selected().size} selected</strong>
        <button class="link" disabled={!selected().size} onClick={() => setSelected(new Set())}>Clear</button>
      </div>
      <Show when={steps().length > 10 || search()}>
        <label class="search"><Search />
          <input type="search" aria-label="Filter steps on this page" placeholder="Step name or #" value={search()}
            onInput={e => setSearch(e.currentTarget.value)} />
        </label>
      </Show>
      <Pager count={p.count} offset={p.offset} limit={p.limit} page={p.page} />
      <div class="scroll rerun-scroll">
        <For each={filtered()} fallback={<p>{!p.nodes.length && p.count ? "Loading steps…" : "No matching steps on this page."}</p>}>{node =>
          <label class="rerun-choice" title={selectableStep(node) ? node.name : "No command was recorded for this step"}>
            <input type="checkbox" disabled={!selectableStep(node)} checked={selected().has(node.id)} onChange={() => toggle(node.id)} />
            <span>#{node.id}</span><strong>{node.name}</strong><Status value={stepStatus(node, p.run)} />
          </label>
        }</For>
      </div>
      <footer class="run-actions">
        <button onClick={p.close}>Cancel</button>
        <button class="primary" disabled={!selected().size} onClick={() => review(true)}>Preview impact<ArrowRight /></button>
      </footer>
    </>}>{value =>
      <Review request={value} busy={action.busy()} back={back}
        launch={() => action.run(() => launchRerun(value, lifetime.signal))} />
    }</Show>
  </section>
  return <Show when={p.compact} fallback={panel}>
    <StepSheet close={p.close} label={title}>{panel}</StepSheet>
  </Show>
}
