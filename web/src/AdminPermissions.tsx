import { createMemo, createSignal, createUniqueId, For, Match, onSettled, Show, Switch } from "solid-js"
import type { JSX } from "@solidjs/web"
import {
  ArrowRight, BookOpen, Bot, Check, ChevronDown, ChevronRight, CircleCheck, CircleX, Folder, KeyRound, Lock,
  Minus, Plus, ScanSearch, ScrollText, Server, ShieldCheck, SquareDashed, UserRound, Users, Workflow,
} from "@lucide/solid"
import type { AccessState, Boundary, Editor } from "./AdminAccess"
import { AdminTable, Choice, fields, subjectHref, Suggestions, tableFilter, type Submission } from "./AdminUI"
import { AdminInspector, AdminPage } from "./admin/Layout"
import {
  actionStatus, boundaryPreview, capabilities, coverage, grantProblem, groups, pinStatus, roles, type Capability,
} from "./admin/permissions"
import { grantIndex, pipelineRights, pipelineSources } from "./admin/rights"
import { boundaryHref, permissionsHref, permissionViews, type PermissionView } from "./admin/routes"
import { grantOwner, type AdminState } from "./admin/settings"
import { key, short, type Catalog } from "./catalog"
import { agentHref } from "./cluster/types"
import { Metric } from "./cluster/ui"
import { DataTable } from "./InsightUI"
import { CopyButton, request } from "./model"
import { createQuery } from "./query"
import type { Grant } from "./session"
import "./admin/permissions.css"

function scopes(catalog?: Catalog) {
  return [...new Set(catalog?.pipelines.flatMap(pipe => [pipe.project, key(pipe)]))]
}

const tabs = [
  ...permissionViews,
  { id: "boundaries", name: "Execution boundaries", icon: SquareDashed },
] as const

function PermissionPage(p: {
  view: PermissionView; children: JSX.Element; actions?: JSX.Element; inspector?: JSX.Element
}) {
  return <AdminPage title="Permissions" icon={ShieldCheck} actions={p.actions} inspector={p.inspector}
    tabs={<nav class="subnav" aria-label="Permissions">
      <For each={tabs}>{tab =>
        <a aria-current={p.view === tab.id ? "page" : undefined} href={permissionsHref(tab.id)}>
          <tab.icon aria-hidden="true" />{tab.name}
        </a>
      }</For>
    </nav>}>
    {p.children}
  </AdminPage>
}

function Subject(p: { name: string }) {
  return <Show when={!p.name.startsWith("system:")} fallback={p.name}>
    <a class="link" href={subjectHref(p.name)}>{p.name}</a>
  </Show>
}

function AddGrant(p: { subject?: string; scope?: string; role?: string }) {
  const automated = () => p.subject === "system:automation"
  return <a class="primary" href={permissionsHref("grants", p.subject === "system:runner" ? "" : p.subject,
    automated() ? "" : p.scope, automated() ? "use" : p.role)}><Plus />Grant access</a>
}

function RoleGuide() {
  return <details class="ap-guide">
    <summary><BookOpen />Role & scope reference<ChevronDown /></summary>
    <p>Direct and team grants add up. A grant on <code>*</code> covers all projects; a project grant covers all its pipelines.
      A narrower grant never takes access away.</p>
    <DataTable label="Role reference" columns={["Role", "Scope", "Access"]} rows={roles}>{row => <>
      <td><code>{row.role}</code></td>
      <td data-label="Scope"><code>{row.scope}</code></td>
      <td data-label="Access">{row.description}</td>
    </>}</DataTable>
    <p>Logs, previews, artifacts, signals and publishing each need a separate role, even for maintainers.
      Only admins can change settings or publish on service-bound pipelines. Other publishers retain source access.</p>
    <p>The execution account needs <code>use</code> on eligible agents and any requested secrets or resources.
      Resource access includes nested credentials. Execution boundaries apply even to admins.</p>
  </details>
}

export function sensitiveGrant(role: string, scope: string) {
  return roles.find(r => r.role === role)?.sensitive || role === "use" && /^(secret|resource):/.test(scope)
}

export function confirmGrant(subject: string, role: string, scope: string) {
  const grant = roles.find(r => r.role === role)
  if (!grant || !sensitiveGrant(role, scope)) return true
  return confirm(`Grant ${role} on ${scope} to ${subject}? ${grant.description}`)
}

export function GrantFields(p: {
  state: AccessState; catalog?: Catalog; role: string; change: (role: string) => void; optional?: boolean
  initialScope?: string; automation?: boolean
}) {
  const id = createUniqueId()
  const selected = createMemo(() => roles.find(r => r.role === p.role))
  const choices = createMemo(() => selected()?.agents
    ? [...new Set(p.state.agents?.flatMap(a => [`pool:${a.pool}`, `agent:${a.id}`]))]
    : ["*", ...scopes(p.catalog)])
  const initialKind = selected()?.scope
  return <>
    <div class="form-pair">
      <label>{p.optional ? "Initial role (optional)" : "Role"}
        <select name={p.role ? "role" : undefined} value={p.role} onChange={e => p.change(e.currentTarget.value)}>
          <Show when={p.optional}><option value="">No initial grant</option></Show>
          <For each={groups}>{group => <optgroup label={group.group}>
            <For each={group.items}>{([role]) => <option value={role} disabled={p.automation && role !== "use"}>{role}</option>}</For>
          </optgroup>}</For>
        </select>
      </label>
      <Show when={selected()?.scope} keyed>{kind => {
        const [scope, setScope] = createSignal(kind === initialKind ? p.initialScope || "" : "")
        return <label>Scope
          <Show when={p.role !== "admin"} fallback={<input name="scope" value="*" readonly aria-describedby={id} />}>
            <input name="scope" list={`${id}-scopes`} required placeholder={kind} value={scope()}
              spellcheck={false} autocomplete="off" aria-describedby={id} onInput={e => setScope(e.currentTarget.value)} />
            <Suggestions id={`${id}-scopes`} options={choices()} query={scope()} />
          </Show>
        </label>
      }}</Show>
    </div>
    <Show when={selected()}>{grant =>
      <p id={id} class={grant().sensitive ? "access-danger" : "hint"}>
        {grant().description} Scope: <code>{grant().scope}</code>.
      </p>
    }</Show>
  </>
}

type Permission = {
  subject: string; scope: string; grants: Grant[]; actions: string[]; delegated: boolean; disabled?: boolean
}

function Status(p: { status: ReturnType<typeof actionStatus>; compact?: boolean }) {
  return <span class="ap-status" data-status={p.status}>
    <Switch fallback={<Minus />}>
      <Match when={p.status === "Granted"}><Check /></Match>
      <Match when={p.status === "Source only"}><BookOpen /></Match>
      <Match when={p.status === "Disabled"}><Lock /></Match>
    </Switch>
    <Show when={!p.compact}>{p.status}</Show>
  </span>
}

function Explanation(p: Permission & { capability: Capability }) {
  const action = () => p.capability.action
  const allowed = () => p.actions.includes(action())
  const readOnly = () => action() === "publish" && !allowed() && p.actions.includes("sources")
  const protectedAction = () => p.delegated && !allowed() && ["maintain", "publish"].includes(action())
  const sources = createMemo(() => pipelineSources(p.grants, p.scope, readOnly() ? "sources" : action()))
  return <div class="ap-reasons">
    <Show when={p.disabled}><p>This account is disabled. Saved grants are inactive until it is enabled.</p></Show>
    <Show when={protectedAction() || readOnly()}>
      <p>Only admins can change settings or publish on service-bound pipelines. The <code>publish</code> role still permits reading source.</p>
    </Show>
    <Show when={sources().length} fallback={
      <Switch fallback={<p>No matching <code>{p.capability.role}</code> or equivalent grant covers <code>{p.scope}</code>.</p>}>
        <Match when={p.subject === "system:automation" && action() === "run"}>
          <p>Automation can launch configured workflows without an interactive runner grant.</p>
        </Match>
        <Match when={allowed() && p.subject === "system:runner" && action() === "run"}>
          <p>This pipeline allows the shared runner to launch its current revision.</p>
        </Match>
        <Match when={allowed()}><p>The live check permits this action without a matching stored grant.</p></Match>
      </Switch>
    }>
      <AdminTable compact label="Matching grants" rows={sources()} columns={["Role", "Scope", "Source"]}
        empty="No matching grants." searchText={g => `${g.role} ${g.scope} ${g.subject}`}>{g => <>
        <td><code>{g.role}</code></td>
        <td data-label="Scope"><code>{g.scope}</code></td>
        <td data-label="Source">{g.subject === p.subject ? "Direct" : <Subject name={g.subject} />}</td>
      </>}</AdminTable>
    </Show>
  </div>
}

function Capabilities(p: Permission & { title: string; items: Capability[] }) {
  return <section>
    <h2>{p.title}</h2>
    <div class="sheet ap-capabilities">
      <For each={p.items}>{item => {
        const [open, toggle] = createSignal(false)
        return <details onToggle={e => toggle(e.currentTarget.open)}>
          <summary>{item.title}<Status status={actionStatus(p.actions, item.action)} /><ChevronDown /></summary>
          <Show when={open()}><Explanation {...p} capability={item} /></Show>
        </details>
      }}</For>
    </div>
  </section>
}

type Check = {
  name: string; scope: string; actions: string[]; teams: string[]; grants: Grant[]
  revision: string; runAs: string; agents: string[]; reason: string
  agentPools: Record<string, string>; limits: Boundary[]; delegatedGrants: Grant[] | null
}

function Node(p: { icon: typeof Users; title: string; children: JSX.Element; hint?: JSX.Element }) {
  return <div class="ap-node">
    <ChevronRight class="ap-connector" aria-hidden="true" />
    <span class="glyph" aria-hidden="true"><p.icon /></span>
    <div><span>{p.title}</span><strong>{p.children}</strong><div class="hint">{p.hint}</div></div>
  </div>
}

function summary(values?: string[], empty = "Any") {
  return values?.length ? values.slice(0, 3).join(", ") + (values.length > 3 ? ` +${values.length - 3}` : "") : empty
}

function PermittedAgents(p: { check: Check }) {
  const sources = createMemo(() => {
    const { name, runAs, grants, delegatedGrants } = p.check
    const index = new Map<string, string[]>()
    for (const grant of (name === runAs ? grants : delegatedGrants || [])) {
      if (grant.role !== "use" && grant.role !== "admin") continue
      const via = grant.subject === runAs ? "direct" : grant.subject
      const value = grant.role === "admin" ? `Admin · ${via}` : `${grant.scope} · ${via}`
      const group = index.get(grant.scope)
      if (group) group.push(value)
      else index.set(grant.scope, [value])
    }
    return index
  })
  return <AdminTable compact label="Permitted agents" columns={["Agent", "Pool", "Execution access"]}
    rows={p.check.agents} empty="No permitted agents." searchText={id => `${id} ${p.check.agentPools[id]}`}>{id => {
    const pool = p.check.agentPools[id]
    const grants = ["*", `pool:${pool}`, `agent:${id}`].flatMap(key => sources().get(key) || [])
    return <>
      <td><a class="link" href={agentHref(id)}>{id}</a></td>
      <td data-label="Pool">{pool}</td>
      <td data-label="Execution access">{summary(grants, "System access")}</td>
    </>
  }}</AdminTable>
}

function AccessResult(p: { subject: string; scope: string; check: Check }) {
  const binding = createMemo(() => p.check.limits.find(b => b.scope === p.scope))
  const project = createMemo(() => p.check.limits.find(b => b.scope === p.scope.split("/")[0]))
  const delegated = () => !!binding()?.runAs || p.check.runAs !== p.subject
  const pin = () => pinStatus(binding()?.revision, p.check.revision)
  const [expanded, expand] = createSignal(false)
  const permission = createMemo(() => ({
    subject: p.subject, scope: p.scope, actions: p.check.actions, grants: p.check.grants, delegated: delegated(),
  }))
  return <>
    <section class="sheet ap-result" aria-label="Launch check">
      <div class="ap-verdict" role="status">
        <Show when={p.check.reason} fallback={<strong class="ap-pass"><CircleCheck />Launch allowed</strong>}>
          <strong class="ap-block"><CircleX />Launch blocked</strong>{p.check.reason}
        </Show>
        <a class="link" href={boundaryHref(p.scope)}>Execution boundary<ArrowRight /></a>
      </div>
      <div class="ap-flow">
        <Node icon={UserRound} title="Caller" hint={summary(p.check.teams, "No teams")}><Subject name={p.subject} /></Node>
        <Node icon={Workflow} title="Pipeline" hint={<code title={p.check.revision}>{short(p.check.revision)}</code>}>
          <a class="link" href={`#@pipelines/${p.scope}`}>{p.scope}</a>
        </Node>
        <Node icon={delegated() ? Bot : UserRound} title="Run as" hint={delegated() ? pin() || "Service binding" : "Caller identity"}>
          <Subject name={p.check.runAs} />
        </Node>
        <Node icon={Server} title="Permitted agents" hint={summary(p.check.agents, "None returned")}>
          <a class="link" href="#@cluster">{p.check.agents.length} permitted</a>
        </Node>
      </div>
      <details class="ap-why" onToggle={e => expand(e.currentTarget.open)}>
        <summary>Why this result?<ChevronDown /></summary>
        <Show when={expanded()}>
          <Explanation {...permission()} capability={capabilities[1]} />
          <Show when={binding()?.revision}>{rev =>
            <p>Delegation to <Subject name={p.check.runAs} /> requires revision <code title={rev()}>{short(rev())}</code>.
              {" "}<strong>{pin()}</strong>.</p>
          }</Show>
          <p>Each nonempty list must match. The execution account also needs <code>use</code> on the agent or its pool.
            Step requirements and available capacity can further limit placement.</p>
          <Limits project={project()} pipeline={binding()} scope={p.scope} />
          <Show when={p.check.teams.length}>
            <AdminTable compact label="Teams" columns={["Teams"]} rows={p.check.teams} empty="No teams." searchText={t => t}>
              {team => <td><Subject name={team} /></td>}
            </AdminTable>
          </Show>
          <Show when={p.check.agents.length}>
            <PermittedAgents check={p.check} />
          </Show>
        </Show>
      </details>
    </section>
    <div class="ap-columns">
      <Capabilities {...permission()} title="Pipeline actions" items={capabilities.slice(0, 4)} />
      <Capabilities {...permission()} title="Sensitive capabilities" items={capabilities.slice(4)} />
    </div>
    <p class="hint ap-caption">Expand an action to see its source. Run permission alone does not guarantee launch.
      {" "}<a class="link" href={permissionsHref("matrix", "", p.scope)}>Compare subjects</a></p>
  </>
}

function Explorer(p: Editor & { subject: string }) {
  const accounts = createMemo(() => [...p.state.accounts.map(a => a.name), "system:runner", "system:automation"])
  const disabled = createMemo(() => new Set(p.state.accounts.filter(a => a.disabled).map(a => a.name)))
  const pipelines = createMemo(() => p.catalog?.pipelines.map(key) || [])
  const initial = p.subject || (accounts().includes(p.me.name) ? p.me.name : accounts().find(a => !disabled().has(a)) || "")
  const [name, setName] = createSignal(initial)
  const [pipeline, setPipeline] = createSignal<string>()
  const scope = () => pipeline() ?? (p.scope || pipelines()[0] || "")
  const valid = createMemo(() => accounts().includes(name()) && !disabled().has(name()) && pipelines().includes(scope()))
  const pending = () => name() !== initial || scope() !== (p.scope || pipelines()[0])
  const check = createQuery(
    () => !pending() && valid() && new URLSearchParams({ name: name(), scope: scope() }),
    q => request<Check>(`/api/access/effective?${q}`))
  function submit(e: Submission) {
    e.preventDefault()
    if (!valid()) return
    const target = permissionsHref("explorer", name(), scope())
    if (location.hash === target) void check.refetch()
    else location.hash = target
  }
  return <PermissionPage view="explorer" actions={<AddGrant subject={name()} scope={valid() ? scope() : ""} />}>
    <form class="sheet ap-lookup" onSubmit={submit} aria-label="Check effective access">
      <Choice label="Account" name="name" placeholder="Choose an account" options={accounts()} disabled={disabled()} value={name()} change={setName} />
      <Choice label="Pipeline" name="scope" placeholder="Choose a pipeline" options={pipelines()} value={scope()} change={setPipeline} />
      <button class="primary" type="submit" disabled={!valid() || check.loading}><ScanSearch />Check access</button>
    </form>
    <Switch>
      <Match when={disabled().has(name())}><p role="status"><Subject name={name()} /> is disabled. Saved grants are inactive.</p></Match>
      <Match when={name().startsWith("team:") && p.state.teams?.includes(name())}>
        <p role="status">Choose an individual account for a launch check, or <a class="link" href={permissionsHref("matrix", name(), scope())}>see this team in the matrix</a>.</p>
      </Match>
      <Match when={!pipelines().length}><p role="status">{p.catalog ? "No pipelines to check." : "Pipeline catalog unavailable."}</p></Match>
      <Match when={!valid() || pending()}><p role="status">{valid() ? "Check access to see the result for this selection." : "Choose an enabled account and an available pipeline."}</p></Match>
      <Match when={check.loading}><p role="status">Checking access…</p></Match>
      <Match when={check.error}><div class="error" role="alert">{check.error?.message} <button onClick={() => check.refetch()}>Retry</button></div></Match>
      <Match when={!check.error && check.data} keyed>{result =>
        <AccessResult subject={result.name} scope={result.scope} check={result} />
      }</Match>
    </Switch>
  </PermissionPage>
}

function Matrix(p: Editor & { subject: string }) {
  const subjects = createMemo(() => [...p.state.accounts.map(a => a.name), ...(p.state.teams || [])])
  const disabled = createMemo(() => new Set(p.state.accounts.filter(a => a.disabled).map(a => a.name)))
  const options = createMemo(() => [...new Set(["*", ...scopes(p.catalog),
    ...(p.state.grants || []).map(g => g.scope).filter(s => !s.includes(":"))])])
  const [picked, pick] = createSignal<{ name: string; item: Capability }>()
  const [kind, setKind] = createSignal("")
  const [target, setTarget] = createSignal<string>()
  const scope = () => target() ?? (p.scope || (p.catalog?.pipelines[0] ? key(p.catalog.pipelines[0]) : "*"))
  const valid = createMemo(() => options().includes(scope()))
  const rows = createMemo(() => !valid() ? [] : kind() ? subjects().filter(name => name.startsWith(kind())) : subjects())
  const filter = tableFilter()
  if (p.subject) filter.search(p.subject)
  const grants = createMemo(() => grantIndex(p.state))
  const delegated = createMemo(() => !!p.state.boundaries?.some(b => b.scope === scope() && b.runAs))
  // AdminTable pages subjects first. Only the visible rows resolve team memberships and actions.
  function permission(subject: string): Permission {
    const assigned = grants()(subject)
    const inactive = disabled().has(subject)
    return {
      subject, scope: scope(), delegated: delegated(), disabled: inactive, grants: assigned,
      actions: inactive ? [] : pipelineRights(assigned, scope(), delegated()),
    }
  }
  const selected = createMemo(() => {
    const cell = picked()
    return cell && { ...permission(cell.name), capability: cell.item }
  })
  return <PermissionPage view="matrix" actions={<AddGrant scope={valid() ? scope() : ""} />}
    inspector={<AdminInspector open={picked()?.name || ""}
      title="Permission details" icon={ShieldCheck} close={() => pick(undefined)}>
      <Show when={selected()} keyed>{cell => <div class="ap-detail">
        <h2>{cell.capability.title}<Status status={actionStatus(cell.actions, cell.capability.action, cell.disabled)} /></h2>
        <p><Subject name={cell.subject} /> on <code>{cell.scope}</code></p>
        <Explanation {...cell} />
        <Show when={cell.subject.startsWith("team:")} fallback={
          <Show when={!cell.disabled && cell.scope.includes("/")}>
            <a class="launch-link" href={permissionsHref("explorer", cell.subject, cell.scope)}><ScanSearch />Check launch access</a>
          </Show>
        }>
          <p>These are the team’s own grants. Each enabled member also has their direct grants and grants from other teams.</p>
        </Show>
        <AddGrant subject={cell.subject} scope={cell.scope} role={cell.capability.role} />
      </div>}</Show>
    </AdminInspector>}>
    <div class="sheet ap-matrix-controls access-check">
      <Choice label="Scope" name="scope" options={options()} placeholder="Choose a project or pipeline" value={scope()}
        change={value => { setTarget(value); pick(undefined) }} />
      <p><strong>Grant-based view.</strong> Select a cell to trace its source. Account rows include team grants;
        team rows show only their own grants. Check launch conditions in the{" "}
        <a class="link" href={permissionsHref("explorer", "", valid() && scope().includes("/") ? scope() : "")}>access explorer</a>.</p>
    </div>
    <Show when={delegated()}>
      <p class="ap-note"><Lock />Service binding: only admins can change settings or publish. The book icon means source access only.</p>
    </Show>
    <div class="ap-matrix">
      <AdminTable label="Permission matrix" rows={rows()} columns={["Subject", ...capabilities.map(c => c.label)]}
        empty={valid() ? "No subjects in this group." : "Choose an available scope."}
        placeholder="Search users, services or teams…" searchText={name => name} filter={filter}
        tools={<select aria-label="Subject type" value={kind()} onChange={e => {
          setKind(e.currentTarget.value); filter.move(0); pick(undefined)
        }}>
          <option value="">All subjects</option>
          <option value="user:">Users</option>
          <option value="service:">Service accounts</option>
          <option value="team:">Teams</option>
        </select>}>{name => {
        const row = createMemo(() => permission(name))
        const Icon = name.startsWith("team:") ? Users : name.startsWith("service:") ? Bot : UserRound
        return <>
          <td><div class="ap-name"><Icon /><div><Subject name={name} />
            <Show when={row().disabled}> <small>Disabled</small></Show>
          </div></div></td>
          <For each={capabilities}>{item => {
            const status = () => actionStatus(row().actions, item.action, row().disabled)
            const label = () => `${name} · ${item.title}: ${status()}`
            return <td><button type="button" aria-label={label()} title={label()}
              aria-pressed={picked()?.name === name && picked()?.item === item ? "true" : "false"}
              onClick={() => pick({ name, item })}>
              <Status status={status()} compact /><span>{item.label}</span>
            </button></td>
          }}</For>
        </>
      }}</AdminTable>
    </div>
    <RoleGuide />
  </PermissionPage>
}

function Review(p: { grant: Grant; state: AccessState }) {
  let heading!: HTMLHeadingElement
  onSettled(() => heading.focus())
  const sensitive = () => sensitiveGrant(p.grant.role, p.grant.scope)
  const team = () => p.grant.subject.startsWith("team:")
  const members = createMemo(() => (p.state.members || []).filter(m => m.team === p.grant.subject).length)
  return <div class="ap-review" role="status">
    <h3 ref={heading} tabindex={-1}>Review grant</h3>
    <p>Grant <code>{p.grant.role}</code> on <code>{p.grant.scope}</code> to <strong>{p.grant.subject}</strong>.</p>
    <p>Coverage: {coverage(p.grant)}</p>
    <Show when={team()}><p>This affects {members()} current team {members() === 1 ? "member" : "members"} and anyone added later.</p></Show>
    <Show when={p.state.accounts.some(a => a.name === p.grant.subject && a.disabled)}>
      <p>This account is disabled. The grant will apply when the account is enabled.</p>
    </Show>
    <Show when={sensitive()}><p class="access-danger">Sensitive access. Confirm that the subject and scope are correct.</p></Show>
  </div>
}

function GrantEditor(p: Editor & { subject: string; role: string }) {
  const admin = createQuery(() => true, () => request<AdminState>("/api/admin", { cache: "no-store" }))
  const owner = (g: Grant) => !admin.error && admin.data && grantOwner(admin.data, g)
  const subjects = createMemo(() => [...p.state.accounts.map(a => a.name), ...(p.state.teams || []), "system:automation"])
  const [subject, setSubject] = createSignal(subjects().includes(p.subject) ? p.subject : "")
  const automation = () => subject() === "system:automation"
  const initialRole = /^(secret|resource):/.test(p.scope) ? "use" : /^(agent|pool):/.test(p.scope) ? "view" : "viewer"
  const [role, setRole] = createSignal(automation() ? "use" : roles.find(r => r.role === p.role)?.role || initialRole)
  const [review, setReview] = createSignal<Grant>()
  const [problem, setProblem] = createSignal("")
  const filter = tableFilter()
  if (subject()) filter.search(subject())
  function edit() {
    setProblem("")
    setReview(undefined)
    p.dismiss()
  }
  function submit(e: Submission) {
    const data = fields(e)
    const pending = review()
    if (pending) {
      if (confirmGrant(pending.subject, pending.role, pending.scope)) {
        p.save("grant", pending, () => setReview(undefined))
      }
      return
    }
    const grant = { subject: data.subject, role: data.role, scope: data.scope.trim() }
    const error = !subjects().includes(grant.subject) ? "Choose an account or team." : grantProblem(grant)
    if (error) return setProblem(error)
    if (owner(grant)) return setProblem(`This grant is managed by ${owner(grant)}.`)
    if (p.state.grants?.some(g => g.subject === grant.subject && g.scope === grant.scope && g.role === grant.role)) {
      return setProblem("This direct grant already exists.")
    }
    setReview(grant)
  }
  function revoke(g: Grant) {
    if (confirm(`Revoke ${g.role} on ${g.scope} from ${g.subject}? Other grants may still provide access.`)) p.save("revoke", g)
  }
  return <PermissionPage view="grants" actions={<a class="launch-link" href="#@access/audit"><ScrollText />Audit log</a>}>
    <form class="sheet ap-editor" onSubmit={submit} onInput={edit}>
      <h3><KeyRound />Grant access</h3>
      <fieldset disabled={!!review() || p.busy}>
        <Choice label="Subject" name="subject" placeholder="Choose an account or team" options={subjects()} value={subject()} change={name => {
          setSubject(name)
          if (name === "system:automation") setRole("use")
        }} />
        <GrantFields state={p.state} catalog={p.catalog} role={role()} change={setRole} automation={automation()} initialScope={p.scope} />
      </fieldset>
      <Show when={problem()}><div role="alert" class="error">{problem()}</div></Show>
      <Show when={review()}>{grant => <Review grant={grant()} state={p.state} />}</Show>
      <div class="form-end">
        <Show when={review()}><button type="button" disabled={p.busy} onClick={edit}>Back to edit</button></Show>
        <button class="primary" type="submit" disabled={p.busy}>
          {review() ? role() === "admin" ? "Grant admin access" : "Confirm grant" : "Review grant"}<ArrowRight />
        </button>
      </div>
    </form>
    <RoleGuide />
    <h2>Current grants</h2>
    <Show when={admin.error}>{error =>
      <div class="error" role="alert">Couldn’t check grant ownership. {error().message}{" "}
        <button class="link" onClick={admin.refetch}>Retry</button>
      </div>
    }</Show>
    <AdminTable label="Grants" rows={p.state.grants || []} columns={["Subject", "Role", "Scope", "Actions"]} empty="No grants yet."
      filter={filter} placeholder="Search subject, role or scope…" searchText={g => `${g.subject} ${g.role} ${g.scope}`}>{g => <>
      <td><Subject name={g.subject} /></td>
      <td data-label="Role"><code>{g.role}</code> {sensitiveGrant(g.role, g.scope) && <small class="ap-sensitive">Sensitive</small>}</td>
      <td data-label="Scope"><code>{g.scope}</code></td>
      <td><div class="access-actions">
        <Show when={!g.scope.includes(":")}>
          <a class="link" href={permissionsHref("matrix", g.subject, g.scope)}>Matrix</a>
        </Show>
        <Show when={owner(g)} fallback={
          <button class="access-danger" aria-label={`Revoke ${g.role} on ${g.scope} from ${g.subject}`}
            disabled={p.busy || admin.loading || !!admin.error} onClick={() => revoke(g)}>Revoke</button>
        }>{source => <span class="hint">Managed by <strong>{source()}</strong></span>}</Show>
      </div></td>
    </>}</AdminTable>
  </PermissionPage>
}

export function Grants(p: Editor) {
  // AdminAccess keys this route by the full hash, including back/forward navigation.
  const query = new URLSearchParams(p.hash.split("?")[1])
  const subject = query.get("subject") || ""
  switch (query.get("view")) {
    case "matrix": return <Matrix {...p} subject={subject} />
    case "grants": return <GrantEditor {...p} subject={subject} role={query.get("role") || ""} />
    default: return <Explorer {...p} subject={subject} />
  }
}

function Limits(p: { scope: string; project?: Boundary; pipeline?: Boundary; state?: AccessState }) {
  const preview = createMemo(() => p.state && boundaryPreview(p.project, p.pipeline, p.state.agents || []))
  function List(q: { rule?: Boundary }) {
    return <>Pools: {summary(q.rule?.pools)}<br />Agents: {summary(q.rule?.agents)}</>
  }
  return <div class="ap-flow ap-limits">
    <Node icon={Folder} title="Project" hint={<List rule={p.project} />}>
      <a class="link" href={boundaryHref(p.scope.split("/")[0])}>{p.scope.split("/")[0]}</a>
    </Node>
    <Show when={p.scope.includes("/")}>
      <Node icon={Workflow} title="Pipeline" hint={<List rule={p.pipeline} />}>{p.scope.split("/")[1]}</Node>
    </Show>
    <Show when={preview()}>{result =>
      <Node icon={Server} title="Combined limits" hint={result().conflict ? "Lists do not overlap" : "Before account permissions"}>
        <span class={!result().count ? "access-danger" : ""}>{result().count} matching {result().count === 1 ? "agent" : "agents"}</span>
      </Node>
    }</Show>
  </div>
}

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

function BoundaryFields(p: { state: AccessState; scope: string; project?: Boundary; original?: Boundary; current?: string }) {
  const [pools, setPools] = createSignal(p.original?.pools?.join(", ") || "")
  const [agents, setAgents] = createSignal(p.original?.agents?.join(", ") || "")
  const pipeline = p.scope.includes("/")
  const draft = createMemo(() => ({ scope: p.scope, pools: parseList(pools()), agents: parseList(agents()) }))
  return <>
    <div class="form-pair">
      <label>Allowed pools<input name="pools" value={pools()} onInput={e => setPools(e.currentTarget.value)} placeholder="gpu, build" /></label>
      <label>Allowed agents<input name="agents" value={agents()} onInput={e => setAgents(e.currentTarget.value)} placeholder="gpu-01, gpu-02" /></label>
    </div>
    <p class="hint">Enter comma-separated names. A blank list adds no restriction. Saving replaces this scope’s boundary.</p>
    <Limits scope={p.scope} state={p.state} project={pipeline ? p.project : draft()} pipeline={pipeline ? draft() : undefined} />
    <Show when={pipeline}>
      <Binding state={p.state} original={p.original} current={p.current} />
    </Show>
  </>
}

export function Boundaries(p: Editor) {
  const [scope, setScope] = createSignal(() => p.scope)
  const rows = createMemo(() => p.state.boundaries || [])
  const boundaries = createMemo(() => new Map(rows().map(b => [b.scope, b])))
  const current = createMemo(() => new Map(p.catalog?.pipelines.map(pipe => [key(pipe), pipe.current])))
  const available = createMemo(() => [...new Set([...scopes(p.catalog), ...boundaries().keys()])])
  const status = (b: Boundary) => pinStatus(b.revision, current().get(b.scope))
  const [selected, select] = createSignal("")
  const filter = tableFilter()
  const filters = createMemo(() => {
    const mismatches = rows().filter(b => status(b) === "Revision mismatch")
    return [
      { label: "Projects", icon: Folder, tone: "violet", note: "Apply to all pipelines", rows: rows().filter(b => !b.scope.includes("/")) },
      { label: "Pipelines", icon: Workflow, tone: "blue", note: "Pipeline limits or pins", rows: rows().filter(b => b.scope.includes("/")) },
      { label: "Delegated", icon: Bot, tone: "violet", note: "Service account pins", rows: rows().filter(b => b.runAs) },
      { label: "Pin mismatches", icon: Lock, tone: mismatches.length ? "amber" : "green",
        note: mismatches.length ? "Current launch blocked" : "No known mismatches", rows: mismatches },
    ] as const
  })
  const visible = createMemo(() => filters().find(f => f.label === selected())?.rows || rows())
  let input!: HTMLInputElement
  function save(e: Submission) {
    const data = fields(e)
    const id = data.scope.trim()
    if (!id) return
    if ((data.runAs || boundaries().get(id)?.runAs) &&
      !confirm(`Set ${id} to run as ${data.runAs || "the caller"}${data.runAs ? " at revision " + data.revision : ""}?`)) return
    p.save("boundary", {
      scope: id, pools: parseList(data.pools), agents: parseList(data.agents),
      runAs: data.runAs || undefined, revision: data.runAs ? data.revision : undefined,
    }, () => setScope(""))
  }
  function clear(b: Boundary) {
    if (confirm(`Clear the boundary for ${b.scope}?${b.runAs ? " Runs will use the caller instead of " + b.runAs + "." : ""}`)) {
      p.save("clear-boundary", { scope: b.scope }, () => { if (scope().trim() === b.scope) setScope("") })
    }
  }
  return <PermissionPage view="boundaries" actions={<a class="launch-link" href="#@cluster"><Server />Agents & pools</a>}>
    <div class="cx-metrics" role="group" aria-label="Filter execution boundaries">
      <For each={filters()}>{item => <Metric icon={item.icon} label={item.label} value={item.rows.length} note={item.note}
        tone={item.tone}
        active={selected() === item.label} onClick={() => { select(selected() === item.label ? "" : item.label); filter.move(0) }} />
      }</For>
    </div>
    <form class="sheet ap-editor" onSubmit={save} onInput={p.dismiss}>
      <h3><SquareDashed />Execution boundary</h3>
      <p>Project and pipeline restrictions intersect, even for admins. Every nonempty list must match and the execution account needs <code>use</code> on the agent or its pool.</p>
      <label>Project or pipeline
        <input name="scope" list="boundary-scopes" ref={input} value={scope()} placeholder="project or project/pipeline"
          required spellcheck={false} autocomplete="off" onInput={e => setScope(e.currentTarget.value)} />
        <Suggestions id="boundary-scopes" options={available()} query={scope()} />
      </label>
      <Show when={scope().trim()} keyed>{id => <>
        <BoundaryFields scope={id} state={p.state} project={boundaries().get(id.split("/")[0])}
          original={boundaries().get(id)} current={current().get(id)} />
        <div class="form-end">
          <button type="button" onClick={() => { setScope(""); p.dismiss() }}>Cancel</button>
          <button type="submit" class="primary" disabled={p.busy}>Save boundary</button>
        </div>
      </>}</Show>
    </form>
    <h2>Current boundaries <Show when={selected()}><small>{selected()}</small></Show></h2>
    <AdminTable label="Execution boundaries" rows={visible()} filter={filter}
      searchText={b => [b.scope, b.pools, b.agents, b.runAs || "Caller", b.revision, status(b)].join(" ")}
      columns={["Scope", "Pools", "Agents", "Run as", "Revision", "Actions"]}
      empty={selected() ? "No boundaries in this group." : "No execution boundaries."}>{b => <>
      <td><a class="link" href={boundaryHref(b.scope)}>{b.scope}</a></td>
      <td data-label="Pools">{summary(b.pools)}</td><td data-label="Agents">{summary(b.agents)}</td>
      <td data-label="Run as"><Show when={b.runAs} fallback="Caller">{name => <Subject name={name()} />}</Show></td>
      <td data-label="Revision"><Show when={b.revision} fallback="—">{rev => <>
        <span class="hash" title={rev()}>{short(rev())}<CopyButton what="revision" value={rev()} /></span>
        <div class={status(b) === "Revision mismatch" ? "ap-mismatch" : "hint"}>{status(b)}</div>
      </>}</Show></td>
      <td><div class="access-actions">
        <button aria-label={`Edit boundary for ${b.scope}`} onClick={() => { setScope(b.scope); p.dismiss(); input.focus() }}>Edit</button>
        <button class="access-danger" aria-label={`Clear boundary for ${b.scope}`} disabled={p.busy} onClick={() => clear(b)}>Clear</button>
      </div></td>
    </>}</AdminTable>
  </PermissionPage>
}
