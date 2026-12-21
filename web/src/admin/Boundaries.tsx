import { createMemo, createSignal, For, Show } from "solid-js"
import { Bot, Folder, Plus, Server, SquareDashed, Workflow } from "@lucide/solid"
import type { AccessState, Boundary, Editor } from "../AdminAccess"
import { AdminStatus, AdminTable, Choice, EditorError, fields, Suggestions, tableFilter, type Submission } from "../AdminUI"
import { key, short } from "../catalog"
import { CopyButton } from "../model"
import { AdminInspector } from "./Layout"
import { pinStatus } from "./permissions"
import { Limits, PermissionPage, scopes, Subject, summary } from "./PermissionUI"
import { boundaryHref } from "./routes"

function Binding(p: { state: AccessState; original?: Boundary; current?: string }) {
  const [runAs, setRunAs] = createSignal(() => p.original?.runAs || "")
  const [revision, setRevision] = createSignal(() => p.original?.revision || "")
  const services = createMemo(() => p.state.accounts.filter(a => a.name.startsWith("service:")))
  const disabled = createMemo(() => new Set(services().filter(a => a.disabled).map(a => a.name)))
  const status = () => pinStatus(revision(), p.current)
  return <>
    <h3><Bot />Execution identity</h3>
    <div class="form-pair">
      <Choice label="Run as" name="runAs" placeholder="Caller" optional value={runAs()} change={setRunAs}
        options={services().map(a => a.name)} disabled={new Set([...disabled()].filter(name => name !== p.original?.runAs))} />
      <Show when={runAs()}>
        <label>Exact revision
          <input required name="revision" value={revision()} pattern="[0-9a-f]{64}" spellcheck={false}
            placeholder="64 lowercase hexadecimal characters" onInput={e => setRevision(e.currentTarget.value)} />
        </label>
      </Show>
    </div>
    <Show when={disabled().has(runAs())}>
      <p class="access-danger">This service account is disabled. Choose a different identity or enable the account before running.</p>
    </Show>
    <Show when={runAs()} fallback={<p class="hint">Select a service account to delegate execution of one exact revision.</p>}>
      <p>Only this revision may use the service account.{" "}
        <Show when={p.current}>{current =>
          <button class="link" type="button" title={current()} onClick={() => setRevision(current())}>Use current · {short(current())}</button>
        }</Show>
      </p>
      <Show when={status()}><p role="status" class={status() === "Revision mismatch" ? "access-danger" : ""}>
        {status()}{status() === "Revision mismatch" && " · Launches will be blocked until the execution pin matches the current revision."}
      </p></Show>
    </Show>
  </>
}

const parseList = (value: string) => value.split(",").map(id => id.trim()).filter(Boolean)

// Keep free text for future or unregistered workers. Limit checkbox mounts
// independently of the size of the fleet.
function Allowed(p: { field: string; label: string; value: string; options: string[]; change: (value: string) => void }) {
  const [query, search] = createSignal("")
  const checked = createMemo(() => new Set(parseList(p.value)))
  const options = createMemo(() => {
    const term = query().toLowerCase().trim()
    const matches: string[] = []
    for (const id of p.options) {
      if (!term || id.toLowerCase().includes(term)) matches.push(id)
      if (matches.length === 13) break
    }
    return matches
  })
  function toggle(id: string, value: boolean) {
    const next = new Set(checked())
    if (value) next.add(id)
    else next.delete(id)
    p.change([...next].join(", "))
  }
  return <fieldset class="ap-allowed" aria-label={p.label}>
    <label>{p.label}
      <input name={p.field} value={p.value} onInput={e => p.change(e.currentTarget.value)}
        placeholder={`Any ${p.field}`} spellcheck={false} autocomplete="off" />
    </label>
    <Show when={p.options.length > 12}>
      <input type="search" aria-label={`Find ${p.field}`} placeholder={`Find ${p.field}…`}
        value={query()} onInput={e => search(e.currentTarget.value)}
        onKeyDown={e => { if (e.key === "Enter") e.preventDefault() }} />
    </Show>
    <div class="ap-checks">
      <For each={options().slice(0, 12)}>{id =>
        <label><input type="checkbox" checked={checked().has(id)} onChange={e => toggle(id, e.currentTarget.checked)} />
          {id}</label>
      }</For>
    </div>
    <Show when={options().length > 12}><p class="hint">Showing the first 12. Search to narrow the list.</p></Show>
    <Show when={query() && !options().length}><p role="status">No matching {p.field}.</p></Show>
  </fieldset>
}

function BoundaryFields(p: { state: AccessState; scope: string; project?: Boundary; original?: Boundary; current?: string }) {
  const [pools, setPools] = createSignal(p.original?.pools?.join(", ") || "")
  const [agents, setAgents] = createSignal(p.original?.agents?.join(", ") || "")
  const pipeline = p.scope.includes("/")
  const draft = createMemo(() => ({ scope: p.scope, pools: parseList(pools()), agents: parseList(agents()) }))
  const knownPools = createMemo(() => [...new Set(p.state.agents?.map(a => a.pool))].sort())
  const knownAgents = createMemo(() => p.state.agents?.map(a => a.id) || [])
  return <>
    <p class="hint">Select workers or enter comma-separated names. A blank list adds no restriction.
      The execution account needs <code>use</code> on the agent or its pool. Saving replaces this scope’s boundary.</p>
    <Allowed field="pools" label="Allowed pools" value={pools()} change={setPools} options={knownPools()} />
    <Allowed field="agents" label="Allowed agents" value={agents()} change={setAgents} options={knownAgents()} />
    <Limits scope={p.scope} state={p.state} project={pipeline ? p.project : draft()} pipeline={pipeline ? draft() : undefined} />
    <Show when={pipeline}>
      <Binding state={p.state} original={p.original} current={p.current} />
    </Show>
  </>
}

export function Boundaries(p: Editor) {
  const rows = createMemo(() => p.state.boundaries || [])
  const boundaries = createMemo(() => new Map(rows().map(b => [b.scope, b])))
  const current = createMemo(() => new Map(p.catalog?.pipelines.map(pipe => [key(pipe), pipe.current])))
  const available = createMemo(() => [...new Set([...scopes(p.catalog), ...boundaries().keys()])])
  const disabled = createMemo(() => new Set(p.state.accounts.filter(a => a.disabled).map(a => a.name)))
  const status = (b: Boundary) => pinStatus(b.revision, current().get(b.scope))
  const inactive = (b: Boundary) => !!b.runAs && disabled().has(b.runAs)
  const [editing, edit] = createSignal<string | undefined>(p.scope || undefined)
  const [selected, select] = createSignal("")
  const filter = tableFilter()
  const filters = [
    { label: "Projects", match: (b: Boundary) => !b.scope.includes("/") },
    { label: "Pipelines", match: (b: Boundary) => b.scope.includes("/") },
    { label: "Delegated", match: (b: Boundary) => !!b.runAs },
    { label: "Pin mismatches", match: (b: Boundary) => status(b) === "Revision mismatch" },
    { label: "Blocked pins", match: (b: Boundary) => inactive(b) || status(b) === "Revision mismatch" },
  ]
  const visible = createMemo(() => {
    const match = filters.find(f => f.label === selected())?.match
    return match ? rows().filter(match) : rows()
  })
  function open(scope?: string) {
    p.dismiss()
    edit(scope)
  }
  function save(e: Submission) {
    const data = fields(e)
    const id = data.scope.trim()
    if (!id) return
    if ((data.runAs || boundaries().get(id)?.runAs) &&
      !confirm(`Set ${id} to run as ${data.runAs || "the caller"}${data.runAs ? " at revision " + data.revision : ""}?`)) return
    p.save("boundary", {
      scope: id, pools: parseList(data.pools), agents: parseList(data.agents),
      runAs: data.runAs || undefined, revision: data.runAs ? data.revision : undefined,
    }, () => edit(undefined))
  }
  function clear(b: Boundary, fromEditor = false) {
    if (confirm(`Clear the boundary for ${b.scope}?${b.runAs ? " Runs will use the caller instead of " + b.runAs + "." : ""} Other applicable restrictions remain in effect.`)) {
      p.save("clear-boundary", { scope: b.scope }, () => {
        if (fromEditor || editing() === b.scope) edit(undefined)
      })
    }
  }
  function BoundaryForm() {
    const [scope, setScope] = createSignal(editing() || "")
    return <form class="ap-editor" onSubmit={save} onInput={p.dismiss}>
      <label>Project or pipeline
        <input name="scope" list="boundary-scopes" value={scope()} placeholder="project or project/pipeline"
          required spellcheck={false} autocomplete="off" onInput={e => setScope(e.currentTarget.value)} />
        <Suggestions id="boundary-scopes" options={available()} query={scope()} />
      </label>
      <Show when={scope().trim()} keyed>{id => <>
        <BoundaryFields scope={id} state={p.state} project={boundaries().get(id.split("/")[0])}
          original={boundaries().get(id)} current={current().get(id)} />
      </>}</Show>
      <div class="form-end">
        <Show when={boundaries().get(scope().trim())}>{b =>
          <button type="button" class="access-danger" disabled={p.busy} onClick={() => clear(b(), true)}>Clear boundary</button>
        }</Show>
        <button type="button" disabled={p.busy} onClick={() => open()}>Cancel</button>
        <button type="submit" class="primary" disabled={!scope().trim() || p.busy}>Save boundary</button>
      </div>
    </form>
  }
  return <PermissionPage view="boundaries" actions={<>
    <a class="launch-link header-action" href="#@cluster" title="Agents &amp; pools" aria-label="Agents &amp; pools">
      <Server /><span>Agents &amp; pools</span>
    </a>
    <button class="primary header-action" title="Add boundary" aria-label="Add boundary" onClick={() => open("")}>
      <Plus /><span>Add boundary</span>
    </button>
  </>} inspector={
    <AdminInspector open={editing() === undefined ? "" : `edit:${editing()}`}
      title={boundaries().has(editing() || "") ? "Edit boundary" : "Add boundary"} icon={SquareDashed} close={() => open()}>
      <EditorError error={p.error} dismiss={p.dismiss} />
      <BoundaryForm />
    </AdminInspector>
  }>
    <p>Project and pipeline limits intersect, even for admins. Every nonempty list must match.
      Service accounts can run only the exact revision pinned here.</p>
    <div class="ad-list ap-boundaries">
      <AdminTable label="Execution boundaries" unit="execution boundary" rows={visible()} filter={filter}
        searchText={b => [b.scope, b.pools, b.agents, b.runAs || "Caller", b.revision, status(b), inactive(b) ? "Disabled" : ""].join(" ")}
        columns={["Scope", "Pools", "Agents", "Run as", "Revision pin", "Actions"]}
        placeholder="Search scopes, agents or accounts…" clear={selected() ? () => select("") : undefined}
        tools={<select aria-label="Boundary type" value={selected()} onChange={e => { select(e.currentTarget.value); filter.move(0) }}>
          <option value="">All boundaries</option>
          <For each={filters}>{item =>
            <option value={item.label}>{item.label} ({rows().reduce((n, b) => n + Number(item.match(b)), 0)})</option>
          }</For>
        </select>}
        empty={selected() ? "No boundaries in this group." : "No execution boundaries."}>{b => <>
        <td><a class="ad-open" href={boundaryHref(b.scope)} aria-current={editing() === b.scope ? "page" : undefined}
          onClick={e => { if (location.hash === e.currentTarget.hash) open(b.scope) }}>
          {b.scope.includes("/") ? <Workflow /> : <Folder />}{b.scope}
        </a></td>
        <td data-label="Pools">{summary(b.pools)}</td><td data-label="Agents">{summary(b.agents)}</td>
        <td data-label="Run as"><Show when={b.runAs} fallback="Caller">{name => <Subject name={name()} />}</Show>
          <Show when={inactive(b)}><AdminStatus tone="red">Disabled</AdminStatus></Show>
        </td>
        <td data-label="Revision"><Show when={b.revision} fallback="—">{rev => <>
          <AdminStatus tone={status(b) === "Current revision" ? "green" : "amber"}>{status(b)}</AdminStatus>
          <div class="hash" title={rev()}>{short(rev())}<CopyButton what="revision" value={rev()} /></div>
        </>}</Show></td>
        <td class="ad-actions-cell"><div class="access-actions">
          <button aria-label={`Edit boundary for ${b.scope}`} onClick={() => open(b.scope)}>Edit</button>
          <button class="access-danger" aria-label={`Clear boundary for ${b.scope}`} disabled={p.busy} onClick={() => clear(b)}>Clear</button>
        </div></td>
      </>}</AdminTable>
    </div>
  </PermissionPage>
}
