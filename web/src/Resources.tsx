import type { JSX } from "@solidjs/web"
import { createMemo, createSignal, For, onCleanup, Show } from "solid-js"
import {
  ArrowUpRight, Boxes, ChevronRight, History, LockKeyhole, Plug, RefreshCw, Search, Server,
  ShieldCheck, Workflow, X,
} from "@lucide/solid"
import type { AccessState } from "./AdminAccess"
import { AdminStatus, subjectHref, tableFilter } from "./AdminUI"
import { AdminInspector, AdminPage } from "./admin/Layout"
import { grantIndex } from "./admin/rights"
import { permissionsHref } from "./admin/routes"
import { post, short } from "./catalog"
import { agentHref, snapshot, type Response } from "./cluster/types"
import type { RemovalImpact } from "./fleet"
import { Impact } from "./FleetImpact"
import { FleetPager, pageSize } from "./FleetPager"
import { CopyButton, label, request, runHref } from "./model"
import { createQuery } from "./query"
import "./fleet.css"
import "./resources.css"

type Provider = { name: string; extension: string; provider: string; version: string; digest: string }
type Binding = { name: string; type?: string; digest: string; available: string[] | null; provider?: string }
type Inventory = { providers: Provider[] | null; bindings: Binding[] | null }
type Directory = Pick<AccessState, "accounts" | "teams" | "members" | "grants">
const scope = (b: Binding) => (b.type ? "resource:" : "secret:") + b.name
const agents = (b: Binding) => b.available?.length || 0
const bindingHref = (binding: string) => "#@resources?" + new URLSearchParams({ binding })
const providersHref = "#@resources?view=providers"
const providerHref = (provider: string) => `${providersHref}&${new URLSearchParams({ provider })}`

function List<T>(p: {
  title: string; subject: string; items: T[]; text: (item: T) => string; children: (item: T) => JSX.Element
  filter?: ReturnType<typeof tableFilter>; placeholder?: string; tools?: JSX.Element; header?: JSX.Element; empty?: string
}) {
  const filter = p.filter || tableFilter()
  const header = p.header
  const matching = createMemo(() => {
    const q = filter.query().trim().toLowerCase()
    return q ? p.items.filter(row => p.text(row).toLowerCase().includes(q)) : p.items
  })
  const start = () => Math.min(filter.page(), Math.max(0, Math.ceil(matching().length / pageSize) - 1)) * pageSize
  return <section class="rs-list" aria-label={p.title}>
    <Show when={header || p.items.length > pageSize || filter.query()}>
      <div class="admin-tools">
        <label class="search"><Search aria-hidden="true" />
          <input type="search" autocomplete="off" aria-label={`Search ${p.title.toLowerCase()}`} placeholder={p.placeholder || `Search ${p.title.toLowerCase()}…`}
            value={filter.query()} onInput={e => filter.search(e.currentTarget.value)} />
        </label>
        {p.tools}
        <FleetPager count={matching().length} start={start()} move={i => filter.move(i / pageSize)} subject={p.subject} />
      </div>
    </Show>
    <div class={header ? "rs-table" : "rs-items"}>
      <Show when={matching().length} fallback={<p class="missing">{p.items.length
        ? `No matching ${p.title.toLowerCase()}.` : p.empty || `No ${p.subject}s configured.`}</p>}>
        {header}
        <For each={matching().slice(start(), start() + pageSize)}>{p.children}</For>
      </Show>
    </div>
  </section>
}

function InventoryView(p: {
  inventory: Inventory; page: boolean; providers: boolean; selected: string; select: (name: string) => void
}) {
  const all = createMemo(() => p.inventory.bindings || [])
  const filter = tableFilter(), providerFilter = tableFilter()
  const [kind, setKind] = createSignal("")
  const [availability, setAvailability] = createSignal("")
  const counts = createMemo(() => {
    let secrets = 0, backed = 0, unavailable = 0
    for (const b of all()) {
      if (!b.type) {
        secrets++
        if (b.provider) backed++
      }
      if (!agents(b)) unavailable++
    }
    return { secrets, backed, unavailable }
  })
  const filtered = () => !!(kind() || availability() || filter.query())
  const rows = createMemo(() => {
    const type = kind(), state = availability()
    if (!type && !state) return all()
    return all().filter(b => (!type || type === (b.type ? "resource" : "secret")) &&
      (!state || state === (agents(b) ? "available" : "unavailable")))
  })
  function choose(type = "", state = "") {
    setKind(type)
    setAvailability(state)
    filter.move(0)
  }
  function clear() {
    choose()
    filter.search("")
  }
  return <div class="rs-inventory">
    <Show when={!p.providers}>
      <Show when={!p.page}><h2><LockKeyhole />Bindings</h2></Show>
      <List title="Bindings" subject="binding" items={rows()} filter={filter} placeholder="Search name, provider, agent or digest…"
        text={b => [scope(b), b.type || "Direct secret", b.provider, b.digest, b.available?.join(" ")].join(" ")}
        empty={all().length ? "No bindings match these filters." : "No bindings configured."}
        tools={<>
          <select aria-label="Binding kind" value={kind()} onChange={e => choose(e.currentTarget.value, availability())}>
            <option value="">All kinds</option><option value="secret">Secrets</option><option value="resource">Resources</option>
          </select>
          <select aria-label="Availability" value={availability()} onChange={e => choose(kind(), e.currentTarget.value)}>
            <option value="">All availability</option><option value="available">Available</option><option value="unavailable">Unavailable</option>
          </select>
          <Show when={filtered()}><button type="button" class="link" onClick={clear}><X />Clear</button></Show>
        </>}
        header={<div class="rs-head rs-binding"><span>Name</span><span>Type</span><span>Provider</span><span>Availability</span><span>Digest</span></div>}>
        {b => {
          const count = agents(b)
          const open = () => p.selected === b.name
          const Icon = b.type ? Boxes : LockKeyhole
          return <>
            <button type="button" class="rs-row rs-binding" aria-expanded={open() ? "true" : "false"}
              onClick={() => p.select(open() ? "" : b.name)}>
              <span class="rs-name"><Icon /><strong title={b.name}>{b.name}</strong></span>
              <span title={b.type}>{b.type || "Direct secret"}</span>
              <span title={b.provider}>{b.provider || "—"}</span>
              <AdminStatus tone={count ? "green" : "amber"}>{count ? `${count} ${count === 1 ? "agent" : "agents"}` : "Unavailable"}</AdminStatus>
              <code title={b.digest}>{short(b.digest)}</code>
              <ChevronRight aria-hidden="true" />
            </button>
            <Show when={!p.page && open()}>
              <div class="rs-inline"><Metadata binding={b} providers={p.inventory.providers} />
                <Planner binding={b} />
                <a class="link" href={bindingHref(b.name)}>Open binding inspector <ArrowUpRight /></a>
              </div>
            </Show>
          </>
        }}
      </List>
      <Show when={p.page && all().length}>
        <div class="rs-counts" role="group" aria-label="Filter bindings">
          <button aria-pressed={!filtered() ? "true" : "false"} onClick={clear}>
            {all().length} total · {all().length - counts().unavailable} available
          </button>
          <button aria-pressed={kind() === "secret" ? "true" : "false"} onClick={() => choose(kind() === "secret" ? "" : "secret", availability())}>
            Secrets {counts().secrets} · {counts().backed} provider-backed
          </button>
          <button aria-pressed={kind() === "resource" ? "true" : "false"} onClick={() => choose(kind() === "resource" ? "" : "resource", availability())}>
            Resources {all().length - counts().secrets}
          </button>
          <button aria-pressed={availability() === "unavailable" ? "true" : "false"}
            onClick={() => choose(kind(), availability() === "unavailable" ? "" : "unavailable")}>
            Unavailable {counts().unavailable}
          </button>
        </div>
      </Show>
    </Show>
    <Show when={!p.page || p.providers}>
      <Show when={!p.page}><h2><Plug />Providers</h2></Show>
      <List title="Providers" subject="provider" items={p.inventory.providers || []} filter={providerFilter}
        text={v => [v.name, v.extension, v.provider, v.version, v.digest].join(" ")}
        header={<div class="rs-head rs-provider"><span>Name</span><span>Extension</span><span>Provider</span><span>Version</span><span>Digest</span></div>}>
        {v => <div class="rs-provider-row">
          <a class="rs-row rs-provider" href={providerHref(v.name)} aria-current={p.providers && p.selected === v.name ? "true" : undefined}>
            <span class="rs-name"><Plug /><strong title={v.name}>{v.name}</strong></span>
            <span title={v.extension}>{v.extension}</span>
            <span title={v.provider}>{v.provider}</span>
            <span title={v.version}>{v.version}</span>
            <code title={v.digest}>{short(v.digest)}</code>
            <ChevronRight aria-hidden="true" />
          </a>
          <CopyButton what="provider digest" value={v.digest} />
        </div>}
      </List>
    </Show>
  </div>
}

function ProviderInspector(p: { provider: Provider; bindings?: Binding[] | null }) {
  const v = p.provider
  const bindings = createMemo(() => p.bindings?.filter(b => b.provider === v.name) || [])
  return <>
    <dl class="ad-metadata">
      <div><dt>Extension</dt><dd>{v.extension}</dd></div>
      <div><dt>Provider</dt><dd>{v.provider}</dd></div>
      <div><dt>Version</dt><dd>{v.version}</dd></div>
      <div><dt>Digest</dt><dd class="rs-value"><code>{v.digest}</code><CopyButton what="provider digest" value={v.digest} /></dd></div>
    </dl>
    <h2><LockKeyhole />Bindings <small>{bindings().length}</small></h2>
    <List title="Provider bindings" subject="binding" items={bindings()} text={scope} empty="No direct bindings for this provider.">
      {b => <a class="rs-binding-link" href={bindingHref(b.name)}><code>{scope(b)}</code><ChevronRight /></a>}
    </List>
  </>
}

function Metadata(p: { binding: Binding; providers: Provider[] | null }) {
  const b = p.binding
  const provider = p.providers?.find(v => v.name === b.provider)
  return <dl class="ad-metadata">
    <div><dt>Type</dt><dd>{b.type || "Direct secret"}</dd></div>
    <div><dt>Provider</dt><dd>
      <Show when={provider} fallback={b.provider || "No direct provider"}>{v => <>
        <a class="link" href={providerHref(v().name)}>{v().name} <ArrowUpRight /></a>
        <p>{v().extension} · {v().provider} · {v().version}</p>
      </>}</Show>
    </dd></div>
    <div><dt>Scope</dt><dd class="rs-value"><code>{scope(b)}</code><CopyButton what="access scope" value={scope(b)} /></dd></div>
    <div><dt>Digest</dt><dd class="rs-value"><code>{b.digest}</code><CopyButton what="binding digest" value={b.digest} /></dd></div>
  </dl>
}

function Planner(p: { binding: Binding }) {
  const { name, available } = p.binding
  const [selected, select] = createSignal(new Set<string>())
  const [plan, setPlan] = createSignal<{ agents?: string[]; since?: string }>()
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  const impact = createQuery(plan, async req => {
    const result = await post<RemovalImpact & { name: string }>("/api/bindings/plan", { name, ...req }, controller.signal)
    if (result.name !== name) throw new Error("Binding changed. Refresh the inventory before previewing removal.")
    const targets = new Set(req.agents || available)
    const removed = result.removed || []
    const stale = removed.length !== targets.size || removed.some(id => !targets.has(id))
    // The replay only reports removals. Scope the remaining agents to the
    // inspected inventory, and suppress them when the selection has changed.
    const remaining = !stale && req.agents ? available?.filter(id => !targets.has(id)) : undefined
    // Replay also includes standalone jobs with free-form display names.
    const pipelines = result.pipelines?.filter(id => /^[a-zA-Z0-9][\w.-]*\/[a-zA-Z0-9][\w.-]*$/.test(id)) || []
    return { result, stale, remaining, pipelines }
  })
  const preview = () => plan() && !impact.loading && !impact.error ? impact.data : undefined
  function toggle(id: string) {
    const next = new Set(selected())
    next.has(id) ? next.delete(id) : next.add(id)
    select(next)
    setPlan(undefined)
  }
  function submit(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    if (impact.loading || preview()?.stale) return
    const since = String(new FormData(e.currentTarget).get("since") || "").trim()
    setPlan({ agents: selected().size ? [...selected()] : undefined, since: since || undefined })
  }
  return <div class="rs-plan">
    <h2><Server />Available agents <small>{available?.length || 0}</small></h2>
    <Show when={available?.length} fallback={<p>No available agents. You can still check historical usage.</p>}>
      <fieldset disabled={impact.loading || preview()?.stale} aria-label="Limit preview to selected agents">
        <List title="Available agents" subject="agent" items={available!} text={id => id}>
          {id => <div class="rs-agent">
            <label><input type="checkbox" checked={selected().has(id)} onChange={() => toggle(id)} />{id}</label>
            <a class="link" href={agentHref(id)} aria-label={`Inspect agent ${id}`}><ArrowUpRight /></a>
          </div>}
        </List>
      </fieldset>
    </Show>
    <h2><History />History &amp; removal impact</h2>
    <Show when={!preview()?.stale} fallback={<p class="error" role="alert">
      Agent availability changed. Check the simulated agents below and refresh the inventory to choose again.
    </p>}>
      <form onSubmit={submit} onInput={() => setPlan(undefined)}>
        <Show when={available?.length}>
          <p>Simulate removal on <strong>{selected().size
            ? `${selected().size} selected ${selected().size === 1 ? "agent" : "agents"}` : "all available agents"}</strong>. No agents will change.{" "}
            <Show when={selected().size}>
              <button type="button" class="link" disabled={impact.loading}
                onClick={() => { select(new Set<string>()); setPlan(undefined) }}>Clear selection</button>
            </Show>
          </p>
        </Show>
        <div class="rs-window">
          <label>History window<input name="since" value="24h" placeholder="24h" disabled={impact.loading} /></label>
          <button class="primary" disabled={impact.loading}>{impact.loading ? "Simulating…" : available?.length ? "Preview removal" : "Check history"}</button>
        </div>
      </form>
    </Show>
    <Show when={plan() && impact.error}><div class="error" role="alert">{impact.error?.message}</div></Show>
    <Show when={preview()} keyed>{data => <>
      <Show when={data.remaining?.length}>
        <p class="rs-remaining">Agents still providing this binding in the scanned inventory:</p>
        <List title="Remaining agents" subject="agent" items={data.remaining!} text={id => id}>
          {id => <a class="rs-agent link" href={agentHref(id)}>{id}<ArrowUpRight /></a>}
        </List>
      </Show>
      <div class="fleet"><Impact result={data.result} subject="binding" /></div>
      <Show when={data.pipelines.length}>
        <details class="rs-pipelines">
          <summary>Open a historical pipeline</summary>
          <List title="Historical pipelines" subject="pipeline" items={data.pipelines} text={id => id}>
            {id => <a class="rs-binding-link" href={"#@pipelines/" + id}>{id}<ArrowUpRight /></a>}
          </List>
        </details>
      </Show>
    </>}</Show>
  </div>
}

// Limit the grant index to this binding before expanding team memberships.
function authorized(state: Directory, target: string) {
  const grants = (state.grants || []).filter(g => g.role === "use" && g.scope === target || g.role === "admin" && g.scope === "*")
  const sources = grantIndex({ grants, members: state.members })
  const rows: { name: string; via: string }[] = []
  function add(name: string) {
    const rules = sources(name)
    if (!rules.length) return
    const reason = rules.map(g => `${g.role === "admin" ? "Admin" : "Use"}${g.subject === name ? "" : ` via ${g.subject}`}`)
    rows.push({ name, via: reason.join(", ") })
  }
  add("system:automation")
  for (const team of state.teams || []) add(team)
  for (const account of state.accounts || []) if (!account.disabled) add(account.name)
  return rows
}

// Share one directory and scheduler read when moving between bindings.
// Closing the inspector or refreshing inventory invalidates both snapshots.
function related(open: () => boolean, managed: () => boolean, signal: AbortSignal) {
  const access = createQuery(() => open() && managed(), async () => {
    const { accounts, teams, members, grants } = await request<Directory>("/api/access", { signal })
    return { accounts, teams, members, grants }
  })
  const assigned = createQuery(open, async () => {
    const data = snapshot(await request<Response>("/api/cluster?view=queues", { signal }))
    return data.active.filter(w => w.options.bindings?.length)
  })
  return { access, assigned }
}

function BindingInspector(p: {
  binding: Binding; providers: Provider[] | null; managed?: boolean; related: ReturnType<typeof related>
}) {
  const { access, assigned } = p.related
  const target = scope(p.binding)
  const identities = createMemo(() => !access.error && access.data ? authorized(access.data, target) : undefined)
  const work = createMemo(() => !assigned.error && assigned.data?.filter(w =>
    w.options.bindings?.some(b => b.name === p.binding.name && (b.type || "") === (p.binding.type || ""))))
  return <>
    <Metadata binding={p.binding} providers={p.providers} />
    <Planner binding={p.binding} />
    <h2><Workflow />Assigned steps</h2>
    <Show when={assigned.loading}><p role="status">Loading assigned steps…</p></Show>
    <Show when={assigned.error}><div class="error" role="alert">{assigned.error?.message} <button onClick={() => assigned.refetch()}>Retry</button></div></Show>
    <Show when={work()}>{rows =>
      <List title="Assigned steps" subject="step" items={rows()} text={w => `${w.pipeline} ${w.step} ${w.run} ${w.agent}`}
        empty="No currently assigned steps request this binding.">{w =>
        <div class="rs-assignment">
          <a class="link" href={runHref(w.run, w.invocation)}>{w.pipeline || w.run} / {w.step} <ArrowUpRight /></a>
          <p>{label(w.state)} · <Show when={w.agent}>{id => <><a href={agentHref(id())}>{id()}</a> · </>}</Show>Attempt {w.attempt}</p>
        </div>
      }</List>
    }</Show>
    <h2><ShieldCheck />Authorized identities</h2>
    <Show when={p.managed} fallback={<p>Administrator access in trusted local mode.</p>}>
      <p>Enabled identities and teams with a use or administrator grant.</p>
      <Show when={access.loading}><p role="status">Loading permissions…</p></Show>
      <Show when={access.error}><div class="error" role="alert">{access.error?.message} <button onClick={() => access.refetch()}>Retry</button></div></Show>
      <Show when={identities()}>{rows =>
        <List title="Authorized identities" subject="identity" items={rows()} text={row => `${row.name} ${row.via}`}
          empty="No matching account or team grants.">{row =>
          <div class="rs-grant">
            <a class="link" href={row.name === "system:automation" ? permissionsHref("grants", row.name) : subjectHref(row.name)}>{row.name}</a>
            <span>{row.via}</span>
          </div>
        }</List>
      }</Show>
    </Show>
    <a class="launch-link rs-history" href={"#@access/audit?" + new URLSearchParams({ target })}>
      <History />View scope in audit log
    </a>
  </>
}

export default function Resources(p: { hash?: string; managed?: boolean }) {
  const page = p.hash !== undefined
  const [inline, select] = createSignal("")
  const params = createMemo(() => new URLSearchParams(p.hash?.split("?", 2)[1]))
  const providers = createMemo(() => params().get("view") === "providers" || params().has("provider"))
  const name = createMemo(() => page ? params().get(providers() ? "provider" : "binding") || "" : inline())
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  const data = createQuery(() => true, () => request<Inventory>("/api/bindings", { signal: controller.signal }))
  const inventory = () => !data.error ? data.data : undefined
  const close = () => location.replace(providers() ? providersHref : "#@resources")
  function choose(value: string) {
    if (!page) select(value)
    else if (value) location.hash = bindingHref(value)
    else close()
  }
  function Content() {
    return <>
      <Show when={data.loading && !inventory()}><p role="status">Loading resources…</p></Show>
      <Show when={data.error}><div class="error" role="alert">
        {data.error?.message} <button onClick={() => data.refetch()}>Retry</button>
      </div></Show>
      <Show when={inventory()}>{result =>
        <InventoryView inventory={result()} page={page} providers={providers()} selected={name()} select={choose} />
      }</Show>
    </>
  }
  if (!page) return <Content />
  const open = createMemo(() => !data.loading && inventory() && name() ? `${providers() ? "provider" : "binding"}:${name()}` : "")
  const binding = createMemo(() => !providers() && !!open() && inventory()?.bindings?.find(b => b.name === name()))
  const provider = createMemo(() => providers() && !!open() && inventory()?.providers?.find(v => v.name === name()))
  const details = related(() => !!binding(), () => !!p.managed, controller.signal)
  return <AdminPage title="Secrets &amp; resources"
    actions={<>
      <Show when={p.managed}>
        <a class="launch-link header-action" href={permissionsHref("explorer")} title="Permissions" aria-label="Permissions">
          <ShieldCheck /><span>Permissions</span>
        </a>
      </Show>
      <button class="icon" title="Refresh" aria-label="Refresh" disabled={data.loading} onClick={() => data.refetch()}>
        <RefreshCw class={data.loading ? "spin" : ""} />
      </button>
    </>}
    tabs={<nav class="subnav" aria-label="Resource inventory">
      <a href="#@resources" aria-current={!providers() ? "page" : undefined}>Bindings</a>
      <a href={providersHref} aria-current={providers() ? "page" : undefined}>Providers</a>
    </nav>}
    inspector={<AdminInspector open={open()} title={name()} icon={providers() ? Plug : LockKeyhole} close={close}>
      <Show when={providers()} fallback={
        <Show when={binding()} keyed fallback={<p role="status">This binding is no longer configured.</p>}>{b =>
          <BindingInspector binding={b} providers={inventory()?.providers || null} managed={p.managed} related={details} />
        }</Show>
      }>
        <Show when={provider()} keyed fallback={<p role="status">This provider is no longer configured.</p>}>{v =>
          <ProviderInspector provider={v} bindings={inventory()?.bindings} />
        }</Show>
      </Show>
    </AdminInspector>}>
    <p class="rs-intro">Inspect binding metadata and preview removal. Secret values stay on the workers.</p>
    <Content />
  </AdminPage>
}
