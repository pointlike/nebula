import { createMemo, createSignal, For, Match, onSettled, Show, Switch } from "solid-js"
import {
  Bot, ChevronRight, Cpu, History, KeyRound, Plus, ShieldCheck, UserRound, Users, Workflow,
} from "@lucide/solid"
import type { Editor } from "../AdminAccess"
import { AdminStatus, AdminTable, Choice, EditorError, fields, IdentityIcon, subjectHref, tableFilter, type Submission } from "../AdminUI"
import { short } from "../catalog"
import { dateTime, request } from "../model"
import { createQuery } from "../query"
import { auditHref, resultTone, type AuditEvent } from "./auditLog"
import { confirmGrant, GrantFields, sensitiveGrant } from "./Grants"
import { accessRows, directoryIndex, removalImpact, type Account, type Entry } from "./identityIndex"
import { AdminInspector, AdminPage } from "./Layout"
import { grantIndex } from "./rights"
import { boundaryHref, permissionsHref } from "./routes"
import "./directory.css"

type DetailProps = Editor & { row: Entry; grantsFor: ReturnType<typeof grantIndex> }

function signIn(a: Account) {
  return !a.issuer ? "Local password" : a.hasPassword ? "OIDC + local" : "OIDC"
}

function Status(p: { account: Account }) {
  return <AdminStatus tone={p.account.disabled ? "neutral" : "green"}>{p.account.disabled ? "Disabled" : "Enabled"}</AdminStatus>
}

function Create(p: Editor & { cancel: () => void; label: string; entries: Map<string, Entry> }) {
  const team = p.page === "teams", service = p.page === "services"
  const prefix = team ? "team:" : service ? "service:" : "user:"
  const [kind, setKind] = createSignal("local")
  const [role, setRole] = createSignal("")
  const [value, setValue] = createSignal("")
  const fullName = (name: string) => name.startsWith(prefix) ? name : prefix + name
  const duplicate = () => p.entries.has(fullName(value()))
  let name!: HTMLInputElement
  onSettled(() => name.focus())
  function create(e: Submission) {
    const data = fields(e)
    data.name = fullName(data.name.trim())
    if (p.entries.has(data.name)) return
    if (data.role) data.scope = data.scope.trim()
    // Only account creation can commit a role in the same transaction.
    // For teams, hand the proposed grant to the normal review flow.
    if (team) {
      p.save("team", { name: data.name }, () => {
        location.hash = data.role ? permissionsHref("grants", data.name, data.scope, data.role) : subjectHref(data.name)
      })
      return
    }
    if (data.role && !confirmGrant(data.name, data.role, data.scope)) return
    p.save("create", data, () => { location.hash = subjectHref(data.name) })
  }
  return <form method="post" onSubmit={create} onInput={p.dismiss}>
    <label>{team ? "Team name" : "Name"}
      <input ref={name} name="name" required autocomplete="off" autocapitalize="none" spellcheck={false}
        pattern={`\\s*(${prefix})?[a-zA-Z0-9][a-zA-Z0-9._\\-]{0,63}\\s*`} onInput={e => setValue(e.currentTarget.value.trim())}
        title="Use 1–64 letters, digits, dots, underscores or hyphens, starting with a letter or digit."
        placeholder={team ? "team:eng" : service ? "service:ci" : "user:alice"} />
    </label>
    <Show when={value()}><p class="hint"><code>{fullName(value())}</code>
      <Show when={duplicate()}> <span role="alert" class="access-danger">This name is in use.</span></Show>
    </p></Show>
    <Show when={team}><p>Add members after creation. If you choose a role, you’ll review and confirm the grant next.</p></Show>
    <Show when={service}><p>Service accounts use API tokens. Issue a token after creation if this account needs API access.</p></Show>
    <Show when={!team && !service}>
      <label>Sign-in method<select value={kind()} onChange={e => setKind(e.currentTarget.value)}>
        <option value="local">Local password</option><option value="oidc">OpenID Connect (OIDC)</option>
      </select></label>
      <Show when={kind() === "local"} fallback={<>
        <label>Issuer<input name="issuer" required placeholder="https://id.example.org" spellcheck={false} /></label>
        <label>Subject<input name="subject" required placeholder="Exact subject claim" spellcheck={false} /></label>
        <Show when={!p.me.oidc}><p>OIDC sign-in requires a configured provider. <a class="link" href="#@access/settings">View settings</a></p></Show>
      </>}>
        <label>Password<input name="password" type="password" required autocomplete="new-password" /></label>
      </Show>
    </Show>
    <GrantFields state={p.state} catalog={p.catalog} role={role()} change={setRole} optional />
    <div class="form-end">
      <button type="button" disabled={p.busy} onClick={p.cancel}>Cancel</button>
      <button type="submit" class="primary" disabled={p.busy || duplicate()}>{team && role() ? "Create & review grant" : p.label}</button>
    </div>
  </form>
}

function Removal(p: DetailProps & { name: string; team: string; cancel: () => void }) {
  const impact = createMemo(() => removalImpact(p.grantsFor(p.name), p.team, p.state, p.catalog))
  const disabled = createMemo(() => p.state.accounts.find(a => a.name === p.name)?.disabled)
  let heading!: HTMLHeadingElement
  onSettled(() => heading.focus())
  return <section class="dir-review" aria-label="Membership impact">
    <h3 ref={heading} tabindex={-1}>Remove {p.name} from {p.team}?</h3>
    <p>{impact().grants} team {impact().grants === 1 ? "grant" : "grants"} will stop applying. Direct grants and other teams can preserve access.</p>
    <Show when={disabled()}><p>This account is disabled. Changes apply if it is enabled again.</p></Show>
    <Show when={impact().grants}>
      <dl class="dir-facts">
        <div><dt>Launch permission</dt><dd>{impact().launch.lost} lost · {impact().launch.kept} retained</dd></div>
        <div><dt>Pool use</dt><dd>{impact().pools.lost} lost · {impact().pools.kept} retained</dd></div>
      </dl>
      <p class="hint">{p.catalog ? "Counts cover this team’s permissions on known pipelines and pools."
        : "Catalog unavailable. Pipeline counts only include individually named scopes."}</p>
      <AdminTable compact label="Membership impact" rows={impact().rows} columns={["Scope", "Lost", "Retained"]}
        searchText={r => `${r.scope} ${r.lost.join(" ")} ${r.kept.join(" ")}`} empty="No changes to known scopes.">{r => <>
        <td><code>{r.scope}</code></td>
        <td data-label="Lost" class={r.lost.length ? "access-danger" : ""}>{r.lost.join(", ") || "None"}</td>
        <td data-label="Retained">{r.kept.join(", ") || "None"}</td>
      </>}</AdminTable>
    </Show>
    <div class="form-end">
      <button disabled={p.busy} onClick={p.cancel}>Cancel</button>
      <button class="launch-link access-danger" disabled={p.busy}
        onClick={() => p.save("remove", { name: p.name, team: p.team }, p.cancel)}>Confirm removal</button>
    </div>
  </section>
}

function Memberships(p: DetailProps) {
  const team = p.page === "teams"
  const [value, setValue] = createSignal("")
  const [review, setReview] = createSignal("")
  const disabled = createMemo(() => new Set(p.state.accounts.filter(a => a.disabled).map(a => a.name)))
  const options = createMemo(() => {
    const assigned = new Set(p.row.members)
    const all = team ? p.state.accounts.map(a => a.name) : p.state.teams || []
    return all.filter(name => !assigned.has(name))
  })
  const member = (value: string) => team ? { name: value, team: p.row.name } : { name: p.row.name, team: value }
  function add(e: Submission) {
    e.preventDefault()
    const target = member(value())
    const sensitive = p.grantsFor(target.team).filter(g => sensitiveGrant(g.role, g.scope))
    if (sensitive.length && !confirm(`Add ${target.name} to ${target.team}? This includes sensitive roles: ${[...new Set(sensitive.map(g => g.role))].join(", ")}.`)) return
    p.save("add", target, () => setValue(""))
  }
  let trigger: HTMLButtonElement
  let heading!: HTMLHeadingElement
  function cancel() {
    p.dismiss()
    setReview("")
    onSettled(() => (trigger.isConnected ? trigger : heading).focus())
  }
  return <>
    <h2 tabindex={-1} ref={heading}><Users />{team ? "Members" : "Teams"} <small>{p.row.members.length}</small>
      <Show when={!team}><a class="link" href="#@access/teams">Manage teams</a></Show>
    </h2>
    <Show when={review()} keyed fallback={
      <Show when={options().length}>
        <form class="dir-member" onSubmit={add} onInput={p.dismiss}>
          <Choice label={team ? "Member" : "Team"} name={team ? "name" : "team"} placeholder={team ? "Choose an account" : "Choose a team"}
            value={value()} change={setValue} options={options()} />
          <button type="submit" class="primary" disabled={p.busy}>{team ? "Add member" : "Add to team"}</button>
        </form>
      </Show>
    }>{target => <Removal {...p} {...member(target)} cancel={cancel} />}</Show>
    <div class="dir-members">
      <AdminTable compact label={team ? "Members" : "Team memberships"} rows={p.row.members} columns={[team ? "Member" : "Team", "Action"]}
        empty={team ? "No members yet." : "No team memberships."} searchText={name => name}>{name => <>
        <td><a class="link" href={subjectHref(name)}>{name}</a>
          <Show when={team && disabled().has(name)}> <small>Disabled</small></Show>
        </td>
        <td><button class="access-danger" disabled={p.busy || !!review()} aria-label={`Remove ${member(name).name} from ${member(name).team}`}
          onClick={e => { trigger = e.currentTarget; p.dismiss(); setReview(name) }}>Remove</button></td>
      </>}</AdminTable>
    </div>
  </>
}

function AccountActions(p: DetailProps & { account: Account }) {
  const self = () => p.me.name === p.account.name
  const service = p.page === "services"
  function toggle() {
    const { name, disabled } = p.account
    const pins = p.row.pins
    const dependencies = pins.length ? `\nNew runs will be blocked for ${pins.length} pinned ${pins.length === 1 ? "pipeline" : "pipelines"}: ${
      pins.slice(0, 4).map(b => b.scope).join(", ")}${pins.length > 4 ? ` and ${pins.length - 4} more` : ""}.` : ""
    const question = disabled ? `Enable ${name}? Its existing grants will apply again.`
      : `Disable ${name} and revoke all tokens and sessions (${p.row.tokens.length} active)?${self() ? " You will be signed out." : ""}${dependencies}`
    if (confirm(question)) p.save(disabled ? "enable" : "disable", { name })
  }
  return <>
    <div class="dir-status">
      <Status account={p.account} />
      <span>{service ? "API tokens only" : signIn(p.account)}</span>{self() && <small>You</small>}
      <button class={p.account.disabled ? "launch-link" : "launch-link access-danger"} disabled={p.busy} onClick={toggle}>
        {p.account.disabled ? "Enable" : "Disable"}
      </button>
    </div>
    <Show when={p.account.issuer}>
      <dl class="dir-facts">
        <div><dt>Issuer</dt><dd>{p.account.issuer}</dd></div>
        <div><dt>Subject</dt><dd>{p.account.subject}</dd></div>
      </dl>
    </Show>
    <Show when={p.account.disabled}><p>Access is suspended. Saved memberships and grants will apply when enabled.</p></Show>
  </>
}

function Overview(p: DetailProps) {
  const team = p.page === "teams"
  const current = createMemo(() => new Map(p.catalog?.pipelines.map(pipe => [`${pipe.project}/${pipe.pipeline}`, pipe.current])))
  return <>
    <Show when={p.row.account}>{account => <AccountActions {...p} account={account()} />}</Show>
    <dl class="dir-facts">
      <div><dt>Identity</dt><dd><code>{p.row.name}</code></dd></div>
      <div><dt>{team ? "Team grants" : "Direct grants"}</dt><dd>{p.row.direct}
        <a class="link" href={permissionsHref("grants", p.row.name)}>Manage grants</a>
      </dd></div>
      <Show when={!team}>
        <div><dt>Inherited grants</dt><dd><a class="link" href={`${subjectHref(p.row.name)}?tab=access`}>{p.row.inherited} from teams</a></dd></div>
        <div><dt>Credentials</dt><dd><a class="link" href={`${subjectHref(p.row.name)}?tab=credentials`}>{p.row.tokens.length} active</a></dd></div>
      </Show>
    </dl>
    <Show when={p.page === "services"}>
      <h2><Workflow />Execution bindings <small>{p.row.pins.length}</small></h2>
      <Show when={p.row.pins.length} fallback={<p>No pipelines pinned to this service account.</p>}>
        <p class="dir-warning">{p.row.account?.disabled ? "These pipelines cannot run with a disabled execution account."
          : "Disabling this account blocks new runs of these pipelines."}</p>
        <AdminTable compact label="Execution bindings" rows={p.row.pins} columns={["Pipeline", "Pinned revision"]} empty="No bindings."
          searchText={b => `${b.scope} ${b.revision}`}>{b => <>
          <td><a class="link" href={boundaryHref(b.scope)}>{b.scope}</a></td>
          <td data-label="Revision"><code title={b.revision}>{short(b.revision || "")}</code>
            <Show when={current().has(b.scope) && current().get(b.scope) !== b.revision}> <small>Not current</small></Show>
          </td>
        </>}</AdminTable>
      </Show>
    </Show>
    <Memberships {...p} />
  </>
}

function Access(p: DetailProps) {
  const name = p.row.name
  const team = p.page === "teams"
  const grants = createMemo(() => p.grantsFor(name))
  const rights = createMemo(() => accessRows(grants(), p.state, p.catalog))
  const pipelines = createMemo(() => rights().filter(r => !r.scope.includes(":")))
  const workers = createMemo(() => rights().filter(r => r.kind === "Pool" || r.kind === "Agent"))
  const check = () => !team && !p.row.account?.disabled
  return <>
    <Show when={p.row.account?.disabled}><p class="dir-warning">Access is suspended. These assignments apply only when enabled.</p></Show>
    <h2><ShieldCheck />{team ? "Team grants" : "Assigned grants"} <small>{grants().length}</small>
      <a class="link" href={permissionsHref("grants", name)}>Manage grants</a>
    </h2>
    <AdminTable compact label="Assigned grants" rows={grants()} columns={["Role", "Scope", "Source"]}
      empty="No grants." searchText={g => `${g.role} ${g.scope} ${g.subject === name ? "Direct" : `Inherited ${g.subject}`}`}>{g => <>
      <td>{g.role}</td>
      <td data-label="Scope"><a class="link" href={permissionsHref("grants", g.subject, g.scope)}><code>{g.scope}</code></a></td>
      <td data-label="Source"><Show when={g.subject !== name} fallback="Direct">
        Inherited · <a class="link" href={subjectHref(g.subject)}>{g.subject}</a>
      </Show></td>
    </>}</AdminTable>
    <h2><Workflow />Projects &amp; pipelines
      <Show when={check()}><a class="link" href={permissionsHref("explorer", name)}>Check access</a></Show>
    </h2>
    <p class="hint">{team ? "Permissions contributed by this team." : "Combined permissions from direct and team grants."}
      {" "}Launch also depends on pipeline state, execution identity and placement.</p>
    <Show when={!p.catalog}><p>Catalog unavailable. Only named scopes are shown.</p></Show>
    <AdminTable compact label="Pipeline access" rows={pipelines()} columns={["Scope", "Actions", "Run as"]}
      searchText={r => `${r.scope} ${r.kind} ${r.actions.join(" ")} ${r.pin?.runAs || ""}`} empty="No project or pipeline permissions.">{r => <>
      <td>
        <a class="link" href={permissionsHref(check() && r.state ? "explorer" : "grants", name, r.scope)}>{r.scope}</a>
        <div class="hint">{r.kind}{r.kind === "Pipeline" && r.state !== "active" ? ` · ${r.state || "Not in catalog"}` : ""}</div>
      </td>
      <td data-label="Actions">{r.actions.join(", ")}</td>
      <td data-label="Run as"><Show when={r.pin} fallback={r.kind === "Pipeline" ? "Caller" : "—"}>{pin => <>
        <a class="link" href={subjectHref(pin().runAs!)}>{pin().runAs}</a>{" "}
        <a class="link" href={boundaryHref(r.scope)} title={pin().revision}>Pinned · {short(pin().revision || "")}</a>
      </>}</Show></td>
    </>}</AdminTable>
    <h2><Cpu />Pools &amp; agents</h2>
    <AdminTable compact label="Pool and agent access" rows={workers()} columns={["Scope", "Actions"]} empty="No pool or agent permissions."
      searchText={r => `${r.scope} ${r.pool || ""} ${r.actions.join(" ")}`}>{r => <>
      <td><code>{r.scope}</code><Show when={r.pool}><div class="hint">Pool · {r.pool}</div></Show></td>
      <td data-label="Actions">{r.actions.join(", ")}</td>
    </>}</AdminTable>
  </>
}

function Password(p: DetailProps & { account: Account }) {
  const [reset, setReset] = createSignal(false)
  let button!: HTMLButtonElement
  function cancel() {
    setReset(false)
    onSettled(() => button.focus())
  }
  function password(e: Submission) {
    const data = fields(e)
    const name = p.account.name
    if (confirm(`Set a local password for ${name} and revoke all tokens and sessions?${p.me.name === name ? " You will be signed out." : ""}`)) {
      p.save("password", { name, password: data.password }, cancel)
    }
  }
  return <Show when={reset()} fallback={
    <button ref={button} class="launch-link" disabled={p.busy} onClick={() => { p.dismiss(); setReset(true) }}>
      <KeyRound />{p.account.issuer && !p.account.hasPassword ? "Set local password" : "Reset password"}
    </button>
  }>
    <form class="sheet" method="post" onSubmit={password} onInput={p.dismiss}>
      <label>New password
        <input name="password" type="password" required autocomplete="new-password" ref={el => queueMicrotask(() => el.focus())} />
      </label>
      <p class="access-danger">This revokes all tokens and sessions.{p.account.issuer && " Local sign-in will also be available alongside OIDC."}</p>
      <div class="form-end">
        <button type="button" disabled={p.busy} onClick={() => { p.dismiss(); cancel() }}>Cancel</button>
        <button type="submit" class="primary" disabled={p.busy}>Set password</button>
      </div>
    </form>
  </Show>
}

function Credentials(p: DetailProps) {
  const label = p.page === "services" ? "Active tokens" : "Tokens & sessions"
  return <>
    <Show when={p.page === "accounts" && p.row.account}>{account => <Password {...p} account={account()} />}</Show>
    <h2><KeyRound />{label} <small>{p.row.tokens.length}</small>
      <a class="link" href={`#@access/tokens?all&owner=${encodeURIComponent(p.row.name)}`}>Manage tokens</a>
    </h2>
    <AdminTable compact label={label} rows={p.row.tokens} columns={["Type", "Label", "ID", "Expires"]} empty="No active credentials."
      searchText={t => `${t.session ? "Session" : "Token"} ${t.label} ${t.id}`}>{t => <>
      <td>{t.session ? "Session" : "Token"} {t.id === p.me.sessionID && <small class="access-good">This browser</small>}</td>
      <td data-label="Label">{t.label || "—"}</td><td data-label="ID"><code>{t.id}</code></td>
      <td data-label="Expires"><time>{dateTime(t.expires)}</time></td>
    </>}</AdminTable>
  </>
}

function Activity(p: { name: string }) {
  const params = new URLSearchParams({ q: p.name })
  const events = createQuery(() => true, () => request<AuditEvent[]>(`/api/audit?${params}`))
  return <>
    <h2><History />Recent matches<a class="link" href={auditHref(params)}>View audit log</a></h2>
    <Show when={events.loading}><p role="status">Loading activity…</p></Show>
    <Show when={events.error}><div class="error" role="alert">{events.error?.message} <button onClick={() => events.refetch()}>Retry</button></div></Show>
    <Show when={!events.loading && !events.error && events.data}>{rows =>
      <For each={rows().slice(0, 8)} fallback={<p>No matching activity.</p>}>{event =>
        <article class="dir-event">
          <div><a class="link" href={auditHref(params, { event: String(event.id) })}>{event.action}</a>
            <AdminStatus tone={resultTone(event.result)}>{event.result}</AdminStatus>
          </div>
          <p>{event.actor}{event.target && ` · ${event.target}`}</p>
          <time>{dateTime(event.at)}</time>
        </article>
      }</For>
    }</Show>
  </>
}

function Detail(p: DetailProps) {
  const tabs = p.page === "teams" ? ["Overview", "Access", "Activity"] : ["Overview", "Access", "Credentials", "Activity"]
  const tab = createMemo(() => {
    const current = new URLSearchParams(p.hash.split("?")[1]).get("tab")
    return tabs.find(label => label.toLowerCase() === current) || "Overview"
  })
  return <div class="dir-detail">
    <nav class="subnav dir-tabs" aria-label="Identity details">
      <For each={tabs}>{label =>
        <a aria-current={label === tab() ? "page" : undefined}
          href={subjectHref(p.row.name) + (label === "Overview" ? "" : `?tab=${label.toLowerCase()}`)}>{label}</a>
      }</For>
    </nav>
    <Switch>
      <Match when={tab() === "Overview"}><Overview {...p} /></Match>
      <Match when={tab() === "Access"}><Access {...p} /></Match>
      <Match when={tab() === "Credentials"}><Credentials {...p} /></Match>
      <Match when={tab() === "Activity"}><Activity name={p.row.name} /></Match>
    </Switch>
  </div>
}

function Inventory(p: Editor & { title: string; selected: string; rows: Entry[] }) {
  const team = p.page === "teams", service = p.page === "services"
  const filter = tableFilter()
  const [group, setGroup] = createSignal("")
  const [active, setActive] = createSignal("")
  const filters = team ? [
    { label: "With members", matches: (r: Entry) => !!r.members.length },
    { label: "Empty teams", matches: (r: Entry) => !r.members.length },
    { label: "No grants", matches: (r: Entry) => !r.direct },
  ] : [
    { label: "Enabled", matches: (r: Entry) => !r.account?.disabled },
    { label: "Disabled", matches: (r: Entry) => !!r.account?.disabled },
    service ? { label: "Pinned", matches: (r: Entry) => !!r.pins.length }
      : { label: "No team", matches: (r: Entry) => !r.members.length },
  ]
  const visible = createMemo(() => {
    const match = filters.find(f => f.label === active())?.matches
    const name = group()
    return match || name ? p.rows.filter(r => (!match || match(r)) && (!name || r.members.includes(name))) : p.rows
  })
  const totals = createMemo(() => {
    let grants = 0, credentials = 0, members = 0, pins = 0
    for (const row of p.rows) {
      grants += row.direct
      credentials += row.tokens.length
      members += row.members.length
      pins += row.pins.length
    }
    const summary = team ? `Memberships: ${members}` : service
      ? `Active tokens: ${credentials} · Pipeline bindings: ${pins}` : `Active credentials: ${credentials}`
    return `Direct grants: ${grants} · ${summary}`
  })
  const columns = team ? ["Team", "Members", "Accounts", "Roles", "Grants"] :
    [service ? "Service account" : "User", "Status", "Teams", service ? "Execution pins" : "Sign-in", "Grants", service ? "Tokens" : "Credentials"]
  return <div class="ad-list dir-inventory">
    <AdminTable label={p.title} rows={visible()} columns={columns} filter={filter} unit={columns[0].toLowerCase()}
      clear={active() || group() ? () => { setGroup(""); setActive("") } : undefined}
      empty={p.rows.length ? `No matching ${p.title.toLowerCase()}.` : `No ${p.title.toLowerCase()} yet.`}
      placeholder={team ? "Search teams, members or roles…" : service ? "Search name, team, role or pipeline…" : "Search name, team, status or role…"}
      searchText={r => [r.name, r.account?.disabled ? "Disabled" : r.account ? "Enabled" : "", r.account && !service ? signIn(r.account) : "",
        r.account?.issuer, r.account?.subject, r.members.join(" "), r.pins.map(b => b.scope).join(" "), ...r.roles].join(" ")}
      tools={<>
        <select aria-label={team ? "Team status" : "Account status"} value={active()}
          onChange={e => { setActive(e.currentTarget.value); filter.move(0) }}>
          <option value="">{team ? "All teams" : "All statuses"}</option>
          <For each={filters}>{item =>
            <option value={item.label}>{item.label} ({p.rows.reduce((n, r) => n + Number(item.matches(r)), 0)})</option>
          }</For>
        </select>
        <Show when={!team && p.state.teams?.length}>
          <div class="dir-group">
            <Choice label="Team" name="team" options={p.state.teams} optional placeholder="All teams" value={group()}
              change={v => { setGroup(v); filter.move(0) }} />
          </div>
        </Show>
      </>}>{r => {
      const name = r.name.slice(r.name.indexOf(":") + 1)
      const grants = r.direct + r.inherited
      return <>
        <td><a class="ad-open" href={subjectHref(r.name)} title={r.name} aria-current={r.name === p.selected ? "page" : undefined}>
          <Show when={team || service} fallback={<span class="dir-avatar" aria-hidden="true">{name.slice(0, 2).toUpperCase()}</span>}>
            <IdentityIcon name={r.name} />
          </Show>
          <span class="dir-name"><strong>{name}{r.name === p.me.name && " · You"}</strong><span>{r.name}</span></span>
          <ChevronRight class="dir-chevron" aria-hidden="true" />
        </a></td>
        <Show when={r.account} fallback={<td>{r.members.length} {r.members.length === 1 ? "member" : "members"}</td>}>{account =>
          <td><Status account={account()} /></td>
        }</Show>
        <td data-label={team ? "Accounts" : "Teams"}>
          <Show when={r.members.length} fallback="None">
            <For each={r.members.slice(0, 3)}>{(id, i) => <>{i() ? ", " : ""}
              <a href={subjectHref(id)} title={id}>{team ? id : id.slice(5)}</a>
            </>}</For>
            {r.members.length > 3 && ` +${r.members.length - 3}`}
          </Show>
        </td>
        <td class="ad-note" data-label={columns[3]}>
          <Show when={service} fallback={team ? [...r.roles].join(", ") || "None" : signIn(r.account!)}>
            <For each={r.pins.slice(0, 2)} fallback="None">{(b, i) => <>{i() ? ", " : ""}
              <a href={boundaryHref(b.scope)}>{b.scope}</a>
            </>}</For>
            {r.pins.length > 2 && ` +${r.pins.length - 2}`}
          </Show>
        </td>
        <td data-label="Grants"><a href={`${subjectHref(r.name)}?tab=access`}
          aria-label={`Access for ${r.name}, ${r.direct} direct grants, ${r.inherited} inherited`}>
          {grants}{r.inherited > 0 && <span class="ad-note"> · {r.direct} direct</span>}
        </a></td>
        <Show when={!team}><td data-label={service ? "Tokens" : "Credentials"}>
          <a href={`${subjectHref(r.name)}?tab=credentials`} aria-label={`${r.tokens.length} credentials for ${r.name}`}>{r.tokens.length}</a>
        </td></Show>
      </>
    }}</AdminTable>
    <Show when={p.rows.length}><p class="hint ad-totals">All {p.title.toLowerCase()} · {totals()}</p></Show>
  </div>
}

export function Directory(p: Editor) {
  const team = p.page === "teams", service = p.page === "services"
  const title = team ? "Teams" : service ? "Service accounts" : "Users"
  const icon = team ? Users : service ? Bot : UserRound
  const label = team ? "Create team" : service ? "Create service account" : "Create user"
  const selected = createMemo(() => {
    const raw = p.hash.split("?")[0].split("/").slice(2).join("/")
    try { return decodeURIComponent(raw) } catch { return raw }
  })
  const index = createMemo(() => directoryIndex(p.state, p.page))
  const rows = createMemo(() => [...index().values()])
  const grantsFor = createMemo(() => grantIndex(p.state))
  function close() {
    p.dismiss()
    location.hash = `#@access/${p.page}`
  }
  return <AdminPage title={title}
    actions={<a class="primary header-action" href={`#@access/${p.page}/new`} title={label} aria-label={label}><Plus /><span>{label}</span></a>}
    inspector={
      <AdminInspector open={selected()} title={selected() === "new" ? label : selected()} icon={icon} close={close}>
        <EditorError error={p.error} dismiss={p.dismiss} />
        <Show when={selected() !== "new"} fallback={<Create {...p} entries={index()} cancel={close} label={label} />}>
          <Show when={index().get(selected())} fallback={<p role="status">{team ? "Team" : "Account"} not found.</p>}>{row =>
            <Detail {...p} row={row()} grantsFor={grantsFor()} />
          }</Show>
        </Show>
      </AdminInspector>
    }>
    <Inventory {...p} title={title} selected={selected()} rows={rows()} />
  </AdminPage>
}
