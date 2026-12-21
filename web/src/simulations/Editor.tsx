import type { JSX } from "@solidjs/web"
import { createEffect, createMemo, createSignal, createUniqueId, For, Show } from "solid-js"
import { ChevronLeft, ChevronRight, Minus, Pencil, Plus, RotateCcw, Trash2, Workflow, X } from "@lucide/solid"
import { Dialog } from "../cluster/ui"
import { duration } from "../timing"
import { defaults, faultTargets, type Draft, type FaultType, type Target, type Workload } from "../simulation.ts"
import {
  agentEdits, catalog, changeAgents, fleetIndex, interval, matching, named, page, pageSize, poolEdit, replacement,
  splitEdits, targets, timeline, windowUs, type Agent, type Catalog, type Fault, type FleetIndex,
} from "./editor.ts"
import { clock, parseUs } from "./time.ts"
import "./editor.css"

export type SectionName = "Workload" | "Fleet" | "Faults" | "Performance" | "Expectations" | "Advanced"
type Fields = { d: Draft; w: Workload; update: (patch: Partial<Draft>) => void }
type Reveal = { target?: { kind: string; target: string } }
const base = defaults()
const title = (s: string) => s[0].toUpperCase() + s.slice(1)
const factor = { decimal: true, min: 0.0001, max: 10000 }

export function revealSection(panel: HTMLElement, section: SectionName) {
  const heading = panel.querySelector<HTMLButtonElement>(`[data-section="${section}"] .se-toggle`)
  if (!heading) return
  if (heading.getAttribute("aria-expanded") === "false") heading.click()
  heading.focus({ preventScroll: true })
  heading.scrollIntoView({ block: "start" })
}

function Section(p: {
  title: SectionName; open?: boolean; active: boolean; summary?: string; reset: () => void
  action?: JSX.Element; children: JSX.Element
}) {
  const [open, toggle] = createSignal(!!p.open)
  const id = createUniqueId()
  const reset = `Reset ${p.title.toLowerCase()}`
  return <section class="se-section" data-section={p.title}>
    <div class="se-head">
      <button type="button" class="se-toggle" aria-expanded={open() ? "true" : "false"} aria-controls={id} onClick={() => toggle(!open())}>
        <ChevronRight />{p.title}
        <Show when={p.summary}><span>{p.summary}</span></Show>
      </button>
      {p.action}
      <button type="button" class="se-icon" title={reset} aria-label={reset} disabled={!p.active} onClick={p.reset}><RotateCcw /></button>
    </div>
    <div class="se-body" id={id} hidden={!open()}><Show when={open()}>{p.children}</Show></div>
  </section>
}

function Amount(p: {
  label: string; value?: number; change: (value: number) => void; clear?: () => void; placeholder?: string
  min?: number; max?: number; decimal?: boolean; disabled?: boolean; times?: boolean
}) {
  // An edit can temporarily equal the recorded capacity (e.g. 1 on the
  // way to 12). Keep that text even when the draft drops the override.
  const [text, write] = createSignal<string>()
  return <span class="se-amount">
    <input type="number" aria-label={p.label} disabled={p.disabled} value={text() ?? p.value ?? ""}
      placeholder={p.placeholder} step={p.decimal ? "any" : 1} min={p.min ?? 0} max={p.max ?? Number.MAX_SAFE_INTEGER}
      required={!p.clear} onInput={e => {
        const el = e.currentTarget
        if (!el.validity.badInput) write(el.value)
        if (!el.validity.valid) return
        if (el.value === "") p.clear?.()
        else p.change(el.valueAsNumber)
      }} onBlur={e => {
        const el = e.currentTarget
        write()
        if (!el.validity.valid) {
          const value = Math.min(+el.max, Math.max(+el.min, el.valueAsNumber))
          if (Number.isFinite(value)) {
            el.valueAsNumber = p.decimal ? value : Math.round(value)
            p.change(el.valueAsNumber)
          } else el.value = String(p.value ?? "")
        }
      }} />
    <Show when={p.times}><span aria-hidden="true">×</span></Show>
  </span>
}

function Listing(p: {
  label: string; items: string[]; edited?: string[]; header?: JSX.Element; children: (name: string) => JSX.Element
} & Reveal) {
  const [query, search] = createSignal("")
  const [offset, move] = createSignal(0)
  const [onlyEdits, toggle] = createSignal(false)
  // A measured change can be many pages away, behind an old search.
  createEffect(() => p.target, change => {
    if (!change) return
    const index = p.items.indexOf(change.target)
    if (index < 0) return
    search("")
    toggle(false)
    move(Math.floor(index / pageSize) * pageSize)
  })
  // An intermediate blank or 1 may clear an override mid-keystroke.
  // Keep the focused input on its page until the user finishes typing.
  const [held, hold] = createSignal<string[]>()
  const filtered = createMemo(() => matching(onlyEdits() ? held() ?? p.edited ?? [] : p.items, query()))
  const visible = createMemo(() => page(filtered(), offset()))
  const total = () => filtered().length
  const start = () => visible().start
  const end = () => start() + visible().items.length
  const label = () => `Filter ${p.label}`
  function jump(input: HTMLInputElement) {
    if (input.value && input.validity.valid) move((input.valueAsNumber - 1) * pageSize)
    else input.value = String(1 + start() / pageSize)
  }
  return <>
    <Show when={p.items.length > pageSize || query() || onlyEdits()}>
      <div class="se-tools">
        <input type="search" aria-label={label()} placeholder={label()} value={query()}
          onInput={e => { search(e.currentTarget.value); move(0) }}
          onKeyDown={e => { if (e.key === "Enter") e.preventDefault() }} />
        <Show when={p.edited}>
          <button type="button" class="se-edited" aria-label={`Only edited ${p.label}`} aria-pressed={onlyEdits() ? "true" : "false"}
            onClick={() => { toggle(!onlyEdits()); move(0) }}>Edited</button>
        </Show>
        <div class="se-pages">
          <span role="status" aria-atomic="true">{total() ? `${start() + 1}–${end()} of ${total()}` : "0 matches"}</span>
          <Show when={total() > pageSize}>
            <button type="button" class="se-icon" disabled={!start()} aria-label={`Previous ${p.label} page`}
              onClick={() => move(start() - pageSize)}><ChevronLeft /></button>
            <Show when={total() > 2 * pageSize}>
              <input type="number" aria-label={`Page number for ${p.label}`} title="Enter a page number"
                min={1} max={Math.ceil(total() / pageSize)} value={1 + start() / pageSize}
                onChange={e => jump(e.currentTarget)}
                onKeyDown={e => { if (e.key === "Enter") { e.preventDefault(); jump(e.currentTarget) } }} />
            </Show>
            <button type="button" class="se-icon" disabled={end() >= total()} aria-label={`Next ${p.label} page`}
              onClick={() => move(end())}><ChevronRight /></button>
          </Show>
        </div>
      </div>
    </Show>
    <Show when={total()} fallback={<p>{p.items.length ? `No matching ${p.label}.` : `No ${p.label} recorded.`}</p>}>
      {p.header}
      <div class="se-rows" onFocusIn={e => { if (onlyEdits() && e.target instanceof HTMLInputElement) hold(p.edited) }}
        onFocusOut={() => hold()}>
        <For each={visible().items}>{name => p.children(name)}</For>
      </div>
    </Show>
  </>
}

function Unavailable(p: {
  kind: string; names: string[]; detail: (name: string) => string; remove: (name: string) => void
}) {
  return <Show when={p.names.length}>
    <p class="se-warning">Unavailable {p.kind} overrides · {p.names.length}</p>
    <Listing label={`unavailable ${p.kind} overrides`} items={p.names}>{name =>
      <div class="se-row se-unavailable">
        <span>{name || "Unpooled"} · {p.detail(name)}</span>
        <button type="button" class="se-icon" aria-label={`Remove ${p.kind} override for ${name || "Unpooled"}`}
          onClick={() => p.remove(name)}><Trash2 /></button>
      </div>
    }</Listing>
  </Show>
}

function overrides<T extends { name: string }>(source: () => T[], choices: () => Catalog["pipeline"]) {
  const rows = createMemo(source)
  const byName = createMemo(() => new Map(rows().map(r => [r.name, r])))
  const split = createMemo(() => splitEdits(byName().keys(), choices()))
  return { rows, get: (name: string) => byName().get(name), missing: () => split().missing, edited: () => split().edited }
}

const summary = (count: number, missing: number) => missing ? `${missing} unavailable` : count ? `${count} edited` : ""

function WorkloadFields(p: Fields & { catalog: Catalog }) {
  const horizon = () => windowUs(p.d.duration, p.w)
  const pipelines = overrides(() => p.d.workload, () => p.catalog.pipeline)
  return <Section title="Workload" open active={!!p.d.duration || p.d.frequency !== 1 || !!pipelines.rows().length}
    summary={summary(pipelines.rows().length, pipelines.missing().length)}
    reset={() => p.update({ duration: base.duration, frequency: base.frequency, workload: [] })}>
    <label class="se-row">Duration
      <input class="se-short" value={p.d.duration} placeholder={duration(p.w.to - p.w.from).replace(" ", "")}
        title="Repeat the recorded window for a duration such as 30m or 1h15m"
        aria-invalid={horizon() > 0 ? undefined : "true"} onInput={e => p.update({ duration: e.currentTarget.value })} />
    </label>
    <Show when={!(horizon() > 0)}><p class="se-warning">Enter a duration like 30m or 1h15m.</p></Show>
    <div class="se-frequency">
      <div class="se-row">
        <span>Run volume</span>
        <Amount label="Global frequency" times {...factor} value={p.d.frequency} change={frequency => p.update({ frequency })} />
      </div>
      <input type="range" aria-label="Global frequency slider" title="Global frequency · 0.5× to 5×"
        min=".5" max="5" step=".1" value={p.d.frequency}
        aria-valuetext={`${p.d.frequency}× recorded traffic`} onInput={e => p.update({ frequency: e.currentTarget.valueAsNumber })} />
      <div class="se-row" aria-hidden="true"><span>0.5×</span>Baseline 1×<span>5×</span></div>
    </div>
    <Unavailable kind="pipeline" names={pipelines.missing()} detail={name => `${pipelines.get(name)!.frequency}×`}
      remove={name => p.update({ workload: pipelines.rows().filter(r => r.name !== name) })} />
    <Listing label="pipelines" items={p.catalog.pipeline.items} edited={pipelines.edited()}>{name => {
      const multiplier = () => pipelines.get(name)?.frequency ?? 1
      return <div class="se-row" title="Pipeline multipliers compound global frequency. Set to 0 to pause a pipeline.">
        <span class="se-pipeline"><Workflow />{name}</span>
        <span class="se-total">{+(p.d.frequency * multiplier()).toPrecision(5)}× total</span>
        <Amount label={`${name} frequency multiplier`} {...factor} times min={0} value={multiplier()}
          change={frequency => p.update({ workload: named(pipelines.rows(), { name, frequency }, frequency === 1) })} />
      </div>
    }}</Listing>
  </Section>
}

function AgentRow(p: { agent: Agent; edit?: Draft["agents"][number]; change: (patch: Partial<Draft["agents"][number]>) => void }) {
  const action = () => `${p.edit?.remove ? "Restore" : "Remove"} ${p.agent.id}`
  return <>
    <div class="se-agent" data-removed={p.edit?.remove}>
      <span title={p.agent.pool || "Unpooled"}>{p.agent.id}</span>
      <Amount label={`${p.agent.id} CPU (milli)`} value={p.edit?.cpuMillis} disabled={p.edit?.remove}
        placeholder={String(p.agent.capacity.cpuMillis || "Auto")} change={cpuMillis => p.change({ cpuMillis })}
        clear={() => p.change({ cpuMillis: undefined })} />
      <Amount label={`${p.agent.id} slots`} max={1000000} value={p.edit?.slots} disabled={p.edit?.remove}
        placeholder={String(p.agent.maxConcurrent || "Auto")} change={slots => p.change({ slots })} clear={() => p.change({ slots: undefined })} />
      <button class="se-icon" type="button" aria-label={action()} title={action()} onClick={() => p.change({ remove: !p.edit?.remove })}>
        <Show when={p.edit?.remove} fallback={<Trash2 />}><RotateCcw /></Show>
      </button>
    </div>
    <Show when={p.edit && !p.edit.remove}>
      <p class="se-row">Replacement: {replacement(p.agent.id)}
        <button type="button" class="se-icon" aria-label={`Reset replacement for ${p.agent.id}`} title="Reset replacement"
          onClick={() => p.change({ cpuMillis: undefined, slots: undefined })}><RotateCcw /></button>
      </p>
    </Show>
    <Show when={!p.edit?.remove && !(p.edit?.cpuMillis ?? p.agent.capacity.cpuMillis) && !(p.edit?.slots ?? p.agent.maxConcurrent)}>
      <p class="se-warning">Set a positive CPU or slot count for {p.agent.id}.</p>
    </Show>
  </>
}

type FleetFields = Fields & { catalog: Catalog; fleet: FleetIndex }

function PoolRow(p: FleetFields & { name: string }) {
  const label = p.name || "Unpooled"
  const size = () => p.fleet.poolSize(p.name)
  const rule = () => size().rule
  const dynamic = () => !!p.w.changes || rule()?.extraReplicas != null
  const change = (key: "replicas" | "extraReplicas" | "slots", value?: number) =>
    p.update({ fleet: poolEdit(p.d.fleet, p.name, key, value) })
  // An explicit fixed count is meaningful even if it equals the recorded
  // union. Clearing the field restores the per-snapshot sizes.
  const fixed = () => rule()?.replicas ?? (dynamic() ? 0 : size().available)
  return <>
    <div class="se-pool">
      <span data-long={label.length > 16}>{label}</span><span>{size().recorded}</span>
      <div class="se-stepper" data-changed={rule()?.replicas != null}>
        <button type="button" aria-label={`Decrease ${label} replicas`} disabled={!fixed()} onClick={() => change("replicas", fixed() - 1)}><Minus /></button>
        <Amount label={`${label} replicas`} max={10000} value={rule()?.replicas} placeholder={dynamic() ? "—" : String(size().available)}
          change={value => change("replicas", value)} clear={() => change("replicas")} />
        <button type="button" aria-label={`Increase ${label} replicas`} disabled={!size().available || fixed() >= 10000}
          onClick={() => change("replicas", fixed() + 1)}><Plus /></button>
      </div>
      <Amount label={`${label} slots per agent`} max={1000000} min={1} value={rule()?.slots} placeholder="Auto"
        change={value => change("slots", value)} clear={() => change("slots")} />
    </div>
    <Show when={dynamic()}>
      <label class="se-row se-extra">
        {rule()?.extraReplicas == null ? "Or add per snapshot" : `+${rule()!.extraReplicas} per snapshot`}
        <Amount label={`${label} extra replicas per snapshot`} max={10000} value={rule()?.extraReplicas} placeholder="—"
          change={value => change("extraReplicas", value)} clear={() => change("extraReplicas")} />
      </label>
    </Show>
    <Show when={!size().available && rule()}>
      <p class="se-warning">No agents left in {label}. Restore an agent to apply pool settings.</p>
    </Show>
  </>
}

function Fleet(p: FleetFields & Reveal) {
  const [expanded, expand] = createSignal(false)
  const changes = () => p.d.fleet.length + p.d.agents.length
  const pools = createMemo(() => splitEdits(p.fleet.pools.keys(), p.catalog.members))
  const agents = createMemo(() => splitEdits(p.fleet.agents.keys(), p.catalog.agents))
  const change = (agents: Draft["agents"]) => p.update(changeAgents(p.d, p.catalog, agents))
  return <Section title="Fleet" open active={!!changes()} summary={summary(changes(), pools().missing.length + agents().missing.length)}
    reset={() => p.update({ ...changeAgents(p.d, p.catalog, []), fleet: [] })}>
    <Unavailable kind="pool" names={pools().missing} detail={name => {
      const r = p.fleet.pools.get(name)!
      return [r.replicas != null && `${r.replicas} replicas`, r.extraReplicas != null && `+${r.extraReplicas} per snapshot`,
        r.slots != null && `${r.slots} slots`].filter(Boolean).join(" · ") || "Recorded"
    }} remove={name => p.update({ fleet: p.d.fleet.filter(r => r.name !== name) })} />
    <Unavailable kind="agent" names={agents().missing} detail={id => {
      const r = p.fleet.agents.get(id)!
      return r.remove ? "Remove" : `Replace · ${r.cpuMillis ?? "Auto"} CPU (m) · ${r.slots ?? "Auto"} slots`
    }} remove={id => change(p.d.agents.filter(a => a.id !== id))} />
    <Show when={p.catalog.ids.length} fallback={<p>No agents recorded in this window.</p>}>
      <Show when={p.w.changes}>
        <p>Seen counts distinct agents across the window. They may have been online at different times. Set a fixed size or add replicas per snapshot where the pool has agents.</p>
      </Show>
      <Show when={p.fleet.omitClones}><p class="se-warning">Reduce pool sizes to preview clone targets. This draft projects over 250,000 clones.</p></Show>
      <Listing label="pools" items={p.catalog.pools} edited={pools().edited} target={p.target}
        header={<div class="se-pool se-labels"><span>Pool</span><span>Seen</span><span>{p.w.changes ? "Fixed size" : "Replicas"}</span><span>Slots</span></div>}>
        {name => <PoolRow {...p} name={name} />}
      </Listing>
      <p>Blank keeps recorded settings. Pool slots apply to each agent after individual changes.</p>
      <details class="se-agents" open={expanded()} onToggle={e => expand(e.currentTarget.open)}>
        <summary><ChevronRight />Individual agents<span>{p.catalog.ids.length} seen</span></summary>
        <Show when={expanded()}>
          <Listing label="agents" items={p.catalog.ids} edited={agents().edited}
            header={<div class="se-agent se-labels"><span>Agent</span><span>CPU (m)</span><span>Slots</span></div>}>
            {id => <AgentRow agent={p.catalog.agents.get(id)!} edit={p.fleet.agents.get(id)}
              change={patch => change(agentEdits(p.d.agents, p.catalog.agents.get(id)!, patch))} />}
          </Listing>
          <p>Editing capacity replaces the agent. 0 CPU uses 1 core per slot; 0 slots uses CPU only.</p>
        </Show>
      </details>
    </Show>
  </Section>
}

const hints: Record<FaultType, string> = {
  drain: "Stop new work and let running attempts finish.",
  disconnect: "Allow 15s for running work and 30s to reconcile results.",
  crash: "Interrupt running attempts immediately.",
  failure: "Fail matching attempts when they start. Retry policies apply.",
  timeout: "Time out matching attempts without retrying them.",
  latency: "Multiply step duration or just the time spent on storage transfers.",
  outage: "Pause grants and commits, or disconnect all agents for a network outage.",
  burst: "Scale arrivals on this pipeline during the fault.",
}
const kinds = Object.keys(faultTargets) as FaultType[]
const probability = (type: FaultType) => type === "failure" || type === "timeout"
const multiplier = (type: FaultType) => type === "burst" || type === "latency"
const subject = (f: Fault) => f.scope === "storage" ? "All transfers" : f.target
const faultName = (f: Fault) => `${title(f.type)} · ${subject(f)}`
const timing = (f: Fault) => `${f.at} ${parseUs(f.duration) ? `for ${f.duration}` : "to end"}`
const effect = (f: Fault) => probability(f.type) ? ` · ${+(f.value * 100).toPrecision(5)}%` : multiplier(f.type) ? ` · ${f.value}×` : ""

function FaultTarget(p: {
  scope: Target; choices: ReturnType<typeof targets>[Target]; selected: string; change: (id: string) => void
}) {
  const name = title(p.scope)
  const missing = () => !p.choices.has(p.selected)
  const selected = () => `${p.selected || "None"}${missing() ? " · unavailable" : ""}`
  return <Show when={p.choices.items.length > pageSize} fallback={
    <label>{name}
      <select aria-label={name} title={selected()} value={p.selected} disabled={!p.choices.items.length}
        onChange={e => p.change(e.currentTarget.value)}>
        <Show when={missing()}><option disabled value={p.selected}>{selected()}</option></Show>
        <For each={p.choices.items}>{id => <option value={id}>{p.scope === "storage" ? "All transfers" : id}</option>}</For>
      </select>
      <Show when={p.selected.length > 24}><span class="se-selected">{selected()}</span></Show>
    </label>
  }>
    <div class="se-targets" role="group" aria-label={name}>
      <div class="se-selected">{name} · {selected()}</div>
      <Listing label={`${p.scope} targets`} items={p.choices.items}>{id =>
        <label class="se-option">
          <input type="radio" name="fault-target" checked={id === p.selected} onChange={() => p.change(id)} />
          {id}
        </label>
      }</Listing>
    </div>
  </Show>
}

function FaultDialog(p: {
  initial?: Fault; choices: ReturnType<typeof targets>; horizon: number; cancel: () => void; save: (fault: Fault) => void
}) {
  const name = p.initial ? "Edit fault" : "Add fault"
  function fields(type: FaultType, prev?: Fault) {
    const scopes: readonly Target[] = faultTargets[type]
    const keep = prev && scopes.includes(prev.scope) && p.choices[prev.scope].has(prev.target)
    const scope = keep ? prev.scope : scopes.find(s => p.choices[s].items.length) ?? scopes[0]
    const chance = prev && probability(prev.type) ? prev.value : .1
    const value = probability(type) ? chance : multiplier(type) ? 2 : 1
    return { type, scope, target: keep ? prev.target : p.choices[scope].items[0] ?? "", value }
  }
  const [fault, set] = createSignal<Fault>(p.initial ?? {
    at: "0s", duration: "", ...fields(p.choices.agent.items.length ? "disconnect" : "outage"),
  })
  const patch = (change: Partial<Fault>) => set(prev => ({ ...prev, ...change }))
  const scopes = (): readonly Target[] => faultTargets[fault().type]
  const missing = () => !p.choices[fault().scope].has(fault().target)
  const error = () => missing() ? "Select an available target." : interval(fault(), p.horizon).error
  return <Dialog class="se-dialog" label={name} close={p.cancel}>
    <form onSubmit={e => {
      e.preventDefault()
      e.stopPropagation()
      if (!error()) p.save(fault())
    }}>
      <div class="se-dialog-head"><strong>{name}</strong>
        <button type="button" class="se-icon" aria-label="Close" onClick={p.cancel}><X /></button>
      </div>
      <label>Fault type
        <select aria-label="Fault type" value={fault().type} onChange={e => patch(fields(e.currentTarget.value as FaultType, fault()))}>
          <For each={kinds}>{type =>
            <option value={type} disabled={!faultTargets[type].some(scope => p.choices[scope].items.length)}>{title(type)}</option>
          }</For>
        </select>
      </label>
      <p>{hints[fault().type]}</p>
      <div class="se-pair">
        <Show when={scopes().length > 1}>
          <label>Target type
            <select aria-label="Target type" value={fault().scope} onChange={e => {
              const scope = e.currentTarget.value as Target
              patch({ scope, target: p.choices[scope].items[0] ?? "" })
            }}>
              <For each={scopes()}>{s => <option value={s} disabled={!p.choices[s].items.length}>{title(s)}</option>}</For>
            </select>
          </label>
        </Show>
        <Show when={fault().scope} keyed>{scope =>
          <FaultTarget scope={scope} choices={p.choices[scope]} selected={fault().target} change={target => patch({ target })} />
        }</Show>
        <Show when={probability(fault().type)}>
          <label>Probability (0–1)
            <Amount label="Probability (0–1)" decimal max={1} value={fault().value} change={value => patch({ value })} />
          </label>
        </Show>
        <Show when={multiplier(fault().type)}>
          <label>Multiplier
            <Amount label="Multiplier" times {...factor} value={fault().value} change={value => patch({ value })} />
          </label>
        </Show>
      </div>
      <div class="se-pair">
        <label>Start at<input required value={fault().at} placeholder="3m" onInput={e => patch({ at: e.currentTarget.value })} /></label>
        <label>Duration<input value={fault().duration} placeholder="Until end" onInput={e => patch({ duration: e.currentTarget.value })} /></label>
      </div>
      <Show when={error()} fallback={<p>Times are relative to the start, e.g. 30s or 3m.</p>}>
        <p role="alert" class="se-warning">{error()}</p>
      </Show>
      <div class="se-actions">
        <button type="button" onClick={p.cancel}>Cancel</button>
        <button type="submit" disabled={!!error()}>{p.initial ? "Save changes" : "Add fault"}</button>
      </div>
    </form>
  </Dialog>
}

function Faults(p: FleetFields) {
  const [editing, edit] = createSignal<number>()
  const choices = createMemo(() => targets(p.catalog, p.fleet))
  const faults = createMemo(() => p.d.faults)
  const horizon = createMemo(() => windowUs(p.d.duration, p.w))
  const chart = createMemo(() => timeline(faults(), horizon()))
  function issue(f: Fault) {
    if (!choices()[f.scope].has(f.target)) return "Target unavailable. Edit or remove this fault."
    return interval(f, horizon()).error
  }
  const count = () => faults().length
  return <>
    <Section title="Faults" open active={!!count()} reset={() => p.update({ faults: [] })}
      summary={count() ? `${count()}${faults().some(issue) ? " · check" : ""}` : ""}
      action={<button type="button" class="se-add" disabled={count() >= 256} onClick={() => edit(count())}><Plus />Add fault</button>}>
      <Show when={chart().lanes}>
        <div class="se-timeline" role="group" aria-label="Fault timeline">
          <div class="se-chart" style={{ height: `${chart().lanes * 20}px` }}>
            <For each={chart().marks}>{m => {
              const f = faults()[m.index]
              const name = `Edit ${faultName(f)} · ${timing(f)}`
              return <button type="button" title={name} aria-label={name} onClick={() => edit(m.index)}
                style={{ left: `min(${100 * m.start / horizon()}%, 100% - 4px)`, width: `${100 * (m.end - m.start) / horizon()}%`, top: `${m.lane * 20}px` }} />
            }}</For>
          </div>
          <div class="se-axis"><span>00:00</span><span>{clock(horizon() / 2)}</span><span>{clock(horizon())}</span></div>
        </div>
      </Show>
      <For each={faults()} keyed={false} fallback={<p>No faults scheduled.</p>}>{(f, i) =>
        <div class="se-fault">
          <button type="button" class="se-edit" onClick={() => edit(i)} title={`Edit ${faultName(f())}`} aria-label={`Edit ${faultName(f())}`}>
            <span>{faultName(f())}{effect(f())}</span><span>{timing(f())}</span><Pencil />
          </button>
          <button type="button" class="se-icon" title={`Remove ${faultName(f())}`} aria-label={`Remove ${faultName(f())}`}
            onClick={() => p.update({ faults: faults().filter((_, j) => i !== j) })}><Trash2 /></button>
          <Show when={issue(f())}>{text => <p class="se-warning">{text()}</p>}</Show>
        </div>
      }</For>
    </Section>
    <Show when={editing() != null}>
      <FaultDialog initial={faults()[editing()!]} choices={choices()} horizon={horizon()} cancel={() => edit()}
        save={fault => {
          const next = faults().slice()
          next[editing()!] = fault
          p.update({ faults: next })
          edit()
        }} />
    </Show>
  </>
}

function Performance(p: Fields & Reveal & { catalog: Catalog }) {
  const steps = overrides(() => p.d.steps, () => p.catalog.step)
  const edited = () => steps.rows().length + Number(p.d.transferSpeed !== 1)
  return <Section title="Performance" active={!!edited()} summary={summary(edited(), steps.missing().length)}
    reset={() => p.update({ steps: [], transferSpeed: base.transferSpeed })}>
    <p>0.5× halves a step’s duration. 2× transfer speed halves time spent transferring data.</p>
    <Unavailable kind="step" names={steps.missing()} detail={name => `${steps.get(name)!.multiplier}×`}
      remove={name => p.update({ steps: steps.rows().filter(r => r.name !== name) })} />
    <Listing label="steps" items={p.catalog.step.items} edited={steps.edited()} target={p.target}>{name =>
      <label class="se-row">{name} duration
        <Amount label={`${name} duration`} times {...factor} value={steps.get(name)?.multiplier ?? 1}
          change={multiplier => p.update({ steps: named(steps.rows(), { name, multiplier }, multiplier === 1) })} />
      </label>
    }</Listing>
    <label class="se-row">Transfer speed
      <Amount label="Transfer speed" times {...factor} value={p.d.transferSpeed} change={transferSpeed => p.update({ transferSpeed })} />
    </label>
  </Section>
}

const times = [["p95Duration", "P95 duration", "<1m"], ["recoveryTime", "Recovery time", "5m"]] as const
const limits = [
  ["maxBacklog", "Max backlog"], ["maxUnfinished", "Max unfinished"], ["failedRuns", "Max failed runs"],
  ["indeterminateRuns", "Max indeterminate"], ["minThroughput", "Min runs / hour"],
] as const

function Expectations(p: Fields) {
  const count = () => Object.values(p.d.expectations).filter(v => v != null && v !== "").length
  function set(key: keyof Draft["expectations"], value?: string | number) {
    const expectations = { ...p.d.expectations, [key]: value }
    if (value == null || value === "") delete expectations[key]
    p.update({ expectations })
  }
  return <Section title="Expectations" active={!!count()} summary={count() ? `${count()} set` : ""}
    reset={() => p.update({ expectations: {} })}>
    <p>Leave blank to skip a check. Times are upper limits unless you specify a comparison.</p>
    <For each={times}>{([key, name, example]) => <label class="se-row">{name}
      <input class="se-short" placeholder={example} value={p.d.expectations[key] ?? ""} onInput={e => set(key, e.currentTarget.value)} />
    </label>}</For>
    <For each={limits}>{([key, name]) => <label class="se-row">{name}
      <Amount label={name} value={p.d.expectations[key]} placeholder="—" decimal={key === "minThroughput"}
        change={value => set(key, value)} clear={() => set(key)} />
    </label>}</For>
  </Section>
}

function Advanced(p: Fields) {
  const active = () => !!p.d.sweep || p.d.nMinusOne || p.d.sensitivity || p.d.iterations !== 1 || p.d.seed !== base.seed
  return <Section title="Advanced" active={active()} summary={p.d.iterations > 1 ? `${p.d.iterations} trials` : ""}
    reset={() => p.update({ sweep: "", nMinusOne: false, sensitivity: false, iterations: base.iterations, seed: base.seed })}>
    <label class="se-stack">Frequency sweep
      <input value={p.d.sweep} placeholder="1, 1.5, 2, 3" onInput={e => p.update({ sweep: e.currentTarget.value })} />
    </label>
    <p>Up to 24 global multipliers, separated by commas.</p>
    <label class="se-check">
      <input type="checkbox" checked={p.d.sensitivity} onChange={e => p.update({ sensitivity: e.currentTarget.checked })} />
      Sensitivity · faster steps and larger pools
    </label>
    <label class="se-check">
      <input type="checkbox" checked={p.d.nMinusOne} onChange={e => p.update({ nMinusOne: e.currentTarget.checked })} />
      N−1 · lose one agent at a time
    </label>
    <label class="se-row">Iterations
      <Amount label="Iterations" min={1} max={100} value={p.d.iterations} change={iterations => p.update({ iterations })} />
    </label>
    <label class="se-row">Seed
      <Amount label="Seed" min={Number.MIN_SAFE_INTEGER} value={p.d.seed} change={seed => p.update({ seed })} />
    </label>
  </Section>
}

export function Editor(p: { draft: Draft; workload: Workload; change: (draft: Draft) => void } & Reveal) {
  const source = createMemo(() => catalog(p.workload))
  const agents = createMemo(() => p.draft.agents)
  const pools = createMemo(() => p.draft.fleet)
  const fleet = createMemo(() => fleetIndex(source(), { agents: agents(), fleet: pools() }))
  const update = (patch: Partial<Draft>) => p.change({ ...p.draft, ...patch })
  return <div class="se-editor">
    <label class="se-name">
      <input aria-label="Scenario name" value={p.draft.name} placeholder="Scenario name" maxlength={100}
        onInput={e => update({ name: e.currentTarget.value })} />
      <Pencil />
    </label>
    <WorkloadFields catalog={source()} d={p.draft} w={p.workload} update={update} />
    <Fleet catalog={source()} fleet={fleet()} d={p.draft} w={p.workload} update={update} target={p.target?.kind === "pool" ? p.target : undefined} />
    <Faults catalog={source()} fleet={fleet()} d={p.draft} w={p.workload} update={update} />
    <Performance catalog={source()} d={p.draft} w={p.workload} update={update} target={p.target?.kind === "step" ? p.target : undefined} />
    <Expectations d={p.draft} w={p.workload} update={update} />
    <Advanced d={p.draft} w={p.workload} update={update} />
  </div>
}
