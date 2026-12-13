import { createQuery } from "./query"
import { createMemo, createSignal, For, onCleanup, Show } from "solid-js"
import { ChevronRight } from "@lucide/solid"
import { post } from "./catalog"
import type { ExtensionImpact, ExtensionInfo, ExtensionRequest } from "./fleet"
import { FleetPager, pageSize } from "./FleetPager"
import { Impact } from "./FleetImpact"
import { request } from "./model"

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
  const impact = createQuery(plan, async req => {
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
          <small class={a.state === "available" ? "fleet-good" : a.state === "mismatch" || a.state === "ungranted" ? "fleet-bad" : ""}>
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
    <Show when={plan() && impact.error}><div class="error" role="alert">{impact.error?.message}</div></Show>
    <Show when={plan() && !impact.loading && !impact.error && impact.data} keyed>{result => <Impact result={result} subject={expected ? "bundle" : "handler"} />}</Show>
  </div>
}

function Handlers(p: { data: ExtensionInfo[]; handler?: string }) {
  const [query, setQuery] = createSignal(() => p.handler || "")
  const [expanded, expand] = createSignal(() => p.handler)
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
          <button class="extension-handler" title="Inspect providers and preview removal"
            aria-expanded={open() ? "true" : "false"} onClick={() => expand(open() ? undefined : info.handler)}>
            <ChevronRight aria-hidden="true" />
            <strong>{info.handler}</strong>
            <span>{info.expected ? `${info.expected.name} · ${info.expected.version}` : "No grant"}</span>
            <small class={!!total && available === total ? "fleet-good" : !available ? "fleet-bad" : ""}>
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
  const data = createQuery(() => true, () => request<ExtensionInfo[] | null>("/api/extensions", { signal: controller.signal }))
  return <Show when={!data.loading} fallback={<p class="fleet-pad" role="status">Loading extensions…</p>}>
    <Show when={data.error}><div class="error" role="alert">
      {data.error?.message} <button onClick={() => data.refetch()}>Retry</button>
    </div></Show>
    <Show when={!data.error}>
      <Show when={data.data?.length} fallback={<p class="fleet-pad">No extension handlers registered or installed.</p>}>
        <Handlers data={data.data!} handler={p.handler} />
      </Show>
    </Show>
  </Show>
}
