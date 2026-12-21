import { createMemo, createSignal, For, Show } from "solid-js"
import { CalendarDays, ChevronDown, Folder, RefreshCw, Workflow, X } from "@lucide/solid"
import { Dialog } from "../cluster/ui"
import { key, type Identity } from "../catalog"
import { scope, type View, type Window } from "./types"
import { periods, range, validRange } from "./report"

type Props = Pick<View, "query" | "runs" | "href" | "narrow"> & {
  period: ReturnType<typeof range>; options: Identity[]; system: boolean; pinned: boolean
  zoom: (range: Window) => void; refresh: () => void; loading: boolean
}
function localDate(us: number) {
  const date = new Date(us / 1000)
  return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 19)
}

function CustomRange(p: { window: Window; close: () => void; zoom: Props["zoom"] }) {
  const [error, fail] = createSignal("")
  function submit(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const form = new FormData(e.currentTarget)
    const read = (field: keyof Window) => {
      const ms = Date.parse(String(form.get(field)))
      // Don't lose the exact zoom boundary when editing just one endpoint.
      return ms === Date.parse(localDate(p.window[field])) ? p.window[field] : ms * 1000
    }
    const from = read("from"), to = read("to")
    if (!validRange({ from, to })) {
      fail("Choose an end after the start, at most 366 days later.")
      return
    }
    p.zoom({ from, to })
    p.close()
  }
  return <Dialog label="Custom range" close={p.close} class="cx-modal ix-custom">
    <section>
      <div class="finder-head"><h2>Custom range</h2><button class="icon" aria-label="Close" onClick={p.close}><X /></button></div>
      <p>Use local time. Choose up to 366 days.</p>
      <form onSubmit={submit}>
        <For each={["from", "to"] as const}>{field =>
          <label>{field === "from" ? "Start" : "End (exclusive)"}
            <input name={field} type="datetime-local" step="1" value={localDate(p.window[field])}
              min={localDate(0)} required />
          </label>
        }</For>
        <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
        <footer class="run-actions">
          <button type="button" onClick={p.close}>Cancel</button><button type="submit" class="primary">Apply range</button>
        </footer>
      </form>
    </section>
  </Dialog>
}

const short = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", hourCycle: "h23" })
const precise = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric",
  hour: "2-digit", minute: "2-digit", second: "2-digit", hourCycle: "h23" })
const seconds = new Intl.DateTimeFormat("en-GB", { timeStyle: "medium" })
const day = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric" })

// Keep short zooms distinguishable even when both ends fall in one second.
export function fineTime(us: number, span: number) {
  const fraction = String(us % 1e6).padStart(6, "0")
  return seconds.format(us / 1000) + "." + (span < 1000 ? fraction : fraction.slice(0, 3))
}

export function intervalLabel({ from, to }: Window) {
  const span = to - from
  if (span < 4e6) return `${day.formatRange(from / 1000, to / 1000)}, ${fineTime(from, span)} – ${fineTime(to, span)}`
  return (from % 60e6 || to % 60e6 ? precise : short).formatRange(from / 1000, to / 1000)
}

export function Filters(p: Props) {
  const [custom, open] = createSignal(false)
  const period = () => p.period
  const project = createMemo(() => p.query.get("project") || "")
  const pipeline = createMemo(() => p.query.get("pipeline") || "")
  const options = createMemo(() => {
    const names = new Map<string, Identity>()
    function add(item: Identity) {
      if (item.pipeline) names.set(key(item), item)
    }
    for (const r of p.runs) add({ project: r.project || "", pipeline: r.pipeline || r.name })
    for (const item of p.options) add(item)
    add({ project: project(), pipeline: pipeline() })
    return [...names.values()].sort((a,b) => scope(a).localeCompare(scope(b)))
  })
  const projects = createMemo(() => [...new Set([project(), ...options().map(r => r.project)])].filter(Boolean).sort())
  const pipes = createMemo(() => options().filter(r => !project() || r.project === project()))
  const select = (value: string) => {
    const run = pipes().find(r => key(r) === value)
    location.hash = run ? p.narrow(run) : p.href({ pipeline: "", inspect: "" })
  }
  return <div class="ix-filters">
    <Show when={!p.system && !p.pinned}>
      <label title={project() || "All projects"}>
        <Folder /><span>{project() || "All projects"}</span><ChevronDown />
        <select aria-label="Project" value={project()}
          onChange={e => location.hash = p.href({ project: e.currentTarget.value, pipeline: "", inspect: "" })}>
          <option value="">All projects</option>
          <For each={projects()}>{project => <option value={project}>{project}</option>}</For>
        </select>
      </label>
      <label title={pipeline() || "All pipelines"}>
        <Workflow /><span>{pipeline() || "All pipelines"}</span><ChevronDown />
        <select aria-label="Pipeline" value={pipeline() ? `${project()}/${pipeline()}` : ""}
          onChange={e => select(e.currentTarget.value)}>
          <option value="">All pipelines</option>
          <For each={pipes()}>{r => <option value={key(r)}>{project() ? r.pipeline : scope(r)}</option>}</For>
        </select>
      </label>
    </Show>
    <label class="ix-period" title={intervalLabel(period())}>
      <CalendarDays /><span>{periods.find(([id]) => id === period().preset)?.[1] || intervalLabel(period())}</span><ChevronDown />
      <select aria-label="Time range" value={period().preset} onChange={e => {
        const preset = e.currentTarget.value
        if (preset === "edit") {
          e.currentTarget.value = period().preset
          open(true)
        } else location.hash = p.href({ range: preset, from: "", to: "", inspect: "" })
      }}>
        <For each={periods}>{([id,name]) => <option value={id}>{name}</option>}</For>
        <Show when={period().preset === "custom"}><option value="custom" disabled>Selected range</option></Show>
        <option value="edit">Custom range…</option>
      </select>
    </label>
    <Show when={period().preset === "custom" || !p.system && !p.pinned && (project() || pipeline())}>
      <a class="icon" aria-label="Clear filters" title="Clear filters"
        href={p.href({ from: "", to: "", inspect: "", ...p.system || p.pinned ? {} : { project: "", pipeline: "" } })}><X /></a>
    </Show>
    <button class="icon" aria-label="Refresh data" title="Refresh data" disabled={p.loading} onClick={p.refresh}>
      <RefreshCw class={p.loading ? "spin" : ""} />
    </button>
    <Show when={custom()}><CustomRange window={{ ...period() }} close={() => open(false)} zoom={p.zoom} /></Show>
  </div>
}
