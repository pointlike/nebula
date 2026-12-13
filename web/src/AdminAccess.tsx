import { createQuery } from "./query"
import { createMemo, createSignal, For, Match, Show, Switch } from "solid-js"
import { KeyRound, Users, Workflow } from "@lucide/solid"
import { key, post, short, type Catalog } from "./catalog"
import { DataTable } from "./InsightUI"
import { CopyButton, createAction, request } from "./model"
import type { Grant } from "./session"

export type Token = { id: string; name: string; label: string; expires: number; session: boolean }
export type Agent = { id: string; pool: string; online: boolean; draining: boolean; disabled?: boolean }
type Account = { name: string; disabled: boolean; issuer?: string; subject?: string }
type Boundary = { scope: string; pools?: string[]; agents?: string[]; runAs?: string; revision?: string }
export type AccessState = {
  accounts: Account[]; teams: string[]; members: { team: string; name: string }[]
  grants: Grant[]; boundaries: Boundary[]; tokens: Token[]; agents: Agent[]
}
type Props = { state: AccessState; catalog?: Catalog; page: string; scope: string; refresh: () => void }
type Editor = Props & { busy: boolean; save: (op: string, fields: object) => void }
type Submission = SubmitEvent & { currentTarget: HTMLFormElement }

function fields(e: Submission) {
  e.preventDefault()
  return Object.fromEntries(new FormData(e.currentTarget)) as Record<string, string>
}

function canonical(kind: string, name: string) {
  const value = name.trim()
  return value.startsWith(`${kind}:`) ? value : `${kind}:${value}`
}

function Accounts(p: Editor) {
  const [kind, setKind] = createSignal("local")
  const [reset, setReset] = createSignal("")
  function create(e: Submission) {
    const data = fields(e)
    data.name = canonical(kind() === "service" ? "service" : "user", data.name)
    p.save("create", data)
  }
  function toggle(a: Account) {
    if (!a.disabled && !confirm(`Disable ${a.name} and revoke all its tokens and sessions?`)) return
    p.save(a.disabled ? "enable" : "disable", { name: a.name })
  }
  return <>
    <h2><Users />Accounts</h2>
    <Show when={reset()} keyed fallback={
      <form class="sheet access-bar" onSubmit={create}>
        <label>Account type<select value={kind()} onChange={e => setKind(e.currentTarget.value)}>
          <option value="local">Local user</option><option value="oidc">OpenID Connect user</option><option value="service">Service account</option>
        </select></label>
        <label>Name<input name="name" required autocomplete="off" placeholder={kind() === "service" ? "service:ci" : "user:alice"} /></label>
        <Show when={kind() === "local"}><label>Password<input name="password" type="password" required autocomplete="new-password" /></label></Show>
        <Show when={kind() === "oidc"}>
          <label>Issuer<input name="issuer" required placeholder="https://id.example.org" /></label>
          <label>Subject<input name="subject" required placeholder="Exact subject claim" /></label>
        </Show>
        <button type="submit" class="primary" disabled={p.busy}>Create account</button>
      </form>
    }>{name =>
      <form class="sheet access-bar" onSubmit={e => p.save("password", { name, ...fields(e) })}>
        <label>New password for {name}
          <input name="password" type="password" required autocomplete="new-password" ref={el => queueMicrotask(() => el.focus())} />
          <span class="hint access-danger">Changing the password revokes all tokens and sessions for this account.</span>
        </label>
        <button type="button" onClick={() => setReset("")}>Cancel</button>
        <button type="submit" class="primary" disabled={p.busy}>Set password</button>
      </form>
    }</Show>
    <DataTable label="Accounts" rows={p.state.accounts} columns={["Account", "Identity", "Status", "Actions"]} empty="No accounts yet.">{a => <>
      <td>{a.name}</td>
      <td data-label="Identity">{a.issuer ? <>{a.issuer}<p>Subject: {a.subject}</p></> : a.name.startsWith("service:") ? "Service" : "Local"}</td>
      <td data-label="Status"><small class={a.disabled ? "" : "access-good"}>{a.disabled ? "Disabled" : "Enabled"}</small></td>
      <td><div class="access-actions">
        <Show when={a.name.startsWith("user:")}>
          <button aria-label={`Set password for ${a.name}`} disabled={p.busy} onClick={() => setReset(a.name)}>Set password</button>
        </Show>
        <button class={a.disabled ? "" : "access-danger"} aria-label={`${a.disabled ? "Enable" : "Disable"} ${a.name}`}
          disabled={p.busy} onClick={() => toggle(a)}>{a.disabled ? "Enable" : "Disable"}</button>
      </div></td>
    </>}</DataTable>
  </>
}

function Teams(p: Editor) {
  function create(e: Submission) {
    p.save("team", { name: canonical("team", fields(e).name) })
  }
  return <>
    <h2><Users />Teams</h2>
    <form class="sheet access-bar" onSubmit={create}>
      <label>Team name<input name="name" required placeholder="team:eng" /></label>
      <button type="submit" class="primary" disabled={p.busy}>Create team</button>
    </form>
    <Show when={p.state.teams?.length}>
      <form class="sheet access-bar" onSubmit={e => p.save("add", fields(e))}>
        <label>Team<select name="team" required>
          <option value="">Choose a team</option>
          <For each={p.state.teams}>{team => <option>{team}</option>}</For>
        </select></label>
        <label>Member<select name="name" required>
          <option value="">Choose an account</option>
          <For each={p.state.accounts}>{a => <option>{a.name}</option>}</For>
        </select></label>
        <button type="submit" class="primary" disabled={p.busy}>Add member</button>
      </form>
    </Show>
    <DataTable label="Teams" rows={p.state.teams || []} columns={["Team", "Members"]} empty="No teams yet.">{team => <>
      <td>{team}</td><td data-label="Members">
        <For each={p.state.members?.filter(m => m.team === team)} fallback="No members">{m =>
          <div class="access-actions">{m.name}
            <button class="access-danger" aria-label={`Remove ${m.name} from ${team}`} disabled={p.busy} onClick={() => p.save("remove", m)}>Remove</button>
          </div>
        }</For>
      </td>
    </>}</DataTable>
  </>
}

function scopes(catalog?: Catalog) {
  return [...new Set(catalog?.pipelines.flatMap(pipe => [pipe.project, key(pipe)]))]
}

const catalogRoles = ["viewer", "runner", "operator", "maintainer", "logs", "previews", "artifacts", "signal", "publish", "admin"]
const agentRoles = ["view", "use", "manage"]

type Check = {
  actions: string[]; teams: string[]; revision: string; runAs: string; agents: string[]; reason: string
}

function CheckAccess(p: Props) {
  const [name, setName] = createSignal("")
  const [scope, setScope] = createSignal("")
  const check = createQuery(
    () => !!name() && !!scope() && new URLSearchParams({ name: name(), scope: scope() }),
    q => request<Check>(`/api/access/effective?${q}`))
  return <>
    <h2><Users />Check effective access</h2>
    <section class="sheet access-check">
      <div class="form-pair">
        <label>Account<select onChange={e => setName(e.currentTarget.value)}>
          <option value="">Choose an account</option>
          <For each={p.state.accounts}>{a => <option disabled={a.disabled}>{a.name}</option>}</For>
          <option>system:runner</option><option>system:automation</option>
        </select></label>
        <label>Pipeline<select onChange={e => setScope(e.currentTarget.value)}>
          <option value="">Choose a pipeline</option>
          <For each={p.catalog?.pipelines}>{pipe => <option>{key(pipe)}</option>}</For>
        </select></label>
      </div>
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

function Grants(p: Editor) {
  const [role, setRole] = createSignal("viewer")
  const agent = () => agentRoles.includes(role())
  const choices = createMemo(() => agent()
    ? [...new Set(p.state.agents?.flatMap(a => [`pool:${a.pool}`, `agent:${a.id}`]))]
    : ["*", ...scopes(p.catalog)])
  function revoke(g: Grant) {
    if (confirm(`Revoke ${g.role} on ${g.scope} from ${g.subject}?`)) p.save("revoke", g)
  }
  return <>
    <h2><KeyRound />Grants</h2>
    <form class="sheet access-bar" onSubmit={e => p.save("grant", fields(e))}>
      <label>Subject<select name="subject" required>
        <option value="">Choose an account or team</option>
        <For each={p.state.accounts}>{a => <option>{a.name}</option>}</For>
        <For each={p.state.teams}>{team => <option>{team}</option>}</For>
        <Show when={role() === "use"}><option>system:automation</option></Show>
      </select></label>
      <label>Role<select name="role" onChange={e => setRole(e.currentTarget.value)}>
        <optgroup label="Pipelines"><For each={catalogRoles}>{r => <option>{r}</option>}</For></optgroup>
        <optgroup label="Agents, pools & bindings"><For each={agentRoles}>{r => <option>{r}</option>}</For></optgroup>
      </select></label>
      <label>Scope
        <Show when={role() !== "admin"} fallback={<input name="scope" value="*" readonly aria-describedby="admin-scope" />}>
          <input name="scope" list="grant-scopes" required aria-describedby={role() === "use" ? "use-scope" : undefined}
            placeholder={agent() ? "pool:gpu or agent:gpu-01" : "*, project or project/pipeline"} />
          <datalist id="grant-scopes"><For each={choices()}>{s => <option value={s} />}</For></datalist>
        </Show>
      </label>
      <button class="primary" type="submit" disabled={p.busy}>{role() === "admin" ? "Grant admin access" : "Grant access"}</button>
    </form>
    <Show when={role() === "admin"}>
      <p class="access-danger" id="admin-scope">The admin role gives full control of this instance, including accounts and credentials.</p>
    </Show>
    <Show when={role() === "use"}>
      <p class="hint" id="use-scope">For a binding, enter <code>secret:NAME</code> or <code>resource:NAME</code> as the scope.</p>
    </Show>
    <DataTable label="Grants" rows={p.state.grants || []} columns={["Subject", "Role", "Scope", "Action"]} empty="No grants yet.">{g =>
      <><td>{g.subject}</td><td data-label="Role">{g.role}</td><td data-label="Scope"><code>{g.scope}</code></td>
        <td><button class="access-danger" aria-label={`Revoke ${g.role} on ${g.scope} from ${g.subject}`}
          disabled={p.busy} onClick={() => revoke(g)}>Revoke</button></td></>
    }</DataTable>
    <CheckAccess {...p} />
  </>
}

function Binding(p: { state: AccessState; original?: Boundary; current?: string }) {
  const [runAs, setRunAs] = createSignal(() => p.original?.runAs || "")
  const [revision, setRevision] = createSignal(() => p.original?.revision || "")
  return <>
    <label>Run as
      <select name="runAs" value={runAs()} onChange={e => setRunAs(e.currentTarget.value)}>
        <option value="">Caller</option>
        <For each={p.state.accounts.filter(a => a.name.startsWith("service:"))}>{a =>
          <option value={a.name}>{a.name}{a.disabled && " · Disabled"}</option>
        }</For>
      </select>
    </label>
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

function Boundaries(p: Editor) {
  const [scope, setScope] = createSignal(() => p.scope)
  const current = () => p.catalog?.pipelines.find(pipe => key(pipe) === scope())?.current
  const available = () => [...new Set([...scopes(p.catalog), ...(p.state.boundaries || []).map(b => b.scope)])]
  let input!: HTMLInputElement
  function save(e: Submission) {
    const data = fields(e)
    const list = (value: string) => value.split(",").map(id => id.trim()).filter(Boolean)
    p.save("boundary", {
      scope: data.scope.trim(), pools: list(data.pools), agents: list(data.agents),
      runAs: data.runAs || undefined, revision: data.runAs ? data.revision : undefined,
    })
  }
  return <>
    <h2><Workflow />Execution boundaries</h2>
    <p>Project and pipeline restrictions intersect. Each nonempty list must match, and the execution account needs permission to use the agent.</p>
    <form class="sheet" onSubmit={save}>
      <label>Project or pipeline
        <input name="scope" list="boundary-scopes" ref={input} value={scope()} placeholder="project or project/pipeline"
          required onInput={e => setScope(e.currentTarget.value)} />
        <datalist id="boundary-scopes"><For each={available()}>{s => <option value={s} />}</For></datalist>
      </label>
      <Show when={scope().trim()} keyed>{id => {
        const original = p.state.boundaries?.find(b => b.scope === id)
        const project = p.state.boundaries?.find(b => b.scope === id.split("/")[0])
        return <>
          <Show when={id.includes("/") && project}>{parent =>
            <p>Project restrictions · Pools: {parent().pools?.join(", ") || "Any"} · Agents: {parent().agents?.join(", ") || "Any"}</p>
          }</Show>
          <div class="form-pair">
            <label>Allowed pools<input name="pools" value={original?.pools?.join(", ") || ""} placeholder="gpu, build" /></label>
            <label>Allowed agents<input name="agents" value={original?.agents?.join(", ") || ""} placeholder="gpu-01, gpu-02" /></label>
          </div>
          <p>Enter comma-separated names. A blank list adds no restriction. <a class="link" href="#@access/agents">View agents and pools</a></p>
          <Show when={id.includes("/")}>
            <Binding state={p.state} original={original} current={current()} />
          </Show>
          <div class="form-end">
            <button type="button" onClick={() => setScope("")}>Cancel</button>
            <button type="submit" class="primary" disabled={p.busy}>Save boundary</button>
          </div>
        </>
      }}</Show>
    </form>
    <DataTable label="Execution boundaries" rows={p.state.boundaries || []} columns={["Scope", "Pools", "Agents", "Run as", "Revision", "Actions"]} empty="No execution boundaries.">{b => <>
      <td>{b.scope}</td><td data-label="Pools">{b.pools?.join(", ") || "Any"}</td><td data-label="Agents">{b.agents?.join(", ") || "Any"}</td>
      <td data-label="Run as">{b.runAs || "Caller"}</td>
      <td data-label="Revision"><Show when={b.revision} fallback="—">{rev =>
        <span class="hash" title={rev()}>{short(rev())}<CopyButton what="revision" value={rev()} /></span>
      }</Show></td>
      <td><div class="access-actions">
        <button aria-label={`Edit boundary for ${b.scope}`} onClick={() => { setScope(b.scope); input.focus() }}>Edit</button>
        <button class="access-danger" aria-label={`Clear boundary for ${b.scope}`} disabled={p.busy} onClick={() => {
          if (confirm(`Clear the boundary for ${b.scope}?`)) p.save("clear-boundary", { scope: b.scope })
        }}>Clear</button>
      </div></td>
    </>}</DataTable>
  </>
}

export function AdminAccess(p: Props) {
  const action = createAction()
  function save(op: string, fields: object) {
    void action.run(async () => {
      await post("/api/access", { op, ...fields })
      p.refresh()
    })
  }
  return <>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <Switch>
      <Match when={p.page === "accounts"}><Accounts {...p} save={save} busy={action.busy()} /></Match>
      <Match when={p.page === "teams"}><Teams {...p} save={save} busy={action.busy()} /></Match>
      <Match when={p.page === "grants"}><Grants {...p} save={save} busy={action.busy()} /></Match>
      <Match when={p.page === "boundaries"}><Boundaries {...p} save={save} busy={action.busy()} /></Match>
    </Switch>
  </>
}
