import { createMemo, createSignal, For, Match, onCleanup, onSettled, Show, Switch } from "solid-js"
import type { JSX } from "@solidjs/web"
import {
  BookOpen, ChartNoAxesCombined, ChevronRight, CircleStop, Clock3, Download, FileJson2, FlaskConical, Gauge, History,
  Info, PanelLeftClose, PanelLeftOpen, Play, Plus, RotateCcw, Save, ShieldCheck, Server, SlidersHorizontal, Workflow, X,
} from "@lucide/solid"
import { Inspector } from "../cluster/Inspector"
import { Badge } from "../cluster/ui"
import { ownsKeyboard } from "../keyboard"
import { HeaderActions } from "../PageHeader"
import { duration } from "../timing"
import "../inspector.css"
import "../cluster.css"
import { Editor, revealSection, type SectionName } from "./Editor"
import { Playback } from "./Playback"
import { Bottlenecks, Recommendation, Resilience, WhatIf } from "./Analysis"
import type { Comparison } from "./analysis"
import { measures } from "./comparison"
import { ComparisonTable, Highlights, Investigation, type Focus } from "./Overview"
import { download, Library, Templates, type Modal } from "./Library"
import { defaultWidth, Splitter } from "./Splitter"
import { apply, scope, summarize, type Study, type Template, type Engine, type Run, type History as Entry } from "./study"
import { scenario, type Workload } from "../simulation"
import { library } from "./storage"
import "./workspace.css"

const tabs = [
  ["Overview", ChartNoAxesCombined], ["Bottlenecks", Gauge], ["What-if", FlaskConical], ["Resilience", ShieldCheck],
] as const

function Start(p: { window?: string; workload: Workload; items: Template[]; load: (s: Study) => void; edit: () => void; pending: boolean; mobile: boolean; error: string }) {
  const w = p.workload
  const stats = [
    ["Recorded runs", w.runs, Workflow], ["Steps", w.steps, SlidersHorizontal],
    ["Pipelines", w.pipelines.length, ChartNoAxesCombined], ["Agents seen", w.agents.length, Server],
  ] as const
  return <div class="sw-body sw-start">
    <div>
      <h2>Replay run history</h2>
      <p>Test capacity, traffic and failures in virtual time without running pipeline code.</p>
      <Show when={p.window}><div class="sw-window">{p.window}</div></Show>
    </div>
    <dl class="sw-stats"><For each={stats}>{([label, total, Icon]) =>
      <div><dt><Icon />{label}</dt><dd>{total.toLocaleString()}</dd></div>
    }</For></dl>
    <Show when={p.mobile}>
      <div class="run-actions">
        <button class="primary" onClick={p.edit}><SlidersHorizontal />Edit scenario</button>
      </div>
    </Show>
    <Show when={p.pending || p.error}><p role="status">{p.pending ? "Running simulation…" : p.error}</p></Show>
    <div class="sw-templates">
      <h3>Scenario presets</h3>
      <p>Choose a preset, adjust the settings, then select Run simulation.</p>
      <Templates items={p.items} load={p.load} disabled={p.pending} />
    </div>
    <Show when={w.warnings.length || w.rejected}>
      <div class="sw-section">
        <h3><Info />About this workload</h3>
        <Show when={w.rejected}><p>{w.rejected} submissions were rejected in this window.</p></Show>
        <For each={w.warnings}>{text => <p>{text}</p>}</For>
      </div>
    </Show>
  </div>
}

type Props = {
  initial: Study; templates: Template[]; describe: (source: string) => Workload
  restore?: Study; onChange?: (study: Study) => void
  engine: Engine; heading: JSX.Element; user?: string; window?: string
  capture: string
}

export function Workspace(p: Props) {
  const [study, edit] = createSignal(p.initial)
  const [result, record] = createSignal<Run>()
  const [past, remember] = createSignal<Entry[]>([])
  const [reference, compare] = createSignal(0)
  const options = createMemo(() => past().filter(row =>
    row.source === result()?.source && row.durationUs === result()?.report.durationUs))
  const previous = createMemo(() => options().find(row => row.id === reference()))
  const storage = library(p.user)
  const [saved, save] = createSignal(storage.load())
  const [undo, backup] = createSignal<Study | undefined>(p.restore)
  const [target, locate] = createSignal<Comparison>()
  const [pending, busy] = createSignal(false)
  const [error, fail] = createSignal("")
  const [note, notify] = createSignal("")
  const [tab, view] = createSignal("Overview")
  const [modal, show] = createSignal<Modal>()
  const [focus, open] = createSignal<Focus>()
  const [preferredWidth, resize] = createSignal(defaultWidth)
  const [maxWidth, limitWidth] = createSignal(540)
  const width = () => Math.min(preferredWidth(), maxWidth())
  const [collapsed, hide] = createSignal(false)
  const [mobile, compact] = createSignal(false)
  const [editing, toggle] = createSignal(false)
  const source = createMemo(() => study().source)
  const workload = createMemo(() => p.describe(source()))
  const executed = createMemo(() => JSON.stringify(result()?.draft))
  const dirty = createMemo(() => {
    const run = result()
    if (!run || run.source !== study().source) return true
    return run.draft !== study().draft && JSON.stringify(study().draft) !== executed()
  })
  const expanded = () => mobile() ? editing() : !collapsed()
  const engine = p.engine
  let root!: HTMLDivElement, results!: HTMLDivElement, panel!: HTMLDivElement

  function close() { open() }
  function configure(section?: SectionName) {
    close()
    hide(false)
    toggle(true)
    if (section) onSettled(() => revealSection(panel, section))
  }
  function hideEditor() {
    if (mobile()) toggle(false)
    else hide(true)
  }
  function change(s: Study) {
    locate()
    edit(s)
    p.onChange?.(s)
    fail("")
    notify("")
  }
  function load(s: Study, section?: SectionName) {
    if (pending()) return
    show()
    backup(study())
    change(s)
    configure(section)
    panel.scrollTop = 0
  }
  function tryChange(experiment: Comparison) {
    const item = result()
    if (!item || pending()) return
    try {
      load(apply(item, experiment, p.describe(item.source)),
        experiment.kind === "pool" ? "Fleet" : experiment.kind === "step" ? "Performance" : "Workload")
      locate(experiment)
    } catch (e) {
      configure("Performance")
      fail(String(e))
      return
    }
    notify(`Based on #${item.id} · ${experiment.kind === "pool" ? `One more ${experiment.target === "gpu" ? "GPU" : experiment.target || "unpooled"} agent` :
      experiment.kind === "step" ? `${experiment.target} duration reduced by 20%` : `${experiment.target}× traffic`}. Run to compare.`)
  }
  function cancel() {
    engine.stop()
    busy(false)
    notify("Simulation canceled.")
  }
  function valid() {
    const invalid = panel.querySelector<HTMLInputElement>(":invalid")
    if (!invalid) return true
    const section = invalid.closest<HTMLElement>("[data-section]")?.dataset.section
    if (section) revealSection(panel, section as SectionName)
    invalid.closest("details")?.setAttribute("open", "")
    invalid.reportValidity()
    return false
  }
  function run() {
    if (pending() || !valid()) return
    const input = study()
    fail("")
    notify("")
    busy(true)
    try {
      engine.run(input, reply => {
        busy(false)
        if ("error" in reply) { fail(reply.error); configure(); return }
        const last = result()
        if (last) remember(items => [summarize(last), ...items.slice(0, 7)])
        compare(last?.id || 0)
        close()
        show()
        record({ ...input, report: reply.report, id: (last?.id || 0) + 1 })
        backup()
        view("Overview")
        toggle(false)
        results.scrollTop = 0
      })
    } catch (e) {
      cancel()
      notify("")
      fail(String(e))
    }
  }

  function store(items: Study[], message: string) {
    save(items)
    notify(storage.save(items) ? message : `${message} Storage unavailable; changes last until reload.`)
  }
  function keep() {
    if (!valid()) return
    const { source, draft } = study()
    const name = draft.name.trim()
    if (!name) {
      panel.querySelector<HTMLInputElement>("input")?.focus()
      return fail("Name your scenario before saving.")
    }
    const rest = saved().filter(s => s.draft.name !== name)
    const entry = { source, draft: { ...draft, name } }
    change(entry)
    store([entry, ...rest], `Saved “${name}”.`)
  }
  function exportDraft() {
    if (!valid()) return
    try { download(scenario(study().draft, workload()), "scenario.json") } catch (e) { fail(String(e)) }
  }
  onSettled(() => {
    const resize = () => {
      const available = root.clientWidth
      const next = available < 820
      if (!next) limitWidth(Math.min(540, available - 380))
      if (next !== mobile()) {
        // Hiding a modal's parent would leave the rest of the page inert.
        const dialog = !!panel.querySelector("dialog[open]")
        if (dialog) hide(false)
        compact(next)
        toggle(dialog)
      }
    }
    const observer = new ResizeObserver(resize)
    observer.observe(root)
    resize()
    const key = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !ownsKeyboard(e)) {
        if (focus()) close()
        else if (mobile()) toggle(false)
      }
    }
    window.addEventListener("keydown", key)
    return () => {
      observer.disconnect()
      window.removeEventListener("keydown", key)
    }
  })
  onCleanup(engine.stop)

  function Results(props: { item: Run }) {
    const item = props.item
    const data = p.describe(item.source)
    const { draft, report } = item
    const analysis = {
      report, draft, configure, tryChange,
      inspect: (kind: "agent" | "step", name: string) => open({ kind, name }),
    }
    const context = {
      run: item, open, get focus() { return focus() }, get previous() { return previous() },
    }
    return <>
      <div class="sw-heading">
        <div>
          <div class="sw-name">
            <h2>{draft.name || "Untitled scenario"}</h2>
            <button class="icon" title="Simulated configuration" aria-label="Simulated configuration" onClick={() => show("details")}><FileJson2 /></button>
          </div>
          <div class="sw-meta">
            <span title={scope(data)}><Workflow />{scope(data)}</span>
            <span><Clock3 />{duration(report.durationUs)}</span>
            <span>{draft.frequency}× traffic</span><span>{report.candidate.agents?.length || 0} {report.candidate.agents?.length === 1 ? "agent" : "agents"}</span>
            <span>Seed {report.seed}</span>
          </div>
        </div>
        <div class="sw-result-tools">
          <Show when={dirty()}><Badge tone="amber">Changes not simulated</Badge></Show>
          <button class="launch-link" onClick={() => show("history")} title="Simulation history" aria-label="Simulation history"><History />#{item.id}</button>
        </div>
      </div>
      <nav class="sw-tabs" aria-label="Simulation results">
        <For each={tabs}>{([name, Icon]) =>
          <button aria-current={tab() === name ? "page" : undefined} onClick={() => { close(); view(name) }}>
            <Icon />{name}
          </button>
        }</For>
      </nav>
      <Switch>
        <Match when={tab() === "Overview"}>
          <div class="sw-reference">
            <Show when={options().length} fallback={<span>Candidate vs. baseline</span>}>
              <label>Candidate vs.
                <select aria-label="Compare candidate with" value={previous()?.id || 0} onChange={e => compare(Number(e.currentTarget.value))}>
                  <option value="0">Baseline</option>
                  <For each={options()}>{entry => <option value={entry.id}>#{entry.id} · {entry.draft.name || "Untitled scenario"}</option>}</For>
                </select>
              </label>
            </Show>
            <button onClick={() => view("Resilience")}><ShieldCheck />
              {Object.values(draft.expectations).some(v => v != null && v !== "") ?
                report.violations?.length ? "Expectations missed" : "Expectations met" : "Resilience"}
              <ChevronRight />
            </button>
          </div>
          <Highlights {...context} />
          <Playback {...analysis} />
          <Recommendation {...analysis} />
          <ComparisonTable {...context} workload={data} />
        </Match>
        <Match when={tab() === "Bottlenecks"}><Bottlenecks {...analysis} /></Match>
        <Match when={tab() === "What-if"}><WhatIf {...analysis} /></Match>
        <Match when={tab() === "Resilience"}><Resilience {...analysis} /></Match>
      </Switch>
    </>
  }

  return <div class="sw-shell" ref={root}>
    <HeaderActions>
      <button class="primary header-action" aria-label="New scenario" title="New scenario" aria-haspopup="dialog" disabled={pending()} onClick={() => show("new")}>
        <Plus /><span>New scenario</span>
      </button>
    </HeaderActions>
    <header class="sw-top">
      {p.heading}
      <button class="sw-saved" aria-label="Saved scenarios" aria-haspopup="dialog" title="Saved scenarios" disabled={pending()} onClick={() => show("saved")}><BookOpen /><span>Saved scenarios</span></button>
    </header>
    <div class="cx-main" data-inspecting={focus() ? "" : undefined}>
      <aside class="sw-panel" aria-label="Scenario" hidden={!expanded()} style={{ width: `${width()}px` }}>
        <div class="sw-panel-head">
          <SlidersHorizontal /><h2>Scenario</h2>
          <select aria-label="Load scenario preset" disabled={pending()} onChange={e => {
            const menu = e.currentTarget
            const preset = p.templates[Number(menu.value)]
            menu.value = ""
            if (preset) load(preset.study)
          }}>
            <option value="" selected disabled>Presets</option>
            <For each={p.templates}>{(item, i) => <option value={i()}>{item.name}</option>}</For>
          </select>
          <button class="icon" title="Export scenario JSON" aria-label="Export scenario JSON" onClick={exportDraft}><Download /></button>
          <button class="icon" title="Hide scenario" aria-label="Hide scenario" onClick={hideEditor}><PanelLeftClose /></button>
        </div>
        <div class="sw-source">
          <span title={scope(workload())}>{scope(workload())}</span>
          · {workload().runs.toLocaleString()} {workload().runs === 1 ? "run" : "runs"} / {duration(workload().to - workload().from)}
        </div>
        <div class="scroll sw-form" ref={panel} inert={pending()}>
          <Show when={workload()} keyed>{data =>
            <Editor workload={data} draft={study().draft} target={target()} change={draft => change({ source: source(), draft })} />
          }</Show>
        </div>
        <footer>
          <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
          <Show when={note()}><div class="sw-note" role="status">{note()}<button class="icon" aria-label="Dismiss" onClick={() => notify("")}><X /></button></div></Show>
          <Show when={!pending() && (undo() || result() && dirty())}>
            <div class="sw-revert">
              <Show when={undo()}>{last => <button onClick={() => { change(last()); backup() }}>
                <RotateCcw />{last() === p.restore ? "Restore previous draft" : "Undo load"}
              </button>}</Show>
              <Show when={result() && dirty()}><button onClick={() => { const r = result()!; load({ source: r.source, draft: r.draft }) }}>Revert to #{result()?.id}</button></Show>
            </div>
          </Show>
          <div class="run-actions">
            <button class="launch-link" disabled={pending()} onClick={keep}><Save />
              {saved().some(s => s.draft.name === study().draft.name.trim()) ? "Update" : "Save"}</button>
            <Show when={pending()} fallback={<button class="primary" onClick={run}><Play />Run simulation</button>}>
              <button class="launch-link" onClick={cancel}><CircleStop />Cancel simulation</button>
            </Show>
          </div>
        </footer>
      </aside>
      <Show when={expanded() && !mobile()}><Splitter width={width()} max={maxWidth()} resize={resize} /></Show>
      <div class="sw-work" hidden={mobile() && editing()}>
        <Show when={!expanded() && (!mobile() || result())}><button class="sw-expand" onClick={() => configure()}><PanelLeftOpen />Edit scenario</button></Show>
        <div ref={results} class="sw-results scroll">
          <Show when={result()} keyed fallback={
            <Start window={p.window} workload={workload()} items={p.templates} load={load} mobile={mobile()} edit={() => configure()} pending={pending()} error={error()} />}>
            {item => <div class="sw-body"><Results item={item} /></div>}
          </Show>
        </div>
      </div>
      <Show when={result()} keyed>{item => {
        const title = () => { const f = focus(); return f?.kind === "metric" ? measures[f.name] : f?.name || "" }
        return <Inspector widthKey="nebula.simulationInspectorWidth" open={focus() ? focus()!.kind + title() : ""} title={title()} close={close} agent={focus()?.kind === "agent"}>
          <Show when={focus()} keyed>{selection =>
            <Investigation run={item} previous={previous()} item={selection} open={open} tryChange={tryChange} />
          }</Show>
        </Inspector>
      }}</Show>
    </div>
    <Show when={modal()} keyed>{kind =>
      <Library kind={kind} capture={p.capture} templates={p.templates} describe={p.describe} current={result() || study()} saved={saved()} history={result() ? [summarize(result()!), ...past()] : []}
        close={() => show()} load={load} remove={s => store(saved().filter(row => row !== s), "Draft deleted.")} />
    }</Show>
  </div>
}
