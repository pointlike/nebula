import { createMemo, createResource, createSignal, For, onCleanup, Show } from "solid-js"
import { ChevronRight } from "lucide-solid"
import { post } from "./catalog"
import type { ExtensionImpact, ExtensionInfo, ExtensionRequest } from "./fleet"
import { FleetPager, pageSize } from "./FleetPager"
import { duration, request } from "./model"
import type { Metrics } from "./simulation"
import "./extensions.css"

const metrics: [string, (m: Metrics) => number | string][] = [
  ["Completed runs", m => m.completed],
  ["Unfinished runs", m => m.unfinished],
  ["Unplaceable attempts", m => m.blocked],
  ["Queued attempts", m => m.backlog],
  ["Runs per hour", m => m.throughput == null ? "—" : +m.throughput.toFixed(2)],
  ["P95 duration", m => m.completed ? duration(m.p95Us) : "—"],
]

function Impact(p: { result: ExtensionImpact }) {
  const { since, expected, removed, pipelines, stalled, baseline, projected, warnings } = p.result
  function summary() {
    if (!baseline || !projected) return "No replay comparison available. Removal impact is unknown."
    if (!removed?.length) return "No providers removed. The projection repeats the baseline."
    if (stalled?.length) {
      return `${stalled.length} ${stalled.length === 1 ? "pipeline" : "pipelines"} had completions in the baseline but none in the projection.`
    }
    return baseline.completed ? "No newly stalled pipelines in this replay." : "No baseline completions to compare."
  }
  return <div class="fleet-preview">
    <div role="status">
      <strong>Removal impact · {since}</strong>
      <p classList={{ "fleet-issue": !!stalled?.length }}>{summary()}</p>
    </div>
    <Show when={stalled?.length}><p class="fleet-notes fleet-issue"><strong>Newly stalled pipelines</strong>{"\n"}{stalled!.join(", ")}</p></Show>
    <p class="fleet-notes">
      <strong>Historical pipelines using this {expected ? "bundle" : "handler"}</strong>{"\n"}
      {pipelines?.length ? pipelines.join(", ") : "No usage reported in this window."}
    </p>
    <Show when={removed?.length}>
      <details>
        <summary>Providers removed in simulation ({removed!.length})</summary>
        <p>{removed!.join(", ")}</p>
      </details>
    </Show>
    <Show when={baseline || projected}>
      <table class="extension-metrics" aria-label="Fleet replay comparison">
        <thead><tr><th>Fleet metric</th><th>Baseline</th><th>Projected</th></tr></thead>
        <tbody><For each={metrics}>{([name, value]) => <tr>
          <th scope="row">{name}</th>
          <td>{baseline ? value(baseline) : "—"}</td><td>{projected ? value(projected) : "—"}</td>
        </tr>}</For></tbody>
      </table>
    </Show>
    <Show when={warnings?.length}><p class="fleet-notes"><strong>Warnings</strong>{"\n"}{warnings!.join("\n")}</p></Show>
  </div>
}

function Inspector(p: { info: ExtensionInfo; inventory: ExtensionInfo[] }) {
  const { handler, expected } = p.info
  const providers = p.info.providers || []
  // An agent can disable this name but still serve another handler from the bundle.
  const names = new Set(expected?.handlers || [handler])
  const available = new Set<string>()
  for (const info of p.inventory) {
    if (!names.has(info.handler)) continue
    for (const a of info.providers || []) if (a.state === "available") available.add(a.agent)
  }
  const [query, setQuery] = createSignal("")
  const [offset, setOffset] = createSignal(0)
  const [agent, setAgent] = createSignal("")
  const [plan, setPlan] = createSignal<ExtensionRequest>()
  const [stale, setStale] = createSignal(false)
  const matching = createMemo(() => {
    const q = query().trim().toLowerCase()
    return q ? providers.filter(a => a.agent.toLowerCase().includes(q) || a.state.includes(q)) : providers
  })
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  const [impact] = createResource(plan, async req => {
    const result = await post<ExtensionImpact>("/api/extensions/plan", req, controller.signal)
    if (result.handler !== handler || result.expected?.digest !== expected?.digest) {
      throw new Error("The coordinator grant changed. Refresh the fleet before previewing removal.")
    }
    const targets = req.agents ? new Set(req.agents) : available
    if (result.removed && (targets.size !== result.removed.length || result.removed.some(id => !targets.has(id)))) {
      setStale(true)
    }
    return result
  })
  function move(start: number) {
    setOffset(start)
    setAgent("")
    setPlan(undefined)
  }
  function submit(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    if (impact.loading) return
    const since = String(new FormData(e.currentTarget).get("since") || "").trim()
    setPlan({ handler, agents: agent() ? [agent()] : undefined, since: since || undefined })
  }
  return <div class="extension-inspector fleet-pad">
    <Show when={expected} fallback={<strong class="fleet-issue">No coordinator grant for this handler.</strong>}>{bundle => <>
      <strong>Coordinator grant · {bundle().name} · {bundle().version} · Protocol {bundle().protocol}</strong>
      <p>Digest <code>{bundle().digest}</code></p>
      <p>Bundle handlers: {bundle().handlers?.join(", ")}</p>
    </>}</Show>
    <fieldset disabled={impact.loading || stale()} onInput={() => setPlan(undefined)}>
      <legend>Providers</legend>
      <div class="fleet-bar">
        <Show when={available.size}>
          <label><input type="radio" name="agent" checked={!agent()} onChange={() => setAgent("")} />
            All available bundle providers ({available.size})</label>
        </Show>
        <Show when={providers.length > pageSize}>
          <input type="search" aria-label="Filter providers by agent or state" placeholder="Find agent or state"
            onInput={e => { setQuery(e.currentTarget.value); move(0) }} />
          <FleetPager count={matching().length} start={offset()} move={move} subject="provider" />
        </Show>
      </div>
      <For each={matching().slice(offset(), offset() + pageSize)}
        fallback={<p>{providers.length ? "No matching providers." : "No agents report this handler."}</p>}>
        {a => <label class="extension-provider">
          <input type="radio" name="agent" aria-label={`Only ${a.agent}`} disabled={!available.has(a.agent)}
            checked={agent() === a.agent} onChange={() => setAgent(a.agent)} />
          <span><strong>{a.agent}</strong> · {a.name} · {a.version}
            {a.state !== "available" && available.has(a.agent) && " · Serves another handler in this bundle"}
          </span>
          <small classList={{ "fleet-good": a.state === "available", "fleet-bad": a.state === "mismatch" || a.state === "ungranted" }}>
            {a.state}
          </small>
          <code>{a.digest}</code>
        </label>}
      </For>
    </fieldset>
    <Show when={!stale()} fallback={<p role="alert" class="fleet-issue">
      Provider availability changed. Check the simulated providers below and refresh the fleet to choose again.
    </p>}>
      <form onSubmit={submit} onInput={() => setPlan(undefined)}>
        <Show when={available.size} fallback={<p class="fleet-issue">No available bundle providers. You can still check historical usage.</p>}>
          <p>Preview loss of every handler in this bundle on <strong>{agent() || "all available providers"}</strong>. No agents will change.</p>
        </Show>
        <div class="fleet-bar">
          <label>History window <input name="since" value="24h" placeholder="24h" disabled={impact.loading} /></label>
          <button class="primary" disabled={impact.loading}>{impact.loading ? "Simulating…" : available.size ? "Preview removal" : "Check history"}</button>
        </div>
      </form>
    </Show>
    <Show when={plan() && impact.error}><div class="error" role="alert">{impact.error.message}</div></Show>
    <Show when={plan() && !impact.loading && !impact.error && impact()} keyed>{result => <Impact result={result} />}</Show>
  </div>
}

function Handlers(p: { data: ExtensionInfo[]; handler?: string }) {
  const [query, setQuery] = createSignal(p.handler || "")
  const [expanded, expand] = createSignal(p.handler)
  const [offset, setOffset] = createSignal(0)
  const matching = createMemo(() => {
    const text = query().trim(), q = text.toLowerCase()
    if (!q) return p.data
    const rows = p.data.filter(row => row.handler.toLowerCase().includes(q))
    // Keep an exact name reached from agent details on the first page.
    const exact = rows.findIndex(row => row.handler === text)
    if (exact > 0) rows.unshift(...rows.splice(exact, 1))
    return rows
  })
  function move(start: number) {
    expand(undefined)
    setOffset(start)
  }
  return <>
    <div class="fleet-bar fleet-filters">
      <strong>Handlers</strong>
      <input type="search" aria-label="Find handler by name" placeholder="Find handler by name" value={query()}
        onInput={e => { setQuery(e.currentTarget.value); move(0) }} />
      <FleetPager count={matching().length} start={offset()} move={move} subject="handler" />
    </div>
    <For each={matching().slice(offset(), offset() + pageSize)} fallback={<p class="fleet-pad">No matching handlers.</p>}>
      {info => {
        const total = info.providers?.length || 0
        const available = info.providers?.reduce((n, a) => n + Number(a.state === "available"), 0) || 0
        const open = () => expanded() === info.handler
        return <>
          <button class="extension-handler" aria-expanded={open()} onClick={() => expand(open() ? undefined : info.handler)}>
            <ChevronRight aria-hidden="true" />
            <strong>{info.handler}</strong>
            <span>{info.expected ? `${info.expected.name} · ${info.expected.version}` : "No grant"}</span>
            <small classList={{ "fleet-good": !!total && available === total, "fleet-bad": !available }}>
              {total ? `${available} of ${total} available` : "No providers"}
            </small>
          </button>
          <Show when={open()}><Inspector info={info} inventory={p.data} /></Show>
        </>
      }}
    </For>
  </>
}

export default function Extensions(p: { handler?: string }) {
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  const [data, { refetch }] = createResource(() => request<ExtensionInfo[] | null>("/api/extensions", { signal: controller.signal }))
  return <Show when={!data.loading} fallback={<p class="fleet-pad" role="status">Loading extensions…</p>}>
    <Show when={data.error}><div class="error" role="alert">
      {data.error.message} <button onClick={() => refetch()}>Retry</button>
    </div></Show>
    <Show when={!data.error}>
      <Show when={data()?.length} fallback={<p class="fleet-pad">No extension handlers registered or installed.</p>}>
        <Handlers data={data()!} handler={p.handler} />
      </Show>
    </Show>
  </Show>
}
