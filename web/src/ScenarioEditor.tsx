import type { JSX } from "@solidjs/web"
import { createMemo, createSignal, createUniqueId, For, onCleanup, onSettled, Show, createStore, reconcile, snapshot, type StoreSetter } from "solid-js"
import { Activity, ArrowLeft, ChevronRight, Cpu, FlaskConical, Play, Plus, RotateCcw, Save, Settings2, SlidersHorizontal, Trash2, X } from "@lucide/solid"
import { post } from "./catalog"
import { duration } from "./model"
import { defaults, faultTargets, scenario, type Draft, type FaultType, type SimulationReport, type Target, type Workload } from "./simulation"

const factor = { min: 0.0001, max: 10000, step: "any" }
const title = (s: string) => s[0].toUpperCase() + s.slice(1)
const optional = (input: HTMLInputElement) => input.value ? input.valueAsNumber : undefined

// Small lists work well as native selects. Filter long catalogs before creating
// option nodes, so adding a rule doesn't render thousands of steps or agents.
function Choice(p: { label: string; value: string; options: readonly string[]; change: (s: string) => void }) {
  const id = createUniqueId()
  const matches = createMemo(() => {
    if (p.options.length <= 100) return []
    const term = p.value.toLowerCase()
    const out: string[] = []
    for (const option of p.options) {
      if (option.toLowerCase().includes(term)) out.push(option)
      if (out.length === 60) break
    }
    return out
  })
  return <label>{p.label}
    <Show when={p.options.length > 100} fallback={
      <select value={p.value} onChange={e => p.change(e.currentTarget.value)}>
        <Show when={!p.options.includes(p.value)}><option value={p.value}>{p.value || "None"} · unavailable</option></Show>
        <For each={p.options}>{name => <option value={name}>{name || "Unpooled"}</option>}</For>
      </select>
    }>
      <input required list={id} value={p.value} onInput={e => p.change(e.currentTarget.value)} />
      <datalist id={id}><For each={matches()}>{name => <option value={name} />}</For></datalist>
    </Show>
  </label>
}

function Section(p: { title: string; icon: JSX.Element; description: string; hint: string; count: number; children: JSX.Element }) {
  return <details class="sim-section" open={!!p.count}>
    <summary>
      {p.icon}<strong>{p.title}</strong>
      <span class="hint">{p.description}</span>
      <Show when={p.count}><small>{p.count} active</small></Show>
      <ChevronRight />
    </summary>
    <p>{p.hint}</p>
    {p.children}
  </details>
}

function Rule(p: { label: string; remove: () => void; children: JSX.Element }) {
  let row!: HTMLDivElement
  // The add buttons follow the rows. Move keyboard focus back to a newly
  // inserted rule, but never steal it while restoring a saved scenario.
  onSettled(() => {
    const trigger = document.activeElement
    if (trigger?.matches(".launch-link:focus-visible") && row.closest("details")?.contains(trigger)) {
      row.querySelector<HTMLElement>("input, select")?.focus()
    }
  })
  return <div ref={row} class="sim-rule" role="group" aria-label={p.label}>
    <div class="sim-fields">{p.children}</div>
    <button class="icon" type="button" aria-label={`Remove ${p.label}`} title={`Remove ${p.label}`} onClick={() => {
      const section = row.closest("details")
      p.remove()
      onSettled(() => { section?.querySelector("summary")?.focus() })
    }}><X /></button>
  </div>
}

function Faults(p: { d: Draft; edit: StoreSetter<Draft>; targets: Record<Target, string[]> }) {
  const scopes = (type: FaultType) => faultTargets[type].filter(scope => p.targets[scope].length)
  function newFault(type: FaultType) {
    const scope = scopes(type)[0] || faultTargets[type][0]
    return { type, scope, target: p.targets[scope][0] || "", value: type === "failure" || type === "timeout" ? 0.1 : 2 }
  }
  return <Section icon={<Activity />} title="Fault injection" count={p.d.faults.length}
    description="Schedule outages, slowdowns and traffic bursts"
    hint="Enter a time from the start of the simulation. Leave duration blank to continue through the end.">
    <For each={p.d.faults}>{(f, i) => <Rule label={`fault ${i() + 1}`} remove={() => p.edit(d => { d.faults.splice(i(), 1) })}>
      <label>Fault type<select value={f.type} onChange={e => p.edit(d => { Object.assign(d.faults[i()], newFault(e.currentTarget.value as FaultType)) })}>
        <For each={Object.keys(faultTargets) as FaultType[]}>{t => <option value={t} disabled={!scopes(t).length}>{title(t)}</option>}</For>
      </select></label>
      <Show when={faultTargets[f.type].length > 1}>
        <Choice label="Target type" options={scopes(f.type)} value={f.scope} change={s => p.edit(d => {
          const fault = d.faults[i()]
          fault.scope = s as Target
          fault.target = p.targets[fault.scope][0] || ""
        })} />
      </Show>
      <Choice label={title(f.scope)} options={p.targets[f.scope]} value={f.target} change={s => p.edit(d => { d.faults[i()].target = s })} />
      <Show when={f.type === "failure" || f.type === "timeout"}>
        <label>Probability (0–1)<input type="number" step="any" min="0" max="1" required value={f.value}
          onChange={e => p.edit(d => { d.faults[i()].value = e.currentTarget.valueAsNumber })} /></label>
      </Show>
      <Show when={f.type === "latency" || f.type === "burst"}>
        <label>Multiplier ×<input type="number" required {...factor} value={f.value} onChange={e => p.edit(d => { d.faults[i()].value = e.currentTarget.valueAsNumber })} /></label>
      </Show>
      <label>Start at<input required value={f.at} placeholder="15m" onInput={e => p.edit(d => { d.faults[i()].at = e.currentTarget.value })} /></label>
      <label>Fault duration<input value={f.duration} placeholder="Until end" onInput={e => p.edit(d => { d.faults[i()].duration = e.currentTarget.value })} /></label>
    </Rule>}</For>
    <button class="launch-link" type="button" disabled={p.d.faults.length >= 256}
      onClick={() => p.edit(d => { d.faults.push({ ...newFault(p.targets.agent.length ? "disconnect" : "outage"), at: "0s", duration: "" }) })}>
      <Plus />Add fault
    </button>
  </Section>
}

function Fields(p: { d: Draft; edit: StoreSetter<Draft>; workload: Workload }) {
  const d = p.d, w = p.workload
  const agents = new Map(w.agents?.map(agent => [agent.id, agent]))
  const ids = [...agents.keys()]
  const pools = [...new Set(w.agents?.map(a => a.pool))]
  const targets = createMemo(() => {
    const agent = new Set(ids)
    for (const a of d.agents) {
      agent.delete(a.id)
      if (!a.remove) agent.add(`${a.id}~replacement`)
    }
    return {
      agent: [...agent], pool: pools.filter(Boolean), step: w.names || [], pipeline: w.pipelines || [],
      storage: ["s3"], service: ["coordinator", "database"],
    }
  })
  return <>
    <div class="sim-fields sim-basics">
      <label>Scenario name<input value={d.name} maxlength="100" placeholder="Untitled scenario" onInput={e => p.edit(d => { d.name = e.currentTarget.value })} /></label>
      <label>Traffic ×<input type="number" required {...factor} value={d.frequency} onChange={e => p.edit(d => { d.frequency = e.currentTarget.valueAsNumber })} /></label>
      <label>Duration<input value={d.duration} placeholder={duration(w.to - w.from)} onInput={e => p.edit(d => { d.duration = e.currentTarget.value })} /></label>
      <label>Seed<input required type="number" min={Number.MIN_SAFE_INTEGER} max={Number.MAX_SAFE_INTEGER}
        value={d.seed} onChange={e => p.edit(d => { d.seed = e.currentTarget.valueAsNumber })} /></label>
      <label>Iterations<input required type="number" min="1" max="100" value={d.iterations} onChange={e => p.edit(d => { d.iterations = e.currentTarget.valueAsNumber })} /></label>
    </div>
    <p class="hint">1× keeps the recorded traffic. Leave duration blank for the full window or enter a time like 30s, 15m or 2h.</p>
    <Section icon={<SlidersHorizontal />} title="Traffic & step speed" count={d.steps.length + d.workload.length + Number(d.transferSpeed !== 1)}
      description="Adjust individual pipelines, steps and transfers"
      hint="Pipeline multipliers combine with global traffic. A duration of 0.5× halves the time spent on a step.">
      <For each={d.workload}>{(r, i) => <Rule label={`pipeline override ${i() + 1}`} remove={() => p.edit(d => { d.workload.splice(i(), 1) })}>
        <Choice label="Pipeline" value={r.name} options={targets().pipeline} change={s => p.edit(d => { d.workload[i()].name = s })} />
        <label>Pipeline traffic ×<input required type="number" {...factor} min="0" value={r.frequency}
          onChange={e => p.edit(d => { d.workload[i()].frequency = e.currentTarget.valueAsNumber })} /></label>
      </Rule>}</For>
      <For each={d.steps}>{(r, i) => <Rule label={`step override ${i() + 1}`} remove={() => p.edit(d => { d.steps.splice(i(), 1) })}>
        <Choice label="Step" options={targets().step} value={r.name} change={s => p.edit(d => { d.steps[i()].name = s })} />
        <label>Step duration ×<input type="number" required {...factor} value={r.multiplier} onChange={e => p.edit(d => { d.steps[i()].multiplier = e.currentTarget.valueAsNumber })} /></label>
      </Rule>}</For>
      <div class="sim-fields">
        <label>Transfer speed ×<input type="number" required {...factor} value={d.transferSpeed} onChange={e => p.edit(d => { d.transferSpeed = e.currentTarget.valueAsNumber })} /></label>
        <button type="button" class="launch-link" disabled={!w.pipelines?.length}
          onClick={() => p.edit(d => { d.workload.push({ name: w.pipelines[0], frequency: 2 }) })}><Plus />Add pipeline</button>
        <button type="button" class="launch-link" disabled={!w.names?.length}
          onClick={() => p.edit(d => { d.steps.push({ name: w.names[0], multiplier: 0.5 }) })}><Plus />Add step</button>
      </div>
    </Section>
    <Section icon={<Cpu />} title="Fleet capacity" count={d.fleet.length + d.agents.length}
      description="Resize pools, replace agents or remove them"
      hint="Set replicas to zero to remove a pool. Blank fields keep recorded capacity. Pool changes apply after agent changes.">
      <For each={d.fleet}>{(r, i) => <Rule label={`pool override ${i() + 1}`} remove={() => p.edit(d => { d.fleet.splice(i(), 1) })}>
        <Choice label="Pool" options={pools} value={r.name} change={s => p.edit(d => { d.fleet[i()].name = s })} />
        <label>Replicas<input type="number" min="0" max="10000" placeholder={String(w.agents.filter(a => a.pool === r.name).length)}
          value={r.replicas ?? ""} onChange={e => p.edit(d => { d.fleet[i()].replicas = optional(e.currentTarget) })} /></label>
        <label>Slots per agent<input type="number" min="1" max="1000000" placeholder="Recorded" value={r.slots ?? ""} onChange={e => p.edit(d => { d.fleet[i()].slots = optional(e.currentTarget) })} /></label>
      </Rule>}</For>
      <For each={d.agents}>{(a, i) => <Rule label={`agent override ${i() + 1}`} remove={() => p.edit(d => { d.agents.splice(i(), 1) })}>
        <Choice label="Agent" options={ids} value={a.id} change={s => p.edit(d => { d.agents[i()].id = s })} />
        <label>Change<select value={a.remove ? "remove" : "replace"} onChange={e => p.edit(d => { d.agents[i()].remove = e.currentTarget.value === "remove" })}>
          <option value="remove">Remove</option><option value="replace">Replace</option>
        </select></label>
        <Show when={!a.remove}>
          <label>Slots<input type="number" min="1" max="1000000" placeholder={String(agents.get(a.id)?.maxConcurrent || "Auto")}
            value={a.slots ?? ""} onChange={e => p.edit(d => { d.agents[i()].slots = optional(e.currentTarget) })} /></label>
          <label>CPU (milli)<input type="number" min="1" placeholder={String(agents.get(a.id)?.capacity.cpuMillis || "Auto")}
            value={a.cpuMillis ?? ""} onChange={e => p.edit(d => { d.agents[i()].cpuMillis = optional(e.currentTarget) })} /></label>
          <p class="hint">New agent ID: <code>{a.id}~replacement</code></p>
        </Show>
      </Rule>}</For>
      <div class="sim-fields">
        <button class="launch-link" type="button" disabled={!pools.length} onClick={() => p.edit(d => { d.fleet.push({ name: pools[0] }) })}><Plus />Change pool</button>
        <button class="launch-link" type="button" disabled={!ids.length} onClick={() => p.edit(d => { d.agents.push({ id: ids[0], remove: true }) })}><Plus />Change agent</button>
      </div>
    </Section>
    <Faults d={d} edit={p.edit} targets={targets()} />
    <Section icon={<FlaskConical />} title="What-if analysis & thresholds"
      count={[d.sweep, d.nMinusOne, d.sensitivity].filter(Boolean).length + Object.values(d.expectations).filter(v => v != null).length}
      description="Run a traffic sweep, test N−1 or set pass criteria"
      hint="Enter up to 24 traffic multipliers separated by commas. N−1 and sensitivity tests change one agent, step or pool at a time.">
      <div class="sim-fields">
        <label>Traffic sweep ×<input value={d.sweep} placeholder="1, 1.5, 2, 3" onInput={e => p.edit(d => { d.sweep = e.currentTarget.value })} /></label>
        <label><input type="checkbox" checked={d.nMinusOne} onChange={e => p.edit(d => { d.nMinusOne = e.currentTarget.checked })} />N−1 · lose each agent</label>
        <label><input type="checkbox" checked={d.sensitivity} onChange={e => p.edit(d => { d.sensitivity = e.currentTarget.checked })} />Step & pool sensitivity</label>
      </div>
      <h3>Optional thresholds</h3>
      <p>Set limits to measure how often the scenario meets them across iterations.</p>
      <div class="sim-fields sim-thresholds">
        <label>Max P95 duration<input placeholder="10m" value={d.expectations.p95Duration || ""} onInput={e => p.edit(d => { d.expectations.p95Duration = e.currentTarget.value || undefined })} /></label>
        <label>Max recovery time<input placeholder="5m" value={d.expectations.recoveryTime || ""} onInput={e => p.edit(d => { d.expectations.recoveryTime = e.currentTarget.value || undefined })} /></label>
        <For each={[["maxBacklog", "Max backlog"], ["maxUnfinished", "Max unfinished"], ["indeterminateRuns", "Max indeterminate"], ["failedRuns", "Max failed"], ["minThroughput", "Min runs/hour"]] as const}>
          {([key, name]) => <label>{name}<input type="number" min="0" step={key === "minThroughput" ? "any" : 1}
            value={d.expectations[key] ?? ""} onChange={e => p.edit(d => { d.expectations[key] = optional(e.currentTarget) })} /></label>}
        </For>
      </div>
    </Section>
  </>
}

function savedScenarios(key: string): Draft[] {
  try {
    const entries = JSON.parse(sessionStorage.getItem(key) || "[]")
    if (Array.isArray(entries)) return entries.filter(d => typeof d?.name === "string")
  } catch { /* Storage may be disabled. Editing and running still work. */ }
  return []
}

export function ScenarioEditor(p: {
  workload: Workload; url: string; user?: string; initial?: Draft; back?: () => void
  finish: (draft: Draft, report: SimulationReport) => void
}) {
  const key = () => `nebula:scenarios:v1:${JSON.stringify(p.user ?? null)}`
  const [saved, setSaved] = createSignal(() => savedScenarios(key()))
  const [draft, edit] = createStore(() => structuredClone(p.initial || defaults()))
  const [canceled, setCanceled] = createSignal(false)
  const [message, notify] = createSignal("")
  const [saveError, setSaveError] = createSignal("")
  const [error, fail] = createSignal("")
  const [pending, setPending] = createSignal<AbortController>()
  const existing = () => saved().some(d => d.name === draft.name.trim())
  let form!: HTMLFormElement
  onSettled(() => form.addEventListener("invalid", e => {
    const section = (e.target as HTMLElement).closest("details")
    if (section) section.open = true
  }, true))
  onCleanup(() => pending()?.abort())

  function load(d: Draft) {
    edit(reconcile(structuredClone(d)))
    fail("")
    setCanceled(false)
    setSaveError("")
    notify("")
  }
  function changeSaved(remove: boolean) {
    const d = structuredClone(snapshot(draft))
    d.name = d.name.trim()
    setSaveError("")
    notify("")
    if (!d.name) {
      form.querySelector<HTMLInputElement>(".sim-basics input")?.focus()
      return setSaveError("Name your scenario before saving.")
    }
    if (!remove && !form.reportValidity()) return
    const next = saved().filter(item => item.name !== d.name)
    if (!remove) next.unshift(d)
    try {
      sessionStorage.setItem(key(), JSON.stringify(next))
      setSaved(next)
      notify(`${remove ? "Deleted" : "Saved"} “${d.name}” ${remove ? "from" : "in"} this tab.`)
    } catch { setSaveError("Could not save changes in this tab. Check browser storage.") }
  }
  async function run(e: SubmitEvent) {
    e.preventDefault()
    if (pending()) return
    const controller = new AbortController()
    setCanceled(false)
    notify("")
    setSaveError("")
    fail("")
    try {
      const current = structuredClone(snapshot(draft))
      const body = scenario(current, p.workload)
      setPending(controller)
      const result = await post<SimulationReport>(p.url, body, controller.signal)
      if (!controller.signal.aborted) p.finish(current, result)
    } catch (e) {
      if (!controller.signal.aborted) {
        fail((e as Error).message)
        onSettled(() => { form.querySelector(".error")?.scrollIntoView({ block: "center" }) })
      }
    } finally { if (pending() === controller) setPending() }
  }
  return <form class="sheet sim-editor" ref={form} onSubmit={run}>
    <fieldset disabled={!!pending()}>
      <div class="section-tools">
        <h2><Settings2 />Scenario editor</h2>
        <Show when={saved().length}>
          <select aria-label="Load saved scenario" onChange={e => {
            if (e.currentTarget.value) load(saved()[+e.currentTarget.value])
            e.currentTarget.value = ""
          }}>
            <option value="">Saved in this tab ({saved().length})</option>
            <For each={saved()}>{(entry, i) => <option value={i()}>{entry.name}</option>}</For>
          </select>
        </Show>
        <button type="button" class="launch-link" title="Save in this tab" onClick={() => changeSaved(false)}><Save />{existing() ? "Update saved" : "Save scenario"}</button>
        <Show when={existing()}><button type="button" class="icon" title="Delete saved scenario" aria-label="Delete saved scenario"
          onClick={() => changeSaved(true)}><Trash2 /></button></Show>
      </div>
      <Show when={saveError()}><div role="alert" class="error">{saveError()}</div></Show>
      <Show when={message()}><p role="status">{message()}</p></Show>
      <Fields d={draft} edit={edit} workload={p.workload} />
    </fieldset>
    <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
    <div class="form-end">
      <Show when={pending()} fallback={<>
        <Show when={canceled()}><p role="status">Simulation canceled.</p></Show>
        <Show when={p.back}><button type="button" class="link" onClick={() => p.back?.()}><ArrowLeft />Back to results</button></Show>
        <button type="button" onClick={() => load(defaults())}><RotateCcw />Reset</button>
        <button class="primary" type="submit"><Play />Run simulation</button>
      </>}>{controller => <>
        <p role="status">Running simulation…</p>
        <button class="cancel" type="button" onClick={() => { controller().abort(); setPending(); setCanceled(true) }}>Cancel</button>
      </>}</Show>
    </div>
  </form>
}
