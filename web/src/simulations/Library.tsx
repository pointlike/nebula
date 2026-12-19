import { createSignal, For, onCleanup, Show } from "solid-js"
import { ArrowRight, BookOpen, ChartSpline, Copy, Cpu, Download, FilePlus2, Gauge, HardDrive, History, ShieldAlert, Trash2, Wrench, X } from "@lucide/solid"
import { Dialog } from "../cluster/ui"
import { duration } from "../timing"
import { scenario, type Workload } from "../simulation"
import { type History as Entry, type Study, type Template } from "./study"
import { value } from "./comparison"

export function download(data: object, filename: string) {
  const a = document.createElement("a")
  a.download = filename
  a.href = URL.createObjectURL(data instanceof Blob ? data :
    new Blob([JSON.stringify(data, null, 2) + "\n"], { type: "application/json" }))
  a.click()
  setTimeout(() => URL.revokeObjectURL(a.href), 1000)
}

const icons: Record<string, typeof Wrench> = {
  "GPU maintenance": Wrench, "Agent maintenance": Wrench, "Traffic increase": Gauge,
  "Capacity planning": HardDrive, "Agent failure": ShieldAlert, "Performance optimization": Cpu,
  "Release reliability": ChartSpline, Reliability: ChartSpline,
}

export function Templates(p: { items: Template[]; load: (s: Study) => void; disabled?: boolean }) {
  return <For each={p.items}>{item => {
    const Icon = icons[item.name] || FilePlus2
    return <button class="sw-entry" disabled={p.disabled} onClick={() => p.load(item.study)}>
      <span class="glyph"><Icon /></span><span><strong>{item.name}</strong>{item.description}</span><ArrowRight />
    </button>
  }}</For>
}

const headings = { new: "New scenario", saved: "Saved scenarios", history: "Simulation history", details: "Simulated configuration" }
export type Modal = keyof typeof headings

type Source = {
  current: Study; describe: (source: string) => Workload
  capture: string
}

function Configuration(p: Source) {
  const w = p.describe(p.current.source)
  const body = scenario(p.current.draft, w)
  const [pending, busy] = createSignal(false)
  const [error, fail] = createSignal("")
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  async function capture() {
    busy(true)
    fail("")
    try {
      // Preserve the original numbers and avoid materializing a second
      // complete workload in JS. Use the same fixed window as the report.
      const res = await fetch(p.capture, { signal: controller.signal })
      if (!res.ok) throw Error(`HTTP ${res.status}: ${await res.text()}`)
      const data = await res.blob()
      if (!controller.signal.aborted) download(data, "workload.json")
    } catch (e) {
      if (!controller.signal.aborted) fail(String(e))
    } finally { busy(false) }
  }
  return <>
    <p>Capture the same history window for offline replay. Runs that finished since the simulation can change the capture.</p>
    <pre>nebula simulate scenario.json --workload workload.json --trace 10000 --json</pre>
    <div class="run-actions">
      <button class="launch-link" onClick={() => download(body, "scenario.json")}><Download />Scenario</button>
      <button class="launch-link" disabled={pending()} onClick={capture}><Download />{pending() ? "Capturing…" : "Workload"}</button>
    </div>
    <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
    <pre>{JSON.stringify(body, null, 2)}</pre>
  </>
}

export function Library(p: Source & {
  kind: Modal; templates: Template[]; saved: Study[]; history: Entry[]
  close: () => void; load: (s: Study) => void; remove: (s: Study) => void
}) {
  const [deleting, ask] = createSignal<Study>()
  const title = headings[p.kind]
  return <Dialog class="sw-library" label={title} close={p.close}>
    <header class="finder-head"><h2>{title}</h2><button class="icon" aria-label="Close dialog" onClick={p.close}><X /></button></header>
    <Show when={p.kind === "new"}>
      <p>Choose an experiment to load into the editor.</p>
      <Templates items={p.templates} load={p.load} />
    </Show>
    <Show when={p.kind === "saved"}>
      <p>Saved in this tab. Drafts apply to the currently selected run history.</p>
      <For each={p.saved} fallback={<p>Use Save in the scenario panel to keep a draft here.</p>}>{s =>
        <div class="sw-item">
          <button class="sw-entry" onClick={() => p.load(s)}><BookOpen /><span><strong>{s.draft.name}</strong>
            {s.draft.duration || "Full window"} · {s.draft.frequency}× traffic · seed {s.draft.seed}</span>
          </button>
          <Show when={deleting() === s} fallback={<>
            <button class="icon" title="Duplicate" aria-label={"Duplicate " + s.draft.name} onClick={() => p.load({ source: s.source, draft: { ...s.draft, name: s.draft.name + " copy" } })}><Copy /></button>
            <button class="icon" title="Delete" aria-label={"Delete " + s.draft.name} onClick={() => ask(s)}><Trash2 /></button>
          </>}>
            <button class="launch-link" onClick={() => p.remove(s)}>Delete</button>
            <button class="icon" aria-label="Cancel delete" onClick={() => ask()}><X /></button>
          </Show>
        </div>
      }</For>
    </Show>
    <Show when={p.kind === "history"}>
      <p>Restore the settings of a recent simulation. Only the latest result keeps its full event trace.</p>
      <For each={p.history}>{item =>
        <button class="sw-entry" onClick={() => p.load({ source: item.source, draft: item.draft })}>
          <History /><span><strong>#{item.id} · {item.draft.name || "Untitled scenario"}</strong>
            {duration(item.durationUs)} · {item.draft.frequency}× traffic · seed {item.draft.seed} · P95 {value("p95Us", item.metrics)} · {value("completed", item.metrics)} completed
          </span><ArrowRight />
        </button>
      }</For>
    </Show>
    <Show when={p.kind === "details"}><Configuration {...p} /></Show>
  </Dialog>
}
