import { createMemo, createSignal, For, Match, Show, Switch } from "solid-js"
import {
  ArrowRight, BookOpen, Check, ChevronDown, CircleCheck, CircleX, Lock, Minus, Plus, ScanSearch, ShieldCheck,
} from "@lucide/solid"
import type { Boundary, Editor } from "./AdminAccess"
import { AdminTable, Choice, IdentityIcon, tableFilter, type Submission } from "./AdminUI"
import { GrantEditor } from "./admin/Grants"
import { AdminInspector } from "./admin/Layout"
import { Limits, PermissionPage, RoleGuide, scopes, Subject, SubjectFilter, summary } from "./admin/PermissionUI"
import { actionStatus, capabilities, pinStatus, roles, type Capability } from "./admin/permissions"
import { grantIndex, pipelineRights, pipelineSources } from "./admin/rights"
import { boundaryHref, permissionsHref } from "./admin/routes"
import { key, short } from "./catalog"
import { agentHref } from "./cluster/types"
import { request } from "./model"
import { createQuery } from "./query"
import type { Grant } from "./session"

function AddGrant(p: { subject?: string; scope?: string; role?: string }) {
  const automated = () => p.subject === "system:automation"
  return <a class="primary" href={permissionsHref("grants", p.subject === "system:runner" ? "" : p.subject,
    automated() ? "" : p.scope, automated() ? "use" : p.role) + "&new"}><Plus />Grant access</a>
}

type Permission = {
  subject: string; scope: string; grants: Grant[]; actions: string[]; delegated: boolean; disabled?: boolean
}

function Status(p: { status: ReturnType<typeof actionStatus>; compact?: boolean }) {
  return <span class="ap-status" data-status={p.status}>
    <Switch fallback={<Minus />}>
      <Match when={p.status === "Granted"}><Check /></Match>
      <Match when={p.status === "Source only"}><BookOpen /></Match>
      <Match when={p.status === "Disabled" || p.status === "Admin only"}><Lock /></Match>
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
    <p>{roles.find(r => r.role === p.capability.role)?.description}</p>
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
    <div class="ap-capabilities">
      <For each={p.items}>{item => {
        const [open, toggle] = createSignal(false)
        return <details onToggle={e => toggle(e.currentTarget.open)}>
          <summary>{item.title}<Status status={actionStatus(p.actions, item.action, p.disabled, p.delegated)} /><ChevronDown /></summary>
          <Show when={open()}><Explanation {...p} capability={item} />
            <Show when={actionStatus(p.actions, item.action, p.disabled, p.delegated) === "Not granted" && !p.subject.startsWith("system:")}>
              <AddGrant subject={p.subject} scope={p.scope} role={item.role} />
            </Show>
          </Show>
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

function AccessResult(p: { subject: string; scope: string; state?: string; check: Check }) {
  const binding = createMemo(() => p.check.limits.find(b => b.scope === p.scope))
  const project = createMemo(() => p.check.limits.find(b => b.scope === p.scope.split("/")[0]))
  const delegated = () => !!binding()?.runAs || p.check.runAs !== p.subject
  const pools = createMemo(() => [...new Set(Object.values(p.check.agentPools))])
  const pin = () => pinStatus(binding()?.revision, p.check.revision)
  const [expanded, expand] = createSignal(false)
  const permission = createMemo(() => ({
    subject: p.subject, scope: p.scope, actions: p.check.actions, grants: p.check.grants, delegated: delegated(),
  }))
  return <>
    <section class="ap-result" aria-label="Launch check">
      <div class="ap-verdict" role="status">
        <Show when={p.check.reason} fallback={<strong class="ap-pass"><CircleCheck />Launch allowed</strong>}>
          <strong class="ap-block"><CircleX />Launch blocked</strong>{p.check.reason}
        </Show>
        <a class="link" href={boundaryHref(p.scope)}>Execution boundary<ArrowRight /></a>
      </div>
      <dl class="ap-check">
        <div><dt>Caller</dt><dd><Subject name={p.subject} /><span>{summary(p.check.teams, "No teams")}</span></dd></div>
        <div><dt>Pipeline</dt><dd>
          <a class="link" href={`#@pipelines/${p.scope}`}>{p.scope}</a>
          <span>{p.state && `${p.state} · `}<code title={p.check.revision}>{short(p.check.revision)}</code></span>
        </dd></div>
        <div><dt>Run as</dt><dd>
          <Subject name={p.check.runAs} />
          <span class={pin() === "Revision mismatch" ? "access-danger" : ""}>
            {delegated() ? pin() || "Service binding" : "Caller identity"}
            <Show when={binding()?.revision}>{rev => <> · <code title={rev()}>{short(rev())}</code></>}</Show>
          </span>
        </dd></div>
        <div><dt>Permitted agents</dt><dd>
          <a class="link" href="#@cluster">{p.check.agents.length}</a><span>{summary(pools(), "None returned")}</span>
        </dd></div>
      </dl>
      <details class="ap-why" onToggle={e => expand(e.currentTarget.open)}>
        <summary>Why this result?<ChevronDown /></summary>
        <Show when={expanded()}>
          <Explanation {...permission()} capability={capabilities[1]} />
          <Show when={binding()?.revision}>{rev =>
            <p>Delegation to <Subject name={p.check.runAs} /> requires revision <code title={rev()}>{short(rev())}</code>.
              {" "}<strong>{pin()}</strong>.</p>
          }</Show>
          <p>Each nonempty list must match. The execution account also needs <code>use</code> on the agent or its pool.
            Step requirements, binding access and available capacity can further limit placement.</p>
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
  return <PermissionPage view="explorer" scope={valid() ? scope() : ""} actions={<AddGrant subject={name()} scope={valid() ? scope() : ""} />}>
    <form class="ap-lookup" onSubmit={submit} aria-label="Check effective access">
      <Choice label="Account" name="name" placeholder="Choose an account" options={accounts()} disabled={disabled()} value={name()} change={setName} />
      <Choice label="Pipeline" name="scope" placeholder="Choose a pipeline" options={pipelines()} value={scope()} change={setPipeline} />
      <button class="primary" type="submit" disabled={!valid() || check.loading}><ScanSearch />Check access</button>
    </form>
    <Switch>
      <Match when={disabled().has(name())}>
        <p role="status"><Subject name={name()} /> is disabled. Saved grants are inactive.{" "}
          <a class="link" href={permissionsHref("matrix", name(), scope())}>View assignments in the matrix</a>
        </p>
      </Match>
      <Match when={name().startsWith("team:") && p.state.teams?.includes(name())}>
        <p role="status">Choose an individual account for a launch check, or <a class="link" href={permissionsHref("matrix", name(), scope())}>see this team in the matrix</a>.</p>
      </Match>
      <Match when={!pipelines().length}><p role="status">{p.catalog ? "No pipelines to check." : "Pipeline catalog unavailable."}</p></Match>
      <Match when={!valid() || pending()}><p role="status">{valid() ? "Check access to see the result for this selection." : "Choose an enabled account and an available pipeline."}</p></Match>
      <Match when={check.loading}><p role="status">Checking access…</p></Match>
      <Match when={check.error}><div class="error" role="alert">{check.error?.message} <button onClick={() => check.refetch()}>Retry</button></div></Match>
      <Match when={!check.error && check.data} keyed>{result =>
        <AccessResult subject={result.name} scope={result.scope} check={result}
          state={p.catalog?.pipelines.find(pipe => key(pipe) === result.scope && pipe.current === result.revision)?.state} />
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
  return <PermissionPage view="matrix" scope={valid() ? scope() : ""} actions={<AddGrant scope={valid() ? scope() : ""} />}
    inspector={<AdminInspector open={picked()?.name || ""}
      title="Permission details" icon={ShieldCheck} close={() => pick(undefined)}>
      <Show when={selected()} keyed>{cell => <div class="ap-detail">
        <h2>{cell.capability.title}<Status status={actionStatus(cell.actions, cell.capability.action, cell.disabled, cell.delegated)} /></h2>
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
    <div class="ap-matrix-controls access-check">
      <Choice label="Scope" name="scope" options={options()} placeholder="Choose a project or pipeline" value={scope()}
        change={value => { setTarget(value); pick(undefined) }} />
      <p><strong>Grant-based view.</strong> Select a cell to trace its source. Account rows include team grants;
        team rows show only their own grants. Check launch conditions in the{" "}
        <a class="link" href={permissionsHref("explorer", "", valid() && scope().includes("/") ? scope() : "")}>access explorer</a>.</p>
    </div>
    <Show when={delegated()}>
      <p class="ap-note"><Lock />Service binding: only admins can change settings or publish. A book indicates source access only.</p>
    </Show>
    <div class="ad-list ap-matrix">
      <AdminTable label="Permission matrix" rows={rows()} columns={["Subject", ...capabilities.map(c => c.label)]}
        empty={valid() ? "No subjects in this group." : "Choose an available scope."}
        placeholder="Search users, services or teams…" searchText={name => name} filter={filter}
        clear={kind() ? () => { setKind(""); pick(undefined) } : undefined}
        tools={<SubjectFilter value={kind()} change={value => {
          setKind(value); filter.move(0); pick(undefined)
        }} />}>{name => {
          const row = createMemo(() => permission(name))
          const [focus, setFocus] = createSignal(0)
          const buttons: HTMLButtonElement[] = []
          return <>
            <td><div class="ap-name"><IdentityIcon name={name} /><div><Subject name={name} />
              <Show when={row().disabled}><span class="ad-note">Disabled</span></Show>
            </div></div></td>
            <For each={capabilities}>{(item, i) => {
              const status = () => actionStatus(row().actions, item.action, row().disabled, row().delegated)
              const label = () => `${name} · ${item.title}: ${status()}`
              return <td><button type="button" ref={el => { buttons[i()] = el }} aria-label={label()} title={label()}
                aria-description="Use left and right arrows to move between actions."
                tabindex={focus() === i() ? 0 : -1} onFocus={e => {
                  setFocus(i())
                  // Native focus can leave part of the cell behind the sticky subject.
                  e.currentTarget.scrollIntoView({ block: "nearest", inline: "nearest" })
                }}
                onKeyDown={e => {
                  if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return
                  const index = { ArrowRight: i() + 1, ArrowLeft: i() - 1, Home: 0, End: capabilities.length - 1 }[e.key]
                  if (index === undefined) return
                  e.preventDefault()
                  buttons[index]?.focus()
                }}
                aria-pressed={picked()?.name === name && picked()?.item === item ? "true" : "false"}
                onClick={() => pick({ name, item })}>
                <Status status={status()} compact />
              </button></td>
            }}</For>
          </>
        }}</AdminTable>
    </div>
    <RoleGuide />
  </PermissionPage>
}

export function Grants(p: Editor) {
  // AdminAccess keys this route by the full hash, including back/forward navigation.
  const query = new URLSearchParams(p.hash.split("?")[1])
  const subject = query.get("subject") || ""
  switch (query.get("view")) {
    case "matrix": return <Matrix {...p} subject={subject} />
    case "grants": return <GrantEditor {...p} create={query.has("new")} subject={subject} role={query.get("role") || ""} />
    default: return <Explorer {...p} subject={subject} />
  }
}
