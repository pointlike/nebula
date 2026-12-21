import { createMemo, createSignal, For, lazy, onSettled, Show } from "solid-js"
import {
  Activity, ArrowRight, ChevronRight, KeyRound, LogOut,
  MonitorSmartphone, Plus, RefreshCw, Server, ShieldCheck, SlidersHorizontal, UsersRound,
} from "@lucide/solid"
import type { AccessState, Token } from "../AdminAccess"
import { AdminStatus, AdminTable, Choice, fields, subjectHref, tableFilter, type Submission } from "../AdminUI"
import { post, type Catalog } from "../catalog"
import { CopyButton, createAction, dateTime, duration, request } from "../model"
import { ChangePassword, Profile } from "../Profile"
import { personal } from "../navRoutes"
import { createQuery } from "../query"
import { signOut, type Me } from "../session"
import { AccountDialog } from "./AccountDialog"
import { AccountSection } from "./AccountSection"
import { AdminPage } from "./Layout"
import { settingsHref, settingsViews } from "./routes"
import { credentialCounts, credentials, expiry, noFilters, type CredentialFilters } from "./accountState"
import "./account.css"

const Operations = lazy(() => import("./Operations"))
const ScopedAgents = lazy(() => import("./ScopedAgents"))

type Props = {
  page: string; hash: string; me: Me; catalog?: Catalog; admin?: AccessState; tokens?: Token[]
  server?: string; refresh: () => Promise<void>
}

export function Account(p: Props) {
  if (p.page === "agents") return <ScopedAgents />
  if (p.page === "settings") return <Settings {...p} />
  if (p.page === "tokens" || p.page === "sessions") return <Credentials {...p} />
  if (p.page === "password") return <AdminPage title="Change password">
    <ChangePassword me={p.me} />
  </AdminPage>

  const action = createAction()
  const [logout, confirm] = createSignal(false)
  return <AdminPage title="My profile" actions={
    <Show when={p.me.session}>
      <button class="launch-link header-action" title="Sign out" aria-label="Sign out" aria-haspopup="dialog"
        disabled={action.busy()} onClick={() => { action.clearError(); confirm(true) }}>
        <LogOut /><span>Sign out</span>
      </button>
    </Show>
  }>
    <Profile me={p.me} catalog={p.catalog} />
    <Show when={logout()}>
      <AccountDialog title="Sign out of this browser?" busy={action.busy()} close={() => confirm(false)}>
        <p>Other sessions and API tokens will stay active.</p>
        <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
        <footer>
          <button class="launch-link" disabled={action.busy()} onClick={() => confirm(false)}>Cancel</button>
          <button class="primary" disabled={action.busy()} onClick={() => action.run(signOut)}>Sign out</button>
        </footer>
      </AccountDialog>
    </Show>
  </AdminPage>
}

type Issued = { token: Token; secret: string }

function IssueToken(p: {
  owners?: string[]; owner: string; initial: string; close: () => void; done: () => void
}) {
  const action = createAction()
  const [name, setName] = createSignal(p.initial)
  const [issued, setIssued] = createSignal<Issued>()
  function issue(e: Submission) {
    const data = fields(e)
    const owner = p.owner || data.name
    void action.run(async () => {
      if (p.owners && !p.owners.includes(owner)) throw new Error("Choose an enabled account.")
      const result = await post<Issued>("/api/access", {
        op: "issue", name: p.owners ? owner : undefined, label: data.label.trim(), ttl: data.ttl.trim(),
      })
      setIssued(result)
    })
  }
  // Keep the secret local to this dialog. Only Done can dismiss it; a
  // backdrop click must not throw away the sole copy or trigger a refetch.
  return <AccountDialog title={issued() ? "Token issued" : "Issue token"} close={issued() ? undefined : p.close} busy={action.busy()}>
    <Show when={issued()} fallback={
      <form method="post" class="ac-issue" autocomplete="off" aria-label="Issue token" onSubmit={issue} onInput={action.clearError}>
        <p>API tokens inherit all of the owner’s permissions. The secret appears only once.</p>
        <Show when={p.owners && !p.owner} fallback={<p>Owner · <strong>{p.owner}</strong></p>}>
          <Choice label="Owner" name="name" placeholder="Choose an account" options={p.owners!} value={name()} change={setName} />
        </Show>
        <label>Token label<input name="label" placeholder="CLI on laptop" required pattern=".*\S.*" /></label>
        <label>Lifetime<input name="ttl" value="720h" required list="ac-lifetimes" aria-describedby="ac-lifetime" spellcheck={false} />
          <datalist id="ac-lifetimes">
            <option value="24h">1 day</option><option value="168h">7 days</option><option value="720h">30 days</option>
            <option value="2160h">90 days</option><option value="8760h">365 days</option>
          </datalist>
          <span class="hint" id="ac-lifetime">1s to 8760h. For example, 30m or 720h (30 days).</span>
        </label>
        <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
        <footer>
          <button type="button" class="launch-link" disabled={action.busy()} onClick={p.close}>Cancel</button>
          <button type="submit" class="primary" disabled={action.busy()}>{action.busy() ? "Issuing…" : "Issue token"}</button>
        </footer>
      </form>
    }>{result => {
      let notice!: HTMLParagraphElement
      onSettled(() => notice.focus())
      return <>
        <p ref={notice} tabindex="-1" role="status">Copy this secret for <strong>{result().token.name}</strong> now.
          You won’t be able to view it again.</p>
        <div class="ac-secret"><code>{result().secret}</code><CopyButton what="token" value={result().secret} /></div>
        <footer><button class="primary" onClick={p.done}>Done</button></footer>
      </>
    }}</Show>
  </AccountDialog>
}

const kind = (t: Token) => t.session ? "Browser session" : "API token"

type Selection = { token: Token; revoking: boolean }

function CredentialDetails(p: Selection & { self: boolean; close: () => void; done: () => void }) {
  const action = createAction()
  const t = p.token
  const [review, confirm] = createSignal(p.revoking)
  const revokeLabel = t.session ? "Revoke session" : "Revoke token"
  function revoke() {
    void action.run(async () => {
      if (p.self) return signOut()
      await post("/api/access", { op: "revoke-token", id: t.id })
      p.done()
    })
  }
  return <AccountDialog title={review() ? `${revokeLabel}?` : kind(t)} close={p.close} busy={action.busy()}>
    <dl class="ad-metadata">
      <div><dt>{t.session ? "Browser" : "Label"}</dt><dd>{t.label || kind(t)}</dd></div>
      <div><dt>Owner</dt><dd>{t.name}</dd></div>
      <div><dt>Public ID</dt><dd><code>{t.id}</code></dd></div>
      <div><dt>Expires</dt><dd>{dateTime(t.expires)}</dd></div>
    </dl>
    <Show when={review()}>
      <p role="alert">{p.self ? "This will sign you out here." : t.session ? "That browser will be signed out." : "Clients using this token will lose access."}</p>
    </Show>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <footer>
      <button class="launch-link" disabled={action.busy()} onClick={p.close}>Cancel</button>
      <button class="access-danger" disabled={action.busy()} onClick={() => review() ? revoke() : confirm(true)}>
        {review() ? p.revoking ? "Revoke" : "Confirm revocation" : revokeLabel}
      </button>
    </footer>
  </AccountDialog>
}

function Credentials(p: Props) {
  const sessions = p.page === "sessions"
  const title = p.admin ? "All tokens and sessions" : sessions ? "Sessions" : "API tokens"
  const pinned = p.admin ? new URLSearchParams(p.hash.split("?")[1]).get("owner") || "" : ""
  const owners = createMemo(() => p.admin?.accounts.filter(a => !a.disabled).map(a => a.name) || [])
  const canIssue = () => !sessions && (!p.admin || (pinned ? owners().includes(pinned) : owners().length > 0))
  const rows = createMemo(() => {
    if (!p.admin) return (p.tokens || []).filter(t => !!t.session === sessions)
    const all = p.admin.tokens || []
    return pinned ? all.filter(t => t.name === pinned) : all
  })
  const table = tableFilter()
  const [filters, setFilters] = createSignal(noFilters)
  const [now, setNow] = createSignal(Date.now() * 1000)
  onSettled(() => {
    const clock = setInterval(() => { if (!document.hidden) setNow(Date.now() * 1000) }, 60_000)
    return () => clearInterval(clock)
  })
  const counts = createMemo(() => credentialCounts(rows(), now()))
  const visible = createMemo(() => credentials(rows(), filters(), now(), p.me.sessionID))
  const filtered = () => !!(filters().type || filters().status || filters().owner)
  function filter(change: Partial<CredentialFilters>) {
    setFilters(previous => ({ ...previous, ...change }))
    table.move(0)
  }
  function clear() {
    filter(noFilters)
    table.search("")
  }

  const action = createAction()
  const [message, notify] = createSignal("")
  const [issuing, issue] = createSignal(false)
  const [selection, select] = createSignal<Selection>()
  let refreshButton!: HTMLButtonElement, issueButton!: HTMLButtonElement
  function refresh(message = "") {
    notify(message)
    return action.run(async () => {
      await p.refresh()
      setNow(Date.now() * 1000)
    })
  }
  async function done(revoked?: Token) {
    select(undefined)
    issue(false)
    await refresh(revoked ? `${revoked.session ? "Session" : "Token"} ${revoked.id} revoked for ${revoked.name}.` : "")
    onSettled(() => (revoked ? refreshButton : issueButton)?.focus())
  }
  const status = (t: Token) => expiry(t, now())

  return <AdminPage title={title}
    actions={<>
      <button class="icon" ref={refreshButton} aria-label="Refresh credentials" title="Refresh credentials"
        disabled={action.busy()} onClick={() => refresh()}><RefreshCw /></button>
      <Show when={canIssue()}>
        <button class="primary header-action" ref={issueButton} disabled={action.busy()} aria-haspopup="dialog"
          title="Issue token" aria-label="Issue token" onClick={() => issue(true)}>
          <Plus /><span>Issue token</span>
        </button>
      </Show>
    </>}>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <Show when={message()}><div class="ac-success" role="status">{message()}</div></Show>
    <Show when={pinned}>
      <div class="ac-owner"><a class="link" href={subjectHref(pinned)}>{pinned}</a>
        <a class="link ac-jump" href="#@access/tokens?all">View all accounts <ChevronRight /></a></div>
    </Show>
    <Show when={!sessions && !canIssue()}><p>This account cannot receive API tokens.</p></Show>
    <p class="ac-intro">
      <Show when={!p.admin}><strong>{p.me.name}</strong> · </Show>
      <Show when={!sessions}>Tokens inherit the owner’s permissions. Password-based CLI logins appear as <code>cli</code>. </Show>
      <Show when={sessions || p.admin}>Browser sessions last 12 hours. Revoking a session signs that browser out.</Show>
    </p>
    <Show when={p.admin}>
      <div class="ac-summary" role="group" aria-label="Credential filters">
        <button aria-pressed={!filtered() && !table.query() ? "true" : "false"} onClick={clear}>
          <ShieldCheck />Credentials <strong>{rows().length}</strong>
        </button>
        <button aria-pressed={filters().type === "token" ? "true" : "false"}
          onClick={() => filter({ type: filters().type === "token" ? "" : "token" })}>
          <KeyRound />API tokens <strong>{counts().tokens}</strong>
        </button>
        <button aria-pressed={filters().type === "session" ? "true" : "false"}
          onClick={() => filter({ type: filters().type === "session" ? "" : "session" })}>
          <MonitorSmartphone />Sessions <strong>{counts().sessions}</strong>
        </button>
        <button aria-pressed={filters().status === "soon" ? "true" : "false"}
          onClick={() => filter({ status: filters().status === "soon" ? "" : "soon" })}>
          Expires within 24h <strong>{counts().soon}</strong>
        </button>
      </div>
    </Show>
    <div class="ad-list ac-credentials">
      <AdminTable label="Active credentials" rows={visible()}
        columns={[p.admin ? "Credential" : sessions ? "Browser" : "Token", ...(p.admin ? ["Owner"] : []), "Public ID", "Expires", "Action"]}
        filter={table} clear={filtered() ? clear : undefined}
        placeholder={p.admin ? "Search label, owner or ID…" : sessions ? "Search browser or ID…" : "Search label or ID…"}
        searchText={t => `${t.label} ${t.name} ${t.id} ${kind(t)}`}
        empty={rows().length ? "No credentials match these filters." : "No active credentials."} tools={<>
          <Show when={p.admin && !pinned}>
            <div class="ac-choice">
              <Choice label="Account" optional name="owner" placeholder="All accounts" options={owners()} value={filters().owner}
                change={owner => filter({ owner })} />
            </div>
          </Show>
          <Show when={p.admin}>
            <select aria-label="Credential type" value={filters().type} onChange={e => filter({ type: e.currentTarget.value })}>
              <option value="">All types</option><option value="token">API tokens</option><option value="session">Sessions</option>
            </select>
          </Show>
          <select aria-label="Credential status" value={filters().status} onChange={e => filter({ status: e.currentTarget.value })}>
            <option value="">{p.admin ? "All statuses" : sessions ? "All browsers" : "All lifetimes"}</option>
            <Show when={p.me.sessionID && (sessions || p.admin)}><option value="current">This browser</option></Show>
            <Show when={sessions && p.me.sessionID}><option value="others">Other browsers</option></Show>
            <Show when={!sessions}><option value="soon">Expires within 24h</option><option value="later">Over 24h left</option></Show>
            <Show when={counts().expired || filters().status === "expired"}><option value="expired">Expired since refresh</option></Show>
          </select>
        </>}>{t =>
        <><td><div class="ac-credential">
          {t.session ? <MonitorSmartphone /> : <KeyRound />}
          <div>
            <Show when={p.admin} fallback={<strong>{t.label || kind(t)}</strong>}>
              <button class="ac-open" aria-haspopup="dialog" aria-label={`View ${kind(t)} ${t.id} for ${t.name}`}
                disabled={action.busy()} onClick={() => select({ token: t, revoking: false })}>{t.label || kind(t)}</button>
            </Show>
            <Show when={t.id === p.me.sessionID} fallback={p.admin && <span class="ad-note">{t.session ? "Session" : "Token"}</span>}>
              <span class="ac-current">This browser</span>
            </Show>
          </div>
        </div></td>
          <Show when={p.admin}><td data-label="Owner"><a class="link" href={subjectHref(t.name)}>{t.name}</a></td></Show>
          <td data-label="Public ID"><code>{t.id}</code></td>
          <td data-label="Expires"><time>{dateTime(t.expires)}</time>
            <Show when={status(t) === "expired"} fallback={
              <Show when={(p.admin || !t.session) && status(t) === "soon"}>
                <span class="ac-soon">Within 24h</span>
              </Show>
            }><span class="ac-soon">Expired</span></Show>
          </td>
          <td><button class="access-danger" aria-label={`Revoke ${t.session ? "session" : "token"} ${t.id} for ${t.name}`}
            aria-haspopup="dialog" disabled={action.busy()} onClick={() => select({ token: t, revoking: true })}>Revoke</button></td></>
      }</AdminTable>
    </div>
    <Show when={p.me.admin && personal(p.me)}>
      <a class="link ac-jump ac-all" href={p.admin ? "#@access/tokens" : "#@access/tokens?all"}>
        {p.admin ? "My API tokens" : "All tokens and sessions"} <ArrowRight />
      </a>
    </Show>
    <Show when={issuing()}>
      <IssueToken owners={p.admin ? owners() : undefined} owner={p.admin ? pinned : p.me.name}
        initial={owners().includes(filters().owner) ? filters().owner : ""}
        close={() => issue(false)} done={() => done()} />
    </Show>
    <Show when={selection()} keyed>{item =>
      <CredentialDetails {...item} self={item.token.session && item.token.id === p.me.sessionID}
        close={() => select(undefined)} done={() => done(item.token)} />
    }</Show>
  </AdminPage>
}

function Diagnostics(p: { catalog?: Catalog }) {
  const [attempt, check] = createSignal(0)
  const probes = createQuery(() => attempt() || false, () => Promise.allSettled([
    request<void>("/healthz", { cache: "no-store" }), request<void>("/readyz", { cache: "no-store" }),
  ]))
  return <AccountSection title="Diagnostics" icon={Activity} hint={<>
    <code>/healthz</code> checks that the coordinator is live. <code>/readyz</code> also checks history and whether the coordinator is draining.
  </>}>
    <div class="ac-links">
      <button class="launch-link" disabled={probes.loading} onClick={() => check(n => n + 1)}>
        <RefreshCw />{probes.loading ? "Checking…" : "Check health"}
      </button>
      <a class="link" href="#@insights/system">System metrics <ArrowRight /></a>
    </div>
    <div class="ac-links" role="status">
      <Show when={!probes.loading && probes.data}>{results => <>
        <AdminStatus tone={results()[0].status === "fulfilled" ? "green" : "red"}>
          {results()[0].status === "fulfilled" ? "Live" : "Health check failed"}
        </AdminStatus>
        <AdminStatus tone={results()[1].status === "fulfilled" ? "green" : "amber"}>
          {results()[1].status === "fulfilled" ? "Ready" : "Readiness check failed"}
        </AdminStatus>
      </>}</Show>
      <Show when={p.catalog} fallback={<p>Catalog diagnostics unavailable.</p>}>
        <Show when={!p.catalog?.diagnostics?.length}><p>No catalog issues reported.</p></Show>
      </Show>
    </div>
    <Show when={p.catalog?.diagnostics?.length}>
      <div class="ad-list ac-table">
        <AdminTable compact label="Catalog diagnostics" rows={p.catalog?.diagnostics || []} columns={["Catalog diagnostics"]}
          searchText={text => text} empty="No catalog issues reported.">{text => <td>{text}</td>}</AdminTable>
      </div>
    </Show>
  </AccountSection>
}

function Settings(p: Props) {
  const query = createMemo(() => new URLSearchParams(p.hash.split("?")[1]))
  const view = createMemo(() => settingsViews.find(tab => tab.id === query().get("view"))?.id)
  return <AdminPage title="Settings" actions={
    <a class="link ac-jump" href="#@access/audit">Audit log <ArrowRight /></a>
  } tabs={
    <nav class="subnav ac-tabs" aria-label="Settings">
      <a href="#@access/settings" aria-current={!view() ? "page" : undefined}>General</a>
      <For each={settingsViews}>{tab =>
        <a href={settingsHref(tab.id)} aria-current={view() === tab.id ? "page" : undefined}>{tab.name}</a>
      }</For>
    </nav>
  }>
    <Show when={view() && p.hash} keyed fallback={<General {...p} />}>{_hash =>
      <Operations view={view()!} project={query().get("project") || ""} catalog={p.catalog} />
    }</Show>
  </AdminPage>
}

function General(p: Props) {
  const server = p.server ?? location.origin
  return <>
    <AccountSection title="Coordinator" icon={Server} hint={<>
      Use this address with <code>nebula login</code> or set <code>NEBULA_SERVER</code> in your terminal.
    </>}>
      <div class="ac-info">
        <span>Server address</span>
        <div class="ac-copy"><code>{server}</code><CopyButton what="server address" value={server} /></div>
      </div>
      <Show when={p.catalog?.timeoutMs}>{ms =>
        <div class="ac-info"><span>Run timeout limit</span><strong>{duration(ms() * 1000)}</strong></div>
      }</Show>
    </AccountSection>
    <AccountSection title="Authentication" icon={ShieldCheck} hint={p.me.managed
      ? "Keep an enabled administrator with a local password. Sign-in stays enabled in this database across restarts."
      : "Anyone who can reach this coordinator has administrator access. Create the first administrator to require sign-in and manage permissions."
    }>
      <div class="ac-info">
        <span>Browser access</span>
        <AdminStatus tone={p.me.managed ? "green" : "amber"}>{p.me.managed ? "Sign-in required" : "Trusted local mode"}</AdminStatus>
      </div>
      <Show when={p.me.managed} fallback={<a class="primary" href="#@access/setup">Enable sign-in <ChevronRight /></a>}>
        <div class="ac-links">
          <a class="link" href="#@access/accounts"><UsersRound />Manage users</a>
          <a class="link" href="#@access/tokens?all"><KeyRound />All tokens and sessions</a>
        </div>
      </Show>
    </AccountSection>
    <AccountSection title="File and environment settings" icon={SlidersHorizontal}
      hint="Restart the coordinator after changing its configuration file or environment.">
      <div class="ac-info"><span>OpenID Connect</span><strong>{p.me.oidc ? "Configured" : "Not configured"}</strong></div>
      <div class="ac-info"><span>Administrator recovery</span><strong>{p.me.tokenAuth ? "Recovery token enabled" : "No recovery token"}</strong></div>
      <details class="ac-details">
        <summary>Configuration details</summary>
        <p>Set the issuer, client ID, secret environment variable and redirect URL under <code>oidc</code>. Register the exact redirect URL with the provider.</p>
        <p>Start with <code>--config</code> and <code>NEBULA_TOKEN</code>, then map each person’s issuer and subject in Users.
          <Show when={p.me.managed}> <a class="link" href="#@access/accounts">Manage users</a></Show></p>
        <p>To recover access, start the coordinator on the same database with a private <code>NEBULA_TOKEN</code>. Keep it secret.</p>
        <p>Set the same token and <code>NEBULA_SERVER</code> in an administration terminal, then reset an administrator’s password:</p>
        <code>nebula user password NAME &lt; new-password-file</code>
        <p>Unset the token in the terminal before testing sign-in.</p>
      </details>
      <details class="ac-details">
        <summary>Live settings</summary>
        <p>Change operational policies without restarting the coordinator. Settings managed in TypeScript are read-only here.</p>
        <div class="ac-links">
          <For each={settingsViews}>{tab =>
            <a class="link" href={settingsHref(tab.id)}><tab.icon />{tab.name}</a>
          }</For>
        </div>
      </details>
    </AccountSection>
    <Diagnostics catalog={p.catalog} />
  </>
}
