import { createQuery } from "./query"
import type { JSX } from "@solidjs/web"
import { createMemo, createSignal, For, onCleanup, Show } from "solid-js"
import { ChevronRight } from "@lucide/solid"
import { post } from "./catalog"
import type { RemovalImpact } from "./fleet"
import { Impact } from "./FleetImpact"
import { FleetPager, pageSize } from "./FleetPager"
import { CopyButton, request } from "./model"
import "./fleet.css"
import "./resources.css"

type Provider = { name: string; extension: string; provider: string; version: string; digest: string }
type Binding = { name: string; type?: string; digest: string; available: string[] | null; provider?: string }
type Inventory = { providers: Provider[] | null; bindings: Binding[] | null }

function List<T>(p: {
  title: string; subject: string; items: T[] | null; text: (item: T) => string; children: (item: T) => JSX.Element
}) {
  const items = p.items || []
  const [query, setQuery] = createSignal("")
  const [offset, setOffset] = createSignal(0)
  const matching = createMemo(() => {
    const q = query().trim().toLowerCase()
    return q ? items.filter(row => p.text(row).toLowerCase().includes(q)) : items
  })
  return <section class="resource-list" aria-label={p.title}>
    <div class="fleet-bar fleet-filters">
      <strong>{p.title}</strong>
      <Show when={items.length > pageSize}>
        <input type="search" aria-label={`Find ${p.subject}`} placeholder={`Find ${p.subject}`}
          onInput={e => { setQuery(e.currentTarget.value); setOffset(0) }} />
      </Show>
      <FleetPager count={matching().length} start={offset()} move={setOffset} subject={p.subject} />
    </div>
    <For each={matching().slice(offset(), offset() + pageSize)}
      fallback={<p class="fleet-pad">{items.length ? `No matching ${p.subject}s.` : `No ${p.subject}s configured.`}</p>}>
      {p.children}
    </For>
  </section>
}

function Inspector(p: { binding: Binding }) {
  const { name, type, digest } = p.binding
  const scope = `${type ? "resource:" : "secret:"}${name}`
  const available = p.binding.available || []
  const [selected, select] = createSignal(new Set<string>())
  const [plan, setPlan] = createSignal<{ agents?: string[]; since?: string }>()
  const [stale, setStale] = createSignal(false)
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  const impact = createQuery(plan, async req => {
    const result = await post<RemovalImpact & { name: string }>("/api/bindings/plan", { name, ...req }, controller.signal)
    if (result.name !== name) throw new Error("Binding changed. Refresh the fleet before previewing removal.")
    const targets = new Set(req.agents || available)
    const removed = result.removed || []
    setStale(removed.length !== targets.size || removed.some(id => !targets.has(id)))
    return result
  })
  function toggle(id: string) {
    const next = new Set(selected())
    next.has(id) ? next.delete(id) : next.add(id)
    select(next)
    setPlan(undefined)
  }
  function submit(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    if (impact.loading) return
    const since = String(new FormData(e.currentTarget).get("since") || "").trim()
    setPlan({ agents: selected().size ? [...selected()] : undefined, since: since || undefined })
  }
  return <div class="extension-inspector fleet-pad">
    <div class="fleet-bar"><strong>Access scope · <code>{scope}</code></strong><CopyButton what="access scope" value={scope} /></div>
    <p>Digest <code>{digest}</code></p>
    <Show when={available.length}>
      <fieldset class="binding-agents" disabled={impact.loading || stale()} aria-label="Limit preview to selected agents">
        <List title="Available agents" subject="agent" items={available} text={id => id}>
          {id => <label>
            <input type="checkbox" checked={selected().has(id)} onChange={() => toggle(id)} />{id}
          </label>}
        </List>
      </fieldset>
    </Show>
    <Show when={!stale()} fallback={<p class="fleet-issue" role="alert">
      Agent availability changed. Check the simulated agents below and refresh the fleet to choose again.
    </p>}>
      <form onSubmit={submit} onInput={() => setPlan(undefined)}>
        <Show when={available.length} fallback={<p class="fleet-issue">No available agents. You can still check historical usage.</p>}>
          <div class="fleet-bar">
            <p>Preview loss of this binding on <strong>{selected().size
              ? `${selected().size} selected ${selected().size === 1 ? "agent" : "agents"}` : "all available agents"}</strong>. No agents will change.</p>
            <Show when={selected().size}>
              <button type="button" disabled={impact.loading} onClick={() => { select(new Set<string>()); setPlan(undefined) }}>Clear selection</button>
            </Show>
          </div>
        </Show>
        <div class="fleet-bar">
          <label>History window <input name="since" value="24h" placeholder="24h" disabled={impact.loading} /></label>
          <button class="primary" disabled={impact.loading}>{impact.loading ? "Simulating…" : available.length ? "Preview removal" : "Check history"}</button>
        </div>
      </form>
    </Show>
    <Show when={plan() && impact.error}><div class="error" role="alert">{impact.error?.message}</div></Show>
    <Show when={plan() && !impact.loading && !impact.error && impact.data} keyed>{result => <Impact result={result} subject="binding" />}</Show>
  </div>
}

export default function Resources(p: { page?: boolean }) {
  if (!p.page) return <InventoryView />
  return <div class="catalog scroll"><div class="catalog-body fleet">
    <div class="catalog-title"><h1>Secrets &amp; resources</h1></div>
    <p>Inspect available bindings and providers, or preview how removing one would affect runs.
      Values stay on the workers.</p>
    <div class="sheet resource-inventory"><InventoryView /></div>
  </div></div>
}

function InventoryView() {
  const [expanded, expand] = createSignal("")
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  const data = createQuery(() => true, () => request<Inventory>("/api/bindings", { signal: controller.signal }))
  return <Show when={!data.loading} fallback={<p class="fleet-pad" role="status">Loading resources…</p>}>
    <Show when={data.error}><div class="error" role="alert">
      {data.error?.message} <button onClick={() => data.refetch()}>Retry</button>
    </div></Show>
    <Show when={!data.error && data.data} keyed>{inventory => <>
      <List title="Bindings" subject="binding" items={inventory.bindings}
        text={b => [b.name, b.type || "Direct secret", b.provider, b.digest].join(" ")}>
        {b => {
          const count = b.available?.length || 0
          const open = () => expanded() === b.name
          return <>
            <button class="extension-handler" title="Inspect access scope and preview removal"
              aria-expanded={open() ? "true" : "false"} onClick={() => expand(open() ? "" : b.name)}>
              <ChevronRight aria-hidden="true" />
              <strong>{b.name}</strong>
              <span>{b.type || "Direct secret"}{b.provider && ` · ${b.provider}`}</span>
              <small class={count ? "fleet-good" : "fleet-bad"}>
                {count ? `${count} ${count === 1 ? "agent" : "agents"} available` : "Unavailable"}
              </small>
            </button>
            <Show when={open()}><Inspector binding={b} /></Show>
          </>
        }}
      </List>
      <List title="Providers" subject="provider" items={inventory.providers}
        text={v => [v.name, v.extension, v.provider, v.version, v.digest].join(" ")}>
        {v => <div class="binding-provider">
          <strong>{v.name}</strong>
          <span>Extension · {v.extension} · {v.version}</span>
          <span>Provider · {v.provider}</span>
          <p>Digest <code>{v.digest}</code></p>
        </div>}
      </List>
    </>}</Show>
  </Show>
}
