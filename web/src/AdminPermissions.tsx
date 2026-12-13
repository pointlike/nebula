import { createMemo, createSignal, For, Show } from "solid-js"
import { KeyRound, ShieldCheck } from "@lucide/solid"
import type { AccessState, Boundary, Editor } from "./AdminAccess"
import { AdminTable, Choice, fields, subjectHref, Suggestions, type Submission } from "./AdminUI"
import { key, short, type Catalog } from "./catalog"
import { DataTable } from "./InsightUI"
import { CopyButton, request } from "./model"
import { createQuery } from "./query"
import type { Grant } from "./session"

function scopes(catalog?: Catalog) {
  return [...new Set(catalog?.pipelines.flatMap(pipe => [pipe.project, key(pipe)]))]
}

// Keep the picker, scope guidance and reference table in sync with internal/access/policy.go.
const catalogScope = "*, project or project/pipeline"
const agentScope = "pool:NAME or agent:ID"
const roles = [
  { group: "Pipelines", scope: catalogScope, items: [
    ["viewer", "View catalog metadata and run history."],
    ["runner", "Viewer + launch the current revision."],
    ["operator", "Runner + cancel and resume runs."],
    ["maintainer", "Operator + change operational defaults and pipeline state."],
  ] },
  { group: "Sensitive capabilities", scope: catalogScope, sensitive: true, items: [
    ["logs", "View the pipeline and read run logs."],
    ["previews", "View the pipeline and inspect data previews."],
    ["artifacts", "View the pipeline and download exported artifacts."],
    ["signal", "View the pipeline and send signals to runs."],
    ["publish", "View the pipeline, read source and publish definitions."],
  ] },
  { group: "Agents, pools & bindings", scope: agentScope, agents: true, items: [
    ["view", "See an agent or all agents in a pool."],
    ["use", "View and run on agents, or use an exact named binding."],
    ["manage", "View, drain and resume agents. Does not grant execution."],
  ] },
  { group: "Instance", scope: "*", sensitive: true, items: [
    ["admin", "Full control of this instance, including accounts and credentials."],
  ] },
]
const matrix = roles.flatMap(group => group.items.map(([role, description]) => ({
  role, description, scope: role === "use" ? `${agentScope}, secret:NAME or resource:NAME` : group.scope,
  agents: group.agents, sensitive: group.sensitive,
})))

function RoleGuide() {
  return <section class="sheet admin-guide">
    <p>Direct and team grants add up. A grant on <code>*</code> covers all projects; a project grant covers all its pipelines.
      A narrower grant never takes access away.</p>
    <details>
      <summary>Permission matrix</summary>
      <DataTable label="Pipeline roles" columns={["Role", "View", "Launch", "Cancel & resume", "Change settings"]} rows={roles[0].items}>{role => <>
        <td><code>{role[0]}</code></td>
        <td data-label="View">Yes</td>
        <td data-label="Launch">{role[0] !== "viewer" ? "Yes" : "—"}</td>
        <td data-label="Operate">{role[0] === "operator" || role[0] === "maintainer" ? "Yes" : "—"}</td>
        <td data-label="Settings">{role[0] === "maintainer" ? "Yes" : "—"}</td>
      </>}</DataTable>
      <p>Logs, previews, artifacts, signals and publishing each need a separate role, even for maintainers.
        On service-bound pipelines only admins can change settings or publish.</p>
      <DataTable label="Additional permissions" columns={["Role", "Scope", "Effective permissions"]} rows={matrix.slice(roles[0].items.length)}>{r => <>
        <td><code>{r.role}</code></td>
        <td data-label="Scope"><code>{r.scope}</code></td>
        <td data-label="Permissions">{r.description}</td>
      </>}</DataTable>
      <p>The execution account needs <code>use</code> on eligible agents and any requested secrets or resources.
        Resource access includes nested credentials. Execution boundaries apply even to admins.</p>
    </details>
  </section>
}

export function sensitiveGrant(role: string, scope: string) {
  return matrix.find(r => r.role === role)?.sensitive || role === "use" && /^(secret|resource):/.test(scope)
}

export function confirmGrant(subject: string, role: string, scope: string) {
  const grant = matrix.find(r => r.role === role)
  if (!grant || !sensitiveGrant(role, scope)) return true
  return confirm(`Grant ${role} on ${scope} to ${subject}? ${grant.description}`)
}

export function GrantFields(p: {
  state: AccessState; catalog?: Catalog; role: string; change: (role: string) => void; optional?: boolean
}) {
  const selected = createMemo(() => matrix.find(r => r.role === p.role))
  const agent = createMemo(() => selected()?.agents)
  const choices = createMemo(() => agent()
    ? [...new Set(p.state.agents?.flatMap(a => [`pool:${a.pool}`, `agent:${a.id}`]))]
    : ["*", ...scopes(p.catalog)])
  const [scope, setScope] = createSignal("")
  function change(role: string) {
    if (selected()?.scope !== matrix.find(r => r.role === role)?.scope) setScope("")
    p.change(role)
  }
  return <>
    <div class="form-pair">
      <label>{p.optional ? "Initial role (optional)" : "Role"}
        <select name={p.role ? "role" : undefined} value={p.role} onChange={e => change(e.currentTarget.value)}>
          <Show when={p.optional}><option value="">No initial grant</option></Show>
          <For each={roles}>{group => <optgroup label={group.group}>
            <For each={group.items}>{([role]) => <option value={role}>{role}</option>}</For>
          </optgroup>}</For>
        </select>
      </label>
      <Show when={selected()}>{grant =>
        <label>Scope
          <Show when={p.role !== "admin"} fallback={<input name="scope" value="*" readonly aria-describedby="grant-hint" />}>
            <input name="scope" list="grant-scopes" required placeholder={grant().scope} value={scope()}
              spellcheck={false} autocomplete="off" aria-describedby="grant-hint" onInput={e => setScope(e.currentTarget.value)} />
            <Suggestions id="grant-scopes" options={choices()} query={scope()} />
          </Show>
        </label>
      }</Show>
    </div>
    <Show when={selected()}>{grant =>
      <p id="grant-hint" class={grant().sensitive ? "access-danger" : "hint"}>
        {grant().description} Scope: <code>{grant().scope}</code>.
      </p>
    }</Show>
  </>
}

type Check = {
  actions: string[]; teams: string[]; revision: string; runAs: string; agents: string[]; reason: string
}

function CheckAccess(p: { state: AccessState; catalog?: Catalog; subject: string }) {
  const accounts = createMemo(() => [...p.state.accounts.map(a => a.name), "system:runner", "system:automation"])
  const disabled = createMemo(() => new Set(p.state.accounts.filter(a => a.disabled).map(a => a.name)))
  const pipelines = createMemo(() => p.catalog?.pipelines.map(key) || [])
  const [name, setName] = createSignal(() => accounts().includes(p.subject) && !disabled().has(p.subject) ? p.subject : "")
  const [scope, setScope] = createSignal("")
  const check = createQuery(
    () => !!name() && !!scope() && accounts().includes(name()) && !disabled().has(name()) && pipelines().includes(scope())
      && new URLSearchParams({ name: name(), scope: scope() }),
    q => request<Check>(`/api/access/effective?${q}`))
  return <>
    <h2><ShieldCheck />Check effective access</h2>
    <section class="sheet access-check">
      <div class="form-pair">
        <Choice label="Account" name="name" placeholder="Choose an account" options={accounts()} disabled={disabled()} value={name()} change={setName} />
        <Choice label="Pipeline" name="scope" placeholder="Choose a pipeline" options={pipelines()} value={scope()} change={setScope} />
      </div>
      <Show when={!pipelines().length}><p>{p.catalog ? "No pipelines to check." : "Pipeline catalog unavailable."}</p></Show>
      <Show when={check.loading}><p role="status">Checking access…</p></Show>
      <Show when={check.error}><div class="error" role="alert">{check.error?.message} <button onClick={() => check.refetch()}>Retry</button></div></Show>
      <Show when={!check.loading && !check.error && check.data}>{result => <div role="status">
        <strong class={result().reason ? "access-danger" : ""}>{result().reason || `Permitted agents: ${result().agents.join(", ")}`}</strong>
        <p>Teams: {result().teams.join(", ") || "None"}</p>
        <p>Pipeline actions: {result().actions.join(", ") || "None"}</p>
        <p>Run as <strong>{result().runAs}</strong> · Revision {short(result().revision)}</p>
        <p class="hint">Placement also depends on step requirements and available capacity.</p>
      </div>}</Show>
    </section>
  </>
}

export function Grants(p: Editor) {
  const initial = new URLSearchParams(p.hash.split("?")[1]).get("subject") || ""
  const [subject, setSubject] = createSignal(initial)
  const [role, setRole] = createSignal(initial === "system:automation" ? "use" : "viewer")
  const subjects = createMemo(() => [...p.state.accounts.map(a => a.name), ...(p.state.teams || []),
    "system:automation"])
  function grant(e: Submission) {
    const data = fields(e)
    data.scope = data.scope.trim()
    if (confirmGrant(data.subject, data.role, data.scope)) p.save("grant", data)
  }
  function revoke(g: Grant) {
    if (confirm(`Revoke ${g.role} on ${g.scope} from ${g.subject}? Other grants may still provide access.`)) p.save("revoke", g)
  }
  return <>
    <RoleGuide />
    <h2><KeyRound />Grant access</h2>
    <form class="sheet admin-grant" onSubmit={grant} onInput={p.dismiss}>
      <Choice label="Subject" name="subject" placeholder="Choose an account or team" options={subjects()} value={subject()} change={name => {
        setSubject(name)
        if (name === "system:automation") setRole("use")
      }} />
      <GrantFields state={p.state} catalog={p.catalog} role={role()} change={value => {
        if (value !== "use" && subject() === "system:automation") setSubject("")
        setRole(value)
      }} />
      <button class="primary" type="submit" disabled={p.busy}>{role() === "admin" ? "Grant admin access" : "Grant access"}</button>
    </form>
    <CheckAccess state={p.state} catalog={p.catalog} subject={initial} />
    <h2>Current grants</h2>
    <AdminTable label="Grants" rows={p.state.grants || []} columns={["Subject", "Role", "Scope", "Action"]} empty="No grants yet."
      placeholder="Search subject, role or scope…" searchText={g => `${g.subject} ${g.role} ${g.scope}`}>{g => <>
      <td><Show when={!g.subject.startsWith("system:")} fallback={g.subject}><a class="link" href={subjectHref(g.subject)}>{g.subject}</a></Show></td>
      <td data-label="Role">{g.role}</td><td data-label="Scope"><code>{g.scope}</code></td>
      <td><button class="access-danger" aria-label={`Revoke ${g.role} on ${g.scope} from ${g.subject}`}
        disabled={p.busy} onClick={() => revoke(g)}>Revoke</button></td>
    </>}</AdminTable>
  </>
}

function Binding(p: { state: AccessState; original?: Boundary; current?: string }) {
  const [runAs, setRunAs] = createSignal(() => p.original?.runAs || "")
  const [revision, setRevision] = createSignal(() => p.original?.revision || "")
  const services = createMemo(() => p.state.accounts.filter(a => a.name.startsWith("service:")))
  const disabled = createMemo(() => new Set(services().filter(a => a.disabled).map(a => a.name)))
  return <>
    <Choice label="Run as" name="runAs" placeholder="Caller" optional value={runAs()} change={setRunAs}
      options={services().map(a => a.name)} disabled={new Set([...disabled()].filter(name => name !== p.original?.runAs))} />
    <Show when={disabled().has(runAs())}>
      <p class="access-danger">This service account is disabled. Choose a different identity or enable the account before running.</p>
    </Show>
    <Show when={runAs()}>
      <label>Exact revision
        <input required name="revision" value={revision()} pattern="[0-9a-f]{64}" spellcheck={false}
          placeholder="64 lowercase hexadecimal characters" onInput={e => setRevision(e.currentTarget.value)} />
      </label>
      <p class="binding-hint">Only this revision may use the service account.{" "}
        <Show when={p.current}>{current =>
          <button class="link" type="button" title={current()} onClick={() => setRevision(current())}>Use current · {short(current())}</button>
        }</Show>
      </p>
    </Show>
  </>
}

export function Boundaries(p: Editor) {
  const [scope, setScope] = createSignal(() => p.scope)
  const boundaries = createMemo(() => new Map((p.state.boundaries || []).map(b => [b.scope, b])))
  const current = createMemo(() => new Map(p.catalog?.pipelines.map(pipe => [key(pipe), pipe.current])))
  const available = createMemo(() => [...new Set([...scopes(p.catalog), ...boundaries().keys()])])
  let input!: HTMLInputElement
  function save(e: Submission) {
    const data = fields(e)
    const list = (value: string) => value.split(",").map(id => id.trim()).filter(Boolean)
    if (!data.scope.trim()) return
    if ((data.runAs || boundaries().get(data.scope.trim())?.runAs) &&
      !confirm(`Set ${data.scope.trim()} to run as ${data.runAs || "the caller"}${data.runAs ? " at revision " + data.revision : ""}?`)) return
    p.save("boundary", {
      scope: data.scope.trim(), pools: list(data.pools), agents: list(data.agents),
      runAs: data.runAs || undefined, revision: data.runAs ? data.revision : undefined,
    }, () => setScope(""))
  }
  return <>
    <p>Project and pipeline restrictions intersect. Each nonempty list must match, and the execution account needs permission to use the agent.</p>
    <form class="sheet" onSubmit={save} onInput={p.dismiss}>
      <label>Project or pipeline
        <input name="scope" list="boundary-scopes" ref={input} value={scope()} placeholder="project or project/pipeline"
          required onInput={e => setScope(e.currentTarget.value)} />
        <Suggestions id="boundary-scopes" options={available()} query={scope()} />
      </label>
      <Show when={scope().trim()} keyed>{id => {
        const original = boundaries().get(id)
        const project = boundaries().get(id.split("/")[0])
        return <>
          <Show when={id.includes("/") && project}>{parent =>
            <p>Project restrictions · Pools: {parent().pools?.join(", ") || "Any"} · Agents: {parent().agents?.join(", ") || "Any"}</p>
          }</Show>
          <div class="form-pair">
            <label>Allowed pools<input name="pools" value={original?.pools?.join(", ") || ""} placeholder="gpu, build" /></label>
            <label>Allowed agents<input name="agents" value={original?.agents?.join(", ") || ""} placeholder="gpu-01, gpu-02" /></label>
          </div>
          <p>Enter comma-separated names. A blank list adds no restriction. <a class="link" href="#@cluster">View agents and pools</a></p>
          <Show when={id.includes("/")}>
            <Binding state={p.state} original={original} current={current().get(id)} />
          </Show>
          <div class="form-end">
            <button type="button" onClick={() => setScope("")}>Cancel</button>
            <button type="submit" class="primary" disabled={p.busy}>Save boundary</button>
          </div>
        </>
      }}</Show>
    </form>
    <AdminTable label="Execution boundaries" rows={p.state.boundaries || []}
      searchText={b => [b.scope, b.pools, b.agents, b.runAs || "Caller", b.revision].join(" ")}
      columns={["Scope", "Pools", "Agents", "Run as", "Revision", "Actions"]} empty="No execution boundaries.">{b => <>
      <td>{b.scope}</td><td data-label="Pools">{b.pools?.join(", ") || "Any"}</td><td data-label="Agents">{b.agents?.join(", ") || "Any"}</td>
      <td data-label="Run as">{b.runAs || "Caller"}</td>
      <td data-label="Revision"><Show when={b.revision} fallback="—">{rev =>
        <span class="hash" title={rev()}>{short(rev())}<CopyButton what="revision" value={rev()} /></span>
      }</Show></td>
      <td><div class="access-actions">
        <button aria-label={`Edit boundary for ${b.scope}`} onClick={() => { setScope(b.scope); input.focus() }}>Edit</button>
        <button class="access-danger" aria-label={`Clear boundary for ${b.scope}`} disabled={p.busy} onClick={() => {
          if (confirm(`Clear the boundary for ${b.scope}?`)) {
            p.save("clear-boundary", { scope: b.scope }, () => { if (scope().trim() === b.scope) setScope("") })
          }
        }}>Clear</button>
      </div></td>
    </>}</AdminTable>
  </>
}
