import { createQuery } from "./query"
import { createEffect, createMemo, createSignal, For, lazy, Match, Show, Switch } from "solid-js"
import { Cpu, History, LogOut, RefreshCw, ShieldCheck, Workflow } from "@lucide/solid"
import type { AccessState, Agent, Token } from "./AdminAccess"
import { AdminTable, Choice, subjectHref } from "./AdminUI"
import { href, key, post, type Catalog } from "./catalog"
import { DataTable } from "./InsightUI"
import { CopyButton, createAction, dateTime, label, request } from "./model"
import { Profile, ChangePassword } from "./Profile"
import { signOut, type Me } from "./session"
import "./insights.css"
import "./access.css"

const AdminAccess = lazy(() => import("./AdminAccess"))

type Issued = { token: Token; secret: string }
type VisibleAgent = Agent & { canUse: boolean; canManage: boolean }
type Event = { id: number; at: number; actor: string; action: string; target: string; result: string }
type Props = { me: Me; hash: string; catalog?: Catalog }

function Effective(p: Props) {
  return <>
    <h2><ShieldCheck />Effective grants</h2>
    <p>Teams: {p.me.teams?.join(", ") || "None"}</p>
    <AdminTable compact label="Effective grants" rows={p.me.grants || []} columns={["Granted to", "Role", "Scope"]}
      searchText={g => `${g.subject} ${g.role} ${g.scope}`} empty="No direct or team grants.">{g =>
      <><td>{g.subject}</td><td data-label="Role">{g.role}</td><td data-label="Scope"><code>{g.scope}</code></td></>
    }</AdminTable>
    <h2><Workflow />Pipeline access</h2>
    <AdminTable compact label="Pipeline access" rows={p.catalog?.pipelines || []} columns={["Pipeline", "Effective actions", "Launch"]}
      searchText={pipe => `${key(pipe)} ${p.catalog?.permissions?.[key(pipe)]?.join(" ") || ""}`}
      empty={p.catalog ? "No visible pipelines." : "Pipeline access unavailable."}>{pipe =>
      <><td><a class="link" href={href(pipe)}>{key(pipe)}</a></td>
        <td data-label="Actions">{p.catalog?.permissions?.[key(pipe)]?.join(", ") || "—"}</td>
        <td data-label="Launch">{pipe.state !== "active" ? label(pipe.state) : p.me.admin || pipe.allowRun
          ? <small class="access-good">Allowed</small> : "Unavailable"}</td></>
    }</AdminTable>
  </>
}

type TokenProps = {
  rows: Token[]; admin?: AccessState; me: Me; sessions?: boolean; owner?: string
  refresh: () => void
}

function Tokens(p: TokenProps) {
  const action = createAction()
  const [issued, setIssued] = createSignal<Issued>()
  const [name, setName] = createSignal("")
  const owners = createMemo(() => p.admin?.accounts.filter(a => !a.disabled).map(a => a.name) || [])
  const filtered = createMemo(() => p.admin
    ? p.owner ? p.rows.filter(t => t.name === p.owner) : p.rows
    : p.rows.filter(t => !!t.session === !!p.sessions))
  function issue(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const form = e.currentTarget
    const data = new FormData(form)
    void action.run(async () => {
      const result = await post<Issued>("/api/access", {
        op: "issue", name: p.owner || data.get("name") || undefined, label: String(data.get("label")).trim(), ttl: String(data.get("ttl")).trim(),
      })
      setIssued(result)
      setName("")
    })
  }
  function revoke(t: Token) {
    if (!confirm(`Revoke ${t.session ? "session" : "token"} ${t.id} for ${t.name}?`)) return
    void action.run(async () => {
      if (t.id === p.me.sessionID) return signOut()
      await post("/api/access", { op: "revoke-token", id: t.id })
      p.refresh()
    })
  }
  return <>
    <Show when={p.owner}>{owner =>
      <div class="report-tools">
        <a class="link" href={subjectHref(owner())}>{owner()}</a>
        <a class="link" href="#@access/tokens?all">View all accounts</a>
      </div>
    }</Show>
    <Show when={!p.sessions} fallback={<p>Browser sessions last 12 hours. Revoking a session signs that browser out.</p>}>
      <Show when={!p.owner || owners().includes(p.owner)} fallback={<p>This account cannot receive API tokens.</p>}>
        <Show when={issued()} fallback={
          <form class="sheet access-bar" onSubmit={issue}>
            <Show when={p.admin && !p.owner}>
              <Choice label="Owner" name="name" placeholder="Choose an account" options={owners()} value={name()} change={setName} />
            </Show>
            <label>Token label<input name="label" placeholder="CLI on laptop" required /></label>
            <label><span>Lifetime <span class="hint">1s to 8760h</span></span><input name="ttl" value="720h" required /></label>
            <button class="primary" type="submit" disabled={action.busy()}>Issue token</button>
          </form>
        }>{result =>
          <section class="sheet token-secret" aria-labelledby="issued-token">
            <strong id="issued-token" tabindex="-1" ref={el => queueMicrotask(() => el.focus())}>Token for {result().token.name}</strong>
            <p role="status">Copy this secret now. You won’t be able to view it again.</p>
            <div><code>{result().secret}</code><CopyButton what="token" value={result().secret} />
              <button class="primary" onClick={() => { setIssued(undefined); p.refresh() }}>Done</button></div>
          </section>
        }</Show>
      </Show>
      <p>API tokens inherit the owner’s permissions. Password-based CLI logins also appear here as tokens labeled <code>cli</code>.</p>
    </Show>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <AdminTable label="Active credentials" rows={filtered()} columns={["Label", "Owner", "ID", "Expires", "Action"]}
      empty="No active credentials." placeholder="Search label, owner or ID…" searchText={t => `${t.label} ${t.name} ${t.id}`}
      tools={<button class="icon" aria-label="Refresh credentials" title="Refresh credentials" disabled={!!issued()} onClick={p.refresh}><RefreshCw /></button>}>{t =>
      <><td>{t.label || "—"} <Show when={t.id === p.me.sessionID} fallback={p.admin && <small>{t.session ? "Session" : "Token"}</small>}>
        <small class="access-good">This browser</small>
      </Show></td><td data-label="Owner">{t.name}</td>
        <td data-label="ID"><code>{t.id}</code></td><td data-label="Expires"><time>{dateTime(t.expires)}</time></td>
        <td><button class="access-danger" aria-label={`Revoke ${t.session ? "session" : "token"} ${t.id} for ${t.name}`}
          disabled={action.busy() || !!issued()} onClick={() => revoke(t)}>Revoke</button></td></>
    }</AdminTable>
  </>
}

function Agents() {
  const agents = createQuery(() => true, () => request<VisibleAgent[]>("/api/agents"))
  const action = createAction()
  function toggle(a: VisibleAgent) {
    void action.run(async () => {
      await post("/api/control", { action: a.draining ? "undrain" : "drain", id: a.id })
      await agents.refetch()
    })
  }
  return <>
    <div class="report-tools">
      <h2><Cpu />Agents and pools</h2>
      <button class="icon" title="Refresh agents" aria-label="Refresh agents" onClick={() => agents.refetch()} disabled={agents.loading}><RefreshCw /></button>
    </div>
    <Show when={action.error() || agents.error}><div class="error" role="alert">{action.error() || agents.error?.message}</div></Show>
    <Show when={agents.loading}><p role="status">Loading agents…</p></Show>
    <Show when={!agents.error && agents.data}>{rows =>
      <AdminTable label="Agents and pools" rows={rows()} columns={["Agent", "Pool", "Status", "Your access", "Admission"]}
        searchText={a => `${a.id} ${a.pool}`} empty="No visible agents.">{a =>
        <><td>{a.id}</td><td data-label="Pool">{a.pool || "—"}</td>
          <td data-label="Status"><small class={a.online && !a.disabled ? "access-good" : ""}>{a.disabled ? "Disabled" : a.online ? "Online" : "Offline"}</small>{a.draining && " · Draining"}</td>
          <td data-label="Your access">{["view", a.canUse && "use", a.canManage && "manage"].filter(Boolean).join(", ")}</td>
          <td data-label="Admission"><Show when={a.canManage && a.online && !a.disabled} fallback="—">
            <button class="link" aria-label={`${a.draining ? "Resume" : "Drain"} ${a.id}`} disabled={action.busy()} onClick={() => toggle(a)}>{a.draining ? "Resume" : "Drain"}</button>
          </Show></td></>
      }</AdminTable>
    }</Show>
  </>
}

function Audit() {
  const [page, setPage] = createSignal({ q: "", cursors: [] as number[] })
  const events = createQuery(page, ({ q, cursors }) => {
    const params = new URLSearchParams({ q })
    if (cursors.length) params.set("before", String(cursors.at(-1)))
    return request<Event[]>(`/api/audit?${params}`)
  })
  return <>
    <h2><History />Audit history</h2>
    <form class="sheet access-bar" onSubmit={e => {
      e.preventDefault()
      setPage({ q: String(new FormData(e.currentTarget).get("q")).trim(), cursors: [] })
    }}>
      <label>Search audit history<input type="search" name="q" placeholder="Actor, action, target or result" /></label>
      <button type="submit" class="primary">Search</button>
    </form>
    <Show when={events.loading}><p role="status">Loading audit history…</p></Show>
    <Show when={events.error}><div role="alert" class="error">{events.error?.message} <button onClick={() => events.refetch()}>Retry</button></div></Show>
    <Show when={!events.error && !events.loading && events.data}>{rows => <>
      <DataTable label="Audit history" rows={rows()} limit={100} columns={["Time", "Actor", "Action", "Target", "Result"]} empty="No matching events.">{event =>
        <><td><time title={`Event ${event.id}`}>{dateTime(event.at)}</time></td><td data-label="Actor">{event.actor}</td>
          <td data-label="Action">{event.action}</td><td data-label="Target">{event.target || "—"}</td>
          <td data-label="Result"><small class={event.result === "ok" || event.result === "accepted" ? "access-good" : ""}>{event.result}</small></td></>
      }</DataTable>
      <Show when={page().cursors.length || rows().length === 100}>
        <div class="history-pager">
          <button disabled={!page().cursors.length} onClick={() => setPage(p => ({ ...p, cursors: p.cursors.slice(0, -1) }))}>Newer</button>
          <button disabled={rows().length < 100} onClick={() => setPage(p => ({ ...p, cursors: [...p.cursors, rows().at(-1)!.id] }))}>Older</button>
        </div>
      </Show>
    </>}</Show>
  </>
}

function Settings(p: { me: Me }) {
  return <>
    <h2><ShieldCheck />Authentication</h2>
    <div class="sheet access-settings">
      <Show when={p.me.managed} fallback={<>
        <strong>Trusted local mode</strong>
        <p>Anyone who can reach this coordinator has administrator access. Create the first administrator to require sign-in and manage permissions.</p>
        <a class="primary" href="#@access/setup">Enable sign-in</a>
      </>}>
        <strong>Sign-in required</strong>
        <p>{p.me.tokenAuth
          ? "The coordinator accepts the configured administrator token for recovery. Keep it private."
          : "Sign-in stays enabled in this database across restarts. Keep an active administrator with a password."}</p>
        <p>To recover access, start the coordinator with a private <code>NEBULA_TOKEN</code> and use the CLI to reset an administrator’s password.</p>
        <a class="link" href="#@access/tokens?all">Manage all tokens and sessions</a>
      </Show>
    </div>
    <h2>OpenID Connect</h2>
    <div class="sheet access-settings">
      <strong>{p.me.oidc ? "Configured" : "Not configured"}</strong>
      <p>Set the issuer, client ID, secret environment variable and redirect URL in the coordinator’s <code>oidc</code> configuration.
        Restart with <code>--config</code> and <code>NEBULA_TOKEN</code>, then map each person’s issuer and subject in Users.</p>
      <Show when={p.me.managed}><a class="link" href="#@access/accounts">Manage users</a></Show>
    </div>
    <h2>Coordinator</h2>
    <div class="sheet access-settings">
      <strong>Server address</strong>
      <div class="command"><code>{location.origin}</code><CopyButton what="server address" value={location.origin} /></div>
      <p>Use this address with <code>nebula login</code> or <code>NEBULA_SERVER</code>.</p>
    </div>
  </>
}

const adminPages = ["accounts", "services", "teams", "grants", "boundaries"]
const titles: Record<string, string> = {
  me: "My profile", tokens: "API tokens", password: "Change password", sessions: "Sessions", agents: "Agents",
  accounts: "Users", services: "Service accounts", teams: "Teams", grants: "Permissions", boundaries: "Permissions",
  audit: "Audit log", settings: "Settings",
}

export default function Access(p: Props) {
  const action = createAction()
  const page = createMemo(() => p.hash.split("?")[0].split("/")[1] || "me")
  const query = createMemo(() => new URLSearchParams(p.hash.split("?")[1]))
  const manage = () => p.me.admin && p.me.managed
  const personal = () => p.me.managed && !p.me.name.startsWith("system:")
  const allTokens = () => page() === "tokens" && manage() && (query().has("all") || !personal())
  const credentials = () => page() === "tokens" || page() === "sessions"
  const tabs = createMemo(() => {
    if (page() === "grants" || page() === "boundaries") return ["grants", "boundaries"]
    if (personal() && !allTokens() && (page() === "me" || page() === "password" || credentials())) {
      return ["me", ...(p.me.hasPassword && p.me.session ? ["password"] : []), "sessions", "tokens"]
    }
    return []
  })
  const state = createQuery(
    () => manage() && (adminPages.includes(page()) || allTokens()),
    () => request<AccessState>("/api/access"))
  const own = createQuery(
    () => credentials() && personal() && !allTokens(), () => request<Token[]>("/api/tokens"))
  let scroll!: HTMLDivElement
  createEffect(() => p.hash, () => { scroll.scrollTop = 0 })
  return <div ref={scroll} class="catalog scroll"><div class="catalog-body insights access">
    <div class="catalog-title">
      <h1>{allTokens() ? "All tokens and sessions" : titles[page()]}</h1>
      <Show when={p.me.session && page() === "me"}>
        <button class="launch-link" disabled={action.busy()} onClick={() => action.run(signOut)}><LogOut />Sign out</button>
      </Show>
      <Show when={manage() && credentials() && personal()}>
        <a class="launch-link" href={allTokens() ? "#@access/tokens" : "#@access/tokens?all"}>
          {allTokens() ? "My API tokens" : "Manage all tokens and sessions"}
        </a>
      </Show>
    </div>
    <Show when={tabs().length}>
      <nav class="subnav" aria-label={adminPages.includes(page()) ? "Permissions" : "Personal settings"}>
        <For each={tabs()}>{item =>
          <a aria-current={page() === item ? "page" : undefined} href={item === "me" ? "#@access" : `#@access/${item}`}>
            {item === "grants" ? "Roles and grants" : item === "boundaries" ? "Execution boundaries" : titles[item]}
          </a>
        }</For>
      </nav>
    </Show>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <Show when={state.loading || own.loading}><p role="status">Loading access…</p></Show>
    <Show when={state.error || own.error}>{error =>
      <div role="alert" class="error">{error().message} <button onClick={() => state.error ? state.refetch() : own.refetch()}>Retry</button></div>
    }</Show>
    <Switch>
      <Match when={page() === "me"}><Profile me={p.me} /><Effective {...p} /></Match>
      <Match when={page() === "password" && p.me.hasPassword && p.me.session}><ChangePassword me={p.me} /></Match>
      <Match when={credentials() && (personal() || manage()) && p.hash} keyed>{_route =>
        <Show when={allTokens()} fallback={
          <Show when={!own.error && own.data}>{rows =>
            <Tokens rows={rows()} me={p.me} sessions={page() === "sessions"} refresh={() => void own.refetch()} />
          }</Show>
        }>
          <Show when={!state.error && state.data}>{all =>
            <Tokens rows={all().tokens} admin={all()} me={p.me} owner={query().get("owner") || ""} refresh={() => void state.refetch()} />
          }</Show>
        </Show>
      }</Match>
      <Match when={page() === "agents" && p.me} keyed><Agents /></Match>
      <Match when={p.me.admin && page() === "audit"}><Audit /></Match>
      <Match when={p.me.admin && page() === "settings"}><Settings me={p.me} /></Match>
      <Match when={manage() && adminPages.includes(page()) && page()} keyed>{section =>
        <Show when={!state.error && state.data}>{data =>
          <AdminAccess state={data()} catalog={p.catalog} page={section} hash={p.hash} me={p.me} scope={query().get("scope") || ""}
            refresh={state.refetch} />
        }</Show>
      }</Match>
    </Switch>
  </div></div>
}
