import { createMemo, createSignal, Match, onSettled, Show, Switch } from "solid-js"
import { ArrowLeft, KeyRound, Plus, ShieldCheck, Users, Workflow, X } from "@lucide/solid"
import { Boundaries, confirmGrant, GrantFields, Grants, sensitiveGrant } from "./AdminPermissions"
import { AdminTable, Choice, fields, subjectHref, tableFilter, type Submission } from "./AdminUI"
import { boundaryHref, post, short, type Catalog } from "./catalog"
import { createAction, dateTime } from "./model"
import { checkSession, type Grant, type Me } from "./session"

export type Token = { id: string; name: string; label: string; expires: number; session: boolean }
export type Agent = { id: string; pool: string; online: boolean; draining: boolean; disabled?: boolean }
type Account = { name: string; disabled: boolean; issuer?: string; subject?: string; hasPassword?: boolean }
export type Boundary = { scope: string; pools?: string[]; agents?: string[]; runAs?: string; revision?: string }
export type AccessState = {
  accounts: Account[]; teams: string[]; members: { team: string; name: string }[]
  grants: Grant[]; boundaries: Boundary[]; tokens: Token[]; agents: Agent[]
}
type Props = {
  state: AccessState; catalog?: Catalog; page: string; scope: string; hash: string; me: Me; refresh: () => Promise<void>
}
export type Editor = Props & {
  busy: boolean; dismiss: () => void; save: (op: string, fields: object, done?: () => void) => void
}

function canonical(kind: string, name: string) {
  const value = name.trim()
  return value.startsWith(`${kind}:`) ? value : `${kind}:${value}`
}

function groupBy<T>(rows: T[], key: (row: T) => string) {
  const groups = new Map<string, T[]>()
  for (const row of rows || []) {
    const id = key(row)
    const group = groups.get(id)
    if (group) group.push(row)
    else groups.set(id, [row])
  }
  return groups
}

function Status(p: { account: Account }) {
  return <small class={p.account.disabled ? "" : "access-good"}>{p.account.disabled ? "Disabled" : "Enabled"}</small>
}

function methods(a: Account) {
  return !a.issuer ? "Local" : a.hasPassword ? "OIDC + local" : "OIDC"
}

function CreateAccount(p: Editor & { cancel: () => void }) {
  const service = p.page === "services"
  const [kind, setKind] = createSignal("local")
  const [role, setRole] = createSignal("")
  let name!: HTMLInputElement
  onSettled(() => name.focus())
  function create(e: Submission) {
    const data = fields(e)
    data.name = canonical(service ? "service" : "user", data.name)
    if (data.role) {
      data.scope = data.scope.trim()
      if (!confirmGrant(data.name, data.role, data.scope)) return
    }
    p.save("create", data, () => { location.hash = subjectHref(data.name) })
  }
  return <form class="sheet" method="post" onSubmit={create}>
    <h3>{service ? "New service account" : "New user"}</h3>
    <div class="form-pair">
      <label>Name<input ref={name} name="name" required autocomplete="off" autocapitalize="none" spellcheck={false}
        placeholder={service ? "service:ci" : "user:alice"} /></label>
      <Show when={!service}>
        <label>Sign-in method<select value={kind()} onChange={e => setKind(e.currentTarget.value)}>
          <option value="local">Local password</option><option value="oidc">OpenID Connect (OIDC)</option>
        </select></label>
      </Show>
    </div>
    <Show when={!service} fallback={<p>Service accounts use API tokens. Issue a token after creation if this account needs API access.</p>}>
      <Show when={kind() === "local"} fallback={
        <>
          <div class="form-pair">
            <label>Issuer<input name="issuer" required placeholder="https://id.example.org" spellcheck={false} /></label>
            <label>Subject<input name="subject" required placeholder="Exact subject claim" spellcheck={false} /></label>
          </div>
          <Show when={!p.me.oidc}><p>OIDC sign-in requires a configured provider. <a class="link" href="#@access/settings">View settings</a></p></Show>
        </>
      }>
        <label>Password<input name="password" type="password" required autocomplete="new-password" /></label>
      </Show>
    </Show>
    <GrantFields state={p.state} catalog={p.catalog} role={role()} change={setRole} optional />
    <div class="form-end">
      <button type="button" disabled={p.busy} onClick={p.cancel}>Cancel</button>
      <button type="submit" class="primary" disabled={p.busy}>{service ? "Create service account" : "Create user"}</button>
    </div>
  </form>
}

function Accounts(p: Editor & { filter: ReturnType<typeof tableFilter> }) {
  const service = p.page === "services"
  const label = service ? "Service accounts" : "Users"
  const [creating, setCreating] = createSignal(false)
  const rows = createMemo(() => p.state.accounts.filter(a => a.name.startsWith(service ? "service:" : "user:")))
  const memberships = createMemo(() => groupBy(p.state.members, m => m.name))
  const tokens = createMemo(() => groupBy(p.state.tokens, t => t.name))
  const grants = createMemo(() => groupBy(p.state.grants, g => g.subject))
  const teams = (name: string) => memberships().get(name)?.map(m => m.team) || []
  let button!: HTMLButtonElement
  function cancel() {
    p.dismiss()
    setCreating(false)
    onSettled(() => button.focus())
  }
  return <Show when={creating()} fallback={
    <AdminTable label={label} filter={p.filter} rows={rows()} empty={`No ${label.toLowerCase()} yet.`}
      columns={[...(service ? ["Service account"] : ["User", "Sign-in"]), "Status", "Teams", "Direct grants", service ? "Tokens" : "Tokens & sessions"]}
      placeholder="Search name, team or status…"
      searchText={a => [a.name, a.disabled ? "disabled" : "enabled", service ? "" : methods(a), a.issuer, a.subject, ...teams(a.name)].join(" ")}
      tools={<button ref={button} class="primary" onClick={() => setCreating(true)}><Plus />{service ? "Create service account" : "Create user"}</button>}>
      {a => <>
        <td><a class="link" href={subjectHref(a.name)}>{a.name}</a> {a.name === p.me.name && <small>You</small>}</td>
        <Show when={!service}><td data-label="Sign-in">{methods(a)}</td></Show>
        <td data-label="Status"><Status account={a} /></td>
        <td data-label="Teams">{summary(teams(a.name))}</td>
        <td data-label="Direct grants">{grants().get(a.name)?.length || 0}</td>
        <td data-label={service ? "Tokens" : "Credentials"}>{tokens().get(a.name)?.length || 0}</td>
      </>}
    </AdminTable>
  }>
    <CreateAccount {...p} cancel={cancel} />
  </Show>
}

function summary(values: string[]) {
  if (!values.length) return "None"
  return values.slice(0, 2).join(", ") + (values.length > 2 ? ` +${values.length - 2}` : "")
}

function Teams(p: Editor & { filter: ReturnType<typeof tableFilter> }) {
  const memberships = createMemo(() => groupBy(p.state.members, m => m.team))
  const grants = createMemo(() => groupBy(p.state.grants, g => g.subject))
  const members = (team: string) => memberships().get(team)?.map(m => m.name) || []
  function create(e: Submission) {
    const name = canonical("team", fields(e).name)
    p.save("team", { name }, () => { location.hash = subjectHref(name) })
  }
  return <>
    <form class="sheet access-bar" onSubmit={create}>
      <label>Team name<input name="name" required placeholder="team:eng" spellcheck={false} /></label>
      <button type="submit" class="primary" disabled={p.busy}><Plus />Create team</button>
    </form>
    <AdminTable label="Teams" filter={p.filter} rows={p.state.teams || []} columns={["Team", "Members", "Grants", "Action"]} empty="No teams yet."
      placeholder="Search teams or members…" searchText={team => [team, ...members(team)].join(" ")}>{team => <>
      <td><a class="link" href={subjectHref(team)}>{team}</a></td>
      <td data-label="Members">{summary(members(team))}</td>
      <td data-label="Grants">{grants().get(team)?.length || 0}</td>
      <td><a class="link" href={subjectHref(team)} aria-label={`Manage members of ${team}`}>Manage members</a></td>
    </>}</AdminTable>
  </>
}

function Memberships(p: Editor & { name: string; members: string[] }) {
  const team = p.page === "teams"
  const [value, setValue] = createSignal("")
  const options = createMemo(() => {
    const assigned = new Set(p.members)
    const all = team ? p.state.accounts.map(a => a.name) : p.state.teams || []
    return all.filter(name => !assigned.has(name))
  })
  const fieldsFor = (value: string) => team ? { name: value, team: p.name } : { name: p.name, team: value }
  function add(e: Submission) {
    e.preventDefault()
    const member = fieldsFor(value())
    const sensitive = p.state.grants?.filter(g => g.subject === member.team && sensitiveGrant(g.role, g.scope))
    if (sensitive?.length && !confirm(`Add ${member.name} to ${member.team}? This includes sensitive roles: ${[...new Set(sensitive.map(g => g.role))].join(", ")}.`)) return
    p.save("add", member, () => setValue(""))
  }
  function remove(value: string) {
    const member = fieldsFor(value)
    if (confirm(`Remove ${member.name} from ${member.team}? Grants from this team will no longer apply.`)) p.save("remove", member)
  }
  const label = team ? "Members" : "Teams"
  return <>
    <h2><Users />{label} <small>{p.members.length}</small>
      <Show when={!team}><a class="link" href="#@access/teams">Manage teams</a></Show>
    </h2>
    <Show when={options().length}>
      <form class="sheet access-bar admin-members" onSubmit={add}>
        <Choice label={team ? "Member" : "Team"} name={team ? "name" : "team"} placeholder={team ? "Choose an account" : "Choose a team"}
          value={value()} change={setValue} options={options()} />
        <button type="submit" class="primary" disabled={p.busy}>{team ? "Add member" : "Add to team"}</button>
      </form>
    </Show>
    <AdminTable compact label={label} rows={p.members} columns={[team ? "Member" : "Team", "Action"]}
      empty={team ? "No members yet." : "No team memberships."} searchText={name => name}>{name => <>
      <td><a class="link" href={subjectHref(name)}>{name}</a></td>
      <td><button class="access-danger" disabled={p.busy} aria-label={`Remove ${fieldsFor(name).name} from ${fieldsFor(name).team}`}
        onClick={() => remove(name)}>Remove</button></td>
    </>}</AdminTable>
  </>
}

function Assignments(p: { name: string; team: boolean; grants: Grant[]; members: string[] }) {
  const rows = createMemo(() => {
    const teams = new Set(p.team ? [] : p.members)
    return (p.grants || []).filter(g => g.subject === p.name || teams.has(g.subject))
  })
  const label = p.team ? "Team grants" : "Direct and inherited grants"
  return <>
    <h2><ShieldCheck />{label} <small>{rows().length}</small>
      <a class="link" href={`#@access/grants?subject=${encodeURIComponent(p.name)}`}>Manage permissions</a>
    </h2>
    <AdminTable compact label={label} rows={rows()} columns={["Role", "Scope", "Source"]}
      empty="No grants." searchText={g => `${g.role} ${g.scope} ${g.subject === p.name ? "Direct" : `Inherited ${g.subject}`}`}>{g => <>
      <td>{g.role}</td><td data-label="Scope"><code>{g.scope}</code></td>
      <td data-label="Source"><Show when={g.subject !== p.name} fallback="Direct">
        Inherited · <a class="link" href={subjectHref(g.subject)}>{g.subject}</a>
      </Show></td>
    </>}</AdminTable>
  </>
}

function AccountActions(p: Editor & { account: Account }) {
  const [reset, setReset] = createSignal(false)
  const self = () => p.me.name === p.account.name
  const service = p.page === "services"
  let button!: HTMLButtonElement
  function toggle() {
    const { name, disabled } = p.account
    const question = disabled ? `Enable ${name}? Its existing grants will apply again.`
      : `Disable ${name} and revoke all its tokens and sessions?${self() ? " You will be signed out." : ""}`
    if (confirm(question)) p.save(disabled ? "enable" : "disable", { name })
  }
  function cancel() {
    setReset(false)
    onSettled(() => button.focus())
  }
  function password(e: Submission) {
    const data = fields(e)
    const name = p.account.name
    if (confirm(`Set a local password for ${name} and revoke all tokens and sessions?${self() ? " You will be signed out." : ""}`)) {
      p.save("password", { name, password: data.password }, cancel)
    }
  }
  return <>
    <section class="sheet admin-profile">
      <div>
        <h2>{p.account.name} <Status account={p.account} /> {self() && <small>You</small>}</h2>
        <Show when={p.account.issuer} fallback={<p>{service ? "Service account · API tokens only" : "Local password"}</p>}>
          <p>OpenID Connect{p.account.hasPassword && " + local password"} · Issuer: {p.account.issuer}</p><p>Subject: {p.account.subject}</p>
        </Show>
        <Show when={p.account.disabled}><p>Access is suspended. Saved memberships and grants will apply when enabled.</p></Show>
      </div>
      <div class="access-actions">
        <Show when={!service}>
          <button ref={button} class="launch-link" disabled={p.busy} aria-expanded={reset() ? "true" : "false"}
            onClick={() => { p.dismiss(); setReset(!reset()) }}>
            <KeyRound />{p.account.issuer && !p.account.hasPassword ? "Set local password" : "Reset password"}
          </button>
        </Show>
        <button class={p.account.disabled ? "" : "access-danger"} disabled={p.busy} onClick={toggle}>
          {p.account.disabled ? "Enable" : "Disable"}
        </button>
      </div>
    </section>
    <Show when={reset()}>
      <form class="sheet access-bar admin-reset" method="post" onSubmit={password}>
        <label>New password
          <input name="password" type="password" required autocomplete="new-password" ref={el => queueMicrotask(() => el.focus())} />
        </label>
        <button type="button" disabled={p.busy} onClick={() => { p.dismiss(); cancel() }}>Cancel</button>
        <button type="submit" class="primary" disabled={p.busy}>Set password</button>
        <p class="access-danger">This revokes all tokens and sessions.{p.account.issuer && " Local sign-in will also be available alongside OIDC."}</p>
      </form>
    </Show>
  </>
}

function Credentials(p: Editor & { name: string }) {
  const tokens = createMemo(() => (p.state.tokens || []).filter(t => t.name === p.name))
  const bindings = createMemo(() => (p.state.boundaries || []).filter(b => b.runAs === p.name))
  const label = p.page === "services" ? "Active tokens" : "Active tokens and sessions"
  return <>
    <h2><KeyRound />{label} <small>{tokens().length}</small>
      <a class="link" href={`#@access/tokens?all&owner=${encodeURIComponent(p.name)}`}>Manage tokens</a>
    </h2>
    <AdminTable compact label={label} rows={tokens()} columns={["Type", "Label", "ID", "Expires"]} empty="No active credentials."
      searchText={t => `${t.session ? "Session" : "Token"} ${t.label} ${t.id}`}>{t => <>
      <td>{t.session ? "Session" : "Token"} {t.id === p.me.sessionID && <small>Current</small>}</td>
      <td data-label="Label">{t.label || "—"}</td><td data-label="ID"><code>{t.id}</code></td>
      <td data-label="Expires"><time>{dateTime(t.expires)}</time></td>
    </>}</AdminTable>
    <Show when={p.page === "services" && bindings().length}>
      <h2><Workflow />Execution bindings</h2>
      <AdminTable compact label="Execution bindings" rows={bindings()} columns={["Pipeline", "Pinned revision"]} empty="No bindings."
        searchText={b => `${b.scope} ${b.revision}`}>{b => <>
        <td><a class="link" href={boundaryHref(b.scope)}>{b.scope}</a></td>
        <td data-label="Revision"><code title={b.revision}>{short(b.revision || "")}</code></td>
      </>}</AdminTable>
    </Show>
  </>
}

function Detail(p: Editor & { name: string }) {
  const team = p.page === "teams"
  const account = createMemo(() => p.state.accounts.find(a => a.name === p.name && a.name.startsWith(p.page === "services" ? "service:" : "user:")))
  const members = createMemo(() => (p.state.members || []).filter(m => (team ? m.team : m.name) === p.name).map(m => team ? m.name : m.team))
  let back!: HTMLAnchorElement
  onSettled(() => back.focus())
  return <>
    <a ref={back} class="link admin-back" href={`#@access/${p.page}`}><ArrowLeft />
      Back to {team ? "teams" : p.page === "services" ? "service accounts" : "users"}
    </a>
    <Show when={team ? p.state.teams?.includes(p.name) : account()} fallback={<p role="status">{team ? "Team" : "Account"} not found.</p>}>
      <Show when={account()} fallback={<h2>{p.name}</h2>}>{a => <AccountActions {...p} account={a()} />}</Show>
      <Memberships {...p} members={members()} />
      <Assignments name={p.name} team={team} grants={p.state.grants} members={members()} />
      <Show when={!team}><Credentials {...p} /></Show>
    </Show>
  </>
}

function Directory(p: Editor) {
  const filter = tableFilter()
  const name = createMemo(() => {
    const raw = p.hash.split("?")[0].split("/").slice(2).join("/")
    try { return decodeURIComponent(raw) } catch { return raw }
  })
  return <Show when={name()} keyed fallback={
    <Show when={p.page === "teams"} fallback={<Accounts {...p} filter={filter} />}><Teams {...p} filter={filter} /></Show>
  }>{selected => <Detail {...p} name={selected} />}</Show>
}

export default function AdminAccess(p: Props) {
  const action = createAction()
  const [route, setRoute] = createSignal("")
  const [message, setMessage] = createSignal("")
  const dismiss = () => setRoute("")
  function save(op: string, fields: { name?: string; subject?: string }, done?: () => void) {
    const hash = p.hash
    const me = p.me
    void action.run(async () => {
      setRoute(hash)
      setMessage("")
      await post("/api/access", { op, ...fields })
      if (fields.name === me.name || fields.subject === me.name || fields.subject && me.teams.includes(fields.subject)) {
        checkSession()
      }
      if (op === "grant") setMessage("Access granted.")
      if (op === "password") setMessage("Password set. All tokens and sessions for this account were revoked.")
      if (op === "boundary") setMessage("Execution boundary saved.")
      await p.refresh()
      if (location.hash.slice(1) === hash) done?.()
    })
  }
  return <>
    <Show when={route() === p.hash && (action.error() || message())}>{notice =>
      <div role={action.error() ? "alert" : "status"} class={`admin-notice ${action.error() ? "error" : "access-good"}`}>
        {notice()} <button class="icon" aria-label="Dismiss message" onClick={dismiss}><X /></button>
      </div>
    }</Show>
    <Switch>
      <Match when={p.page === "grants" && p.hash} keyed><Grants {...p} save={save} dismiss={dismiss} busy={action.busy()} /></Match>
      <Match when={p.page === "boundaries" && p.hash} keyed><Boundaries {...p} save={save} dismiss={dismiss} busy={action.busy()} /></Match>
      <Match when={p.page} keyed><Directory {...p} save={save} dismiss={dismiss} busy={action.busy()} /></Match>
    </Switch>
  </>
}
