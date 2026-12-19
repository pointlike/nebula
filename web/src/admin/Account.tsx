import { createMemo, createSignal, For, lazy, onSettled, Show } from "solid-js"
import {
  Activity, ChevronRight, CircleUserRound, Clock3, KeyRound, LockKeyhole, LogOut,
  MonitorSmartphone, Plus, RefreshCw, Server, Settings as SettingsIcon, ShieldCheck, ShieldUser, UsersRound,
} from "@lucide/solid"
import type { AccessState, Token } from "../AdminAccess"
import { AdminTable, Choice, fields, subjectHref, tableFilter, type Submission } from "../AdminUI"
import { post, type Catalog } from "../catalog"
import { cores } from "../cluster/types"
import { Badge, Meter, Metric } from "../cluster/ui"
import { CopyButton, createAction, dateTime, duration, request, size } from "../model"
import { ChangePassword, Profile } from "../Profile"
import { createQuery } from "../query"
import { signOut, type Me } from "../session"
import { AdminInspector, AdminPage } from "./Layout"
import { settingsHref, settingsViews } from "./routes"
import { agentStatus, canToggle, credentialCounts, credentials, expiry, noFilters, type CredentialFilters, type VisibleAgent } from "./accountState"
import "./account.css"

const Operations = lazy(() => import("./Operations"))

type Props = {
  page: string; hash: string; me: Me; catalog?: Catalog; admin?: AccessState; tokens?: Token[]
  server?: string; refresh: () => Promise<void>
}

const personal = (me: Me) => me.managed && !me.name.startsWith("system:")

function PersonalTabs(p: Props) {
  return <Show when={personal(p.me) && !p.admin}>
    <nav class="subnav ac-tabs" aria-label="Personal settings">
      <a aria-current={p.page === "me" ? "page" : undefined} href="#@access"><CircleUserRound />My profile</a>
      <Show when={p.me.hasPassword && p.me.session}>
        <a aria-current={p.page === "password" ? "page" : undefined} href="#@access/password"><LockKeyhole />Change password</a>
      </Show>
      <a aria-current={p.page === "sessions" ? "page" : undefined} href="#@access/sessions"><MonitorSmartphone />Sessions</a>
      <a aria-current={p.page === "tokens" ? "page" : undefined} href="#@access/tokens"><KeyRound />API tokens</a>
    </nav>
  </Show>
}

export function Account(p: Props) {
  if (p.page === "agents") return <Agents />
  if (p.page === "settings") return <Settings {...p} />
  if (p.page === "tokens" || p.page === "sessions") return <Credentials {...p} />
  if (p.page === "password") return <AdminPage title="Change password" icon={LockKeyhole} tabs={<PersonalTabs {...p} />}>
    <ChangePassword me={p.me} />
  </AdminPage>

  const action = createAction()
  return <AdminPage title="My profile" icon={CircleUserRound} tabs={<PersonalTabs {...p} />} actions={
    <Show when={p.me.session}>
      <button class="launch-link" disabled={action.busy()} onClick={() => action.run(signOut)}><LogOut />Sign out</button>
    </Show>
  }>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <Profile me={p.me} catalog={p.catalog} />
  </AdminPage>
}

type Issued = { token: Token; secret: string }

function TokenSecret(p: { result: Issued; done: () => void }) {
  let heading!: HTMLHeadingElement
  onSettled(() => heading.focus())
  return <section class="sheet token-secret ac-secret" aria-labelledby="issued-token">
    <h2 ref={heading} id="issued-token" tabindex="-1"><KeyRound />Token for {p.result.token.name}</h2>
    <p role="status">Copy this secret now. You won’t be able to view it again.</p>
    <div><code>{p.result.secret}</code><CopyButton what="token" value={p.result.secret} />
      <button class="primary" onClick={p.done}>Done</button></div>
  </section>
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
  function filter(change: Partial<CredentialFilters>) {
    setFilters(previous => ({ ...previous, ...change }))
    table.move(0)
  }

  const action = createAction()
  const [message, notify] = createSignal("")
  const [dismissed, dismiss] = createSignal(false)
  const [editing, edit] = createSignal(false)
  const [name, setName] = createSignal("")
  const [issued, setIssued] = createSignal<Issued>()
  const blocked = () => action.busy() || !!issued()
  let issueButton!: HTMLButtonElement
  function editor(open: boolean) {
    if (open) setName(owners().includes(filters().owner) ? filters().owner : "")
    notify("")
    dismiss(!action.busy())
    edit(open)
  }
  function run(task: () => Promise<void>) {
    notify("")
    dismiss(false)
    return action.run(task)
  }
  async function refresh() {
    await p.refresh()
    setNow(Date.now() * 1000)
  }
  function issue(e: Submission) {
    const data = fields(e)
    const owner = pinned || data.name
    void run(async () => {
      if (p.admin && !owners().includes(owner)) throw new Error("Choose an enabled account.")
      const result = await post<Issued>("/api/access", {
        op: "issue", name: p.admin ? owner : undefined, label: data.label.trim(), ttl: data.ttl.trim(),
      })
      edit(false)
      setIssued(result)
    })
  }
  async function done() {
    setIssued(undefined)
    await run(refresh)
    onSettled(() => issueButton?.focus())
  }
  function revoke(t: Token) {
    const self = t.id === p.me.sessionID
    const kind = t.session ? "session" : "token"
    const effect = self ? "This will sign you out here." : t.session ? "That browser will be signed out." : "Clients using it will lose access."
    if (!confirm(`Revoke ${kind} ${t.id} for ${t.name}? ${effect}`)) return
    void run(async () => {
      if (self) return signOut()
      await post("/api/access", { op: "revoke-token", id: t.id })
      notify(`${t.session ? "Session" : "Token"} ${t.id} revoked for ${t.name}.`)
      await refresh()
    })
  }

  return <AdminPage title={title} icon={sessions ? MonitorSmartphone : KeyRound} tabs={<PersonalTabs {...p} />}
    actions={<>
      <Show when={p.me.admin && personal(p.me)}>
        <a class="launch-link" href={p.admin ? "#@access/tokens" : "#@access/tokens?all"}>
          {p.admin ? "My API tokens" : "All tokens and sessions"}
        </a>
      </Show>
      <button class="launch-link" aria-label="Refresh credentials" title="Refresh credentials"
        disabled={blocked() || editing()} onClick={() => run(refresh)}><RefreshCw /></button>
      <Show when={canIssue()}>
        <button ref={issueButton} class="primary" disabled={blocked()} aria-expanded={editing() ? "true" : "false"} onClick={() => editor(!editing())}>
          <Plus />Issue token
        </button>
      </Show>
    </>}
    inspector={
      <AdminInspector open={editing() ? "issue" : ""} title="Issue token" icon={KeyRound} close={() => editor(false)}>
        <form method="post" class="ac-issue" aria-label="Issue token" onSubmit={issue} onInput={() => dismiss(!action.busy())}>
          <Show when={p.admin && !pinned} fallback={<p>Owner · <strong>{pinned || p.me.name}</strong></p>}>
            <Choice label="Owner" name="name" placeholder="Choose an account" options={owners()} value={name()} change={setName} />
          </Show>
          <label>Token label<input name="label" placeholder="CLI on laptop" required pattern=".*\S.*" autocomplete="off" /></label>
          <label>Lifetime<input name="ttl" value="720h" required aria-describedby="ac-lifetime" spellcheck={false} />
            <span class="hint" id="ac-lifetime">1s to 8760h. For example, 30m or 720h (30 days).</span>
          </label>
          <p>API tokens inherit all of the owner’s permissions. The secret appears only once.</p>
          <Show when={!dismissed() && action.error()}><div role="alert" class="error">{action.error()}</div></Show>
          <div class="form-end">
            <button type="button" disabled={action.busy()} onClick={() => editor(false)}>Cancel</button>
            <button type="submit" class="primary" disabled={action.busy()}>{action.busy() ? "Issuing…" : "Issue token"}</button>
          </div>
        </form>
      </AdminInspector>
    }>
    <Show when={issued()}>{result => <TokenSecret result={result()} done={done} />}</Show>
    <Show when={!editing() && !dismissed() && action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <Show when={message()}><div class="ac-success" role="status">{message()}</div></Show>
    <Show when={pinned}>
      <div class="ac-owner"><a class="link" href={subjectHref(pinned)}>{pinned}</a>
        <a class="link" href="#@access/tokens?all">View all accounts <ChevronRight /></a></div>
    </Show>
    <Show when={p.admin}>
      <div class="cx-metrics">
        <Metric icon={ShieldCheck} label="Credentials" value={rows().length} note={pinned ? "This account" : "All accounts"}
          active={!filters().type && !filters().status && !filters().owner && !table.query()}
          onClick={() => { filter(noFilters); table.search("") }} />
        <Metric icon={KeyRound} label="API tokens" value={counts().tokens} note="Includes CLI logins" tone="blue"
          active={filters().type === "token"} onClick={() => filter({ type: filters().type === "token" ? "" : "token" })} />
        <Metric icon={MonitorSmartphone} label="Sessions" value={counts().sessions} note="Browser sign-ins" tone="green"
          active={filters().type === "session"} onClick={() => filter({ type: filters().type === "session" ? "" : "session" })} />
        <Metric icon={Clock3} label="Expiring soon" value={counts().soon} note="Within 24 hours" tone="amber"
          active={filters().status === "soon"} onClick={() => filter({ status: filters().status === "soon" ? "" : "soon" })} />
      </div>
    </Show>
    <Show when={!sessions && !canIssue()}><p>This account cannot receive API tokens.</p></Show>
    <p>
      <Show when={!p.admin}><strong>{p.me.name}</strong> · </Show>
      <Show when={!sessions}>API tokens inherit the owner’s permissions. Password-based CLI logins appear as tokens labeled <code>cli</code>. </Show>
      <Show when={sessions || p.admin}>Browser sessions last 12 hours. Revoking a session signs that browser out.</Show>
    </p>
    <AdminTable label="Active credentials" rows={visible()} columns={["Credential", ...(p.admin ? ["Owner"] : []), "ID", "Expires", "Action"]}
      filter={table} placeholder="Search label, owner or ID…" searchText={t => `${t.label} ${t.name} ${t.id}`}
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
          <option value="">All statuses</option>
          <Show when={p.me.sessionID && (sessions || p.admin)}><option value="current">This browser</option></Show>
          <Show when={sessions && p.me.sessionID}><option value="others">Other browsers</option></Show>
          <Show when={!sessions}><option value="soon">Expires within 24h</option><option value="later">Over 24h left</option></Show>
          <Show when={counts().expired || filters().status === "expired"}><option value="expired">Expired since refresh</option></Show>
        </select>
      </>}>{t =>
      <><td><div class="ac-credential">
        {t.session ? <MonitorSmartphone /> : <KeyRound />}
        <div>{t.label || (t.session ? "Browser session" : "API token")}
          <Show when={t.id === p.me.sessionID} fallback={p.admin && <span>{t.session ? "Session" : "Token"}</span>}>
            <small class="access-good">This browser</small>
          </Show>
        </div>
      </div></td>
        <Show when={p.admin}><td data-label="Owner"><a class="link" href={subjectHref(t.name)}>{t.name}</a></td></Show>
        <td data-label="ID"><code>{t.id}</code></td>
        <td data-label="Expires"><time>{dateTime(t.expires)}</time>
          <Show when={expiry(t, now()) === "expired"} fallback={
            <Show when={!t.session && expiry(t, now()) === "soon"}><small class="ac-soon">Within 24h</small></Show>
          }><small class="ac-soon">Expired</small></Show>
        </td>
        <td><button class="access-danger" aria-label={`Revoke ${t.session ? "session" : "token"} ${t.id} for ${t.name}`}
          disabled={blocked() || editing()} onClick={() => revoke(t)}>Revoke</button></td></>
    }</AdminTable>
  </AdminPage>
}

function AgentState(p: { agent: VisibleAgent }) {
  return <div class="ac-tags">
    <Badge tone={p.agent.online && !p.agent.disabled ? "green" : "neutral"}>{agentStatus(p.agent)}</Badge>
    <Show when={p.agent.draining}><Badge tone="amber">Draining</Badge></Show>
  </div>
}

function Allocation(p: { agent: VisibleAgent }) {
  const format = (key: string, value: number) => key === "cpuMillis" ? cores(value) : size(value)
  return <Show when={p.agent.online && p.agent.capacity && p.agent.used} fallback={<p>Allocation unavailable.</p>}>
    <dl class="ad-metadata ac-allocation">
      <For each={["cpuMillis", "memory", "disk"] as const}>{key => {
        const used = () => p.agent.used![key]
        const total = () => p.agent.capacity![key]
        return <div>
          <dt>{key === "cpuMillis" ? "CPU" : key === "memory" ? "Memory" : "Disk"}</dt>
          <dd>{format(key, used())} / {total() ? format(key, total()) : "Unmetered"}
            <Show when={total()}><Meter used={used()} total={total()} /></Show>
          </dd>
        </div>
      }}</For>
    </dl>
  </Show>
}

function Agents() {
  const agents = createQuery(() => true, () => request<VisibleAgent[]>("/api/agents"))
  const rows = createMemo(() => agents.error ? [] : agents.data || [])
  const table = tableFilter()
  const [selected, select] = createSignal("")
  const [filter, setFilter] = createSignal("")
  const current = createMemo(() => rows().find(a => a.id === selected()))
  const counts = createMemo(() => {
    let online = 0, use = 0, manage = 0
    const pools = new Set<string>()
    for (const a of rows()) {
      if (a.pool) pools.add(a.pool)
      if (a.online && !a.disabled) online++
      if (a.canUse) use++
      if (a.canManage) manage++
    }
    return { online, use, manage, pools: pools.size }
  })
  const filtered = createMemo(() => {
    switch (filter()) {
      case "online": return rows().filter(a => a.online && !a.disabled)
      case "use": return rows().filter(a => a.canUse)
      case "manage": return rows().filter(a => a.canManage)
      default: return rows()
    }
  })
  function choose(key: string) {
    setFilter(filter() === key ? "" : key)
    if (!key) table.search("")
    table.move(0)
  }
  const action = createAction()
  const [message, notify] = createSignal("")
  const [target, setTarget] = createSignal("")
  const busy = () => action.busy() || agents.loading
  function refresh() {
    notify("")
    return action.run(agents.refetch)
  }
  function toggle(a: VisibleAgent) {
    if (!canToggle(a) || busy()) return
    setTarget(a.id)
    notify("")
    void action.run(async () => {
      await post("/api/control", { action: a.draining ? "undrain" : "drain", id: a.id })
      notify(`${a.draining ? "Resume" : "Drain"} requested for ${a.id}.`)
      await agents.refetch()
    })
  }
  const admission = (a: VisibleAgent) => a.draining ? "Resume" : "Drain"
  const access = (a: VisibleAgent) => ["view", a.canUse && "use", a.canManage && "manage"].filter(Boolean).join(", ")
  function Feedback() {
    return <>
      <Show when={action.error()}><div class="error" role="alert">{action.error()}</div></Show>
      <Show when={message()}><div class="ac-success" role="status">{message()}</div></Show>
    </>
  }
  return <AdminPage title="Agents" icon={Server} actions={
    <button class="launch-link" aria-label="Refresh agents" onClick={refresh} disabled={busy()}>
      <RefreshCw />Refresh
    </button>
  } inspector={
    <AdminInspector open={current()?.id || ""} title={selected()} icon={Server} close={() => select("")}>
      <Show when={current()}>{agent => <>
        <AgentState agent={agent()} />
        <dl class="ad-metadata ac-allocation">
          <div><dt>Pool</dt><dd>{agent().pool || "—"}</dd></div>
          <div><dt>Your access</dt><dd>{access(agent())}</dd></div>
        </dl>
        <h2>Allocated resources</h2>
        <Allocation agent={agent()} />
        <Show when={agent().canManage}>
          <h2>Admission</h2>
          <p>Draining blocks new placements. It doesn’t stop running work or mean the machine is safe to shut down.</p>
          <Show when={canToggle(agent())} fallback={<p>Only online, enabled agents can be drained or resumed.</p>}>
            <button class="launch-link ac-toggle" disabled={busy()} onClick={() => toggle(agent())}>{admission(agent())} agent</button>
          </Show>
        </Show>
        <Show when={target() === agent().id}><Feedback /></Show>
      </>}</Show>
    </AdminInspector>
  }>
    <Show when={agents.error}>{error =>
      <div class="error" role="alert">{error().message} <button onClick={refresh}>Retry</button></div>
    }</Show>
    <Show when={agents.loading}><p role="status">Loading agents…</p></Show>
    <Show when={!agents.error && agents.data}>
      <div class="cx-metrics">
        <Metric icon={Server} label="Visible agents" value={rows().length} note={`${counts().pools} ${counts().pools === 1 ? "pool" : "pools"}`}
          active={!filter() && !table.query()} onClick={() => choose("")} />
        <Metric icon={Activity} label="Online" tone="green" value={counts().online} note="Connected agents"
          active={filter() === "online"} onClick={() => choose("online")} />
        <Metric icon={ShieldCheck} label="Can use" tone="blue" value={counts().use} note="Run work"
          active={filter() === "use"} onClick={() => choose("use")} />
        <Metric icon={ShieldUser} label="Can manage" tone="amber" value={counts().manage} note="Control admission"
          active={filter() === "manage"} onClick={() => choose("manage")} />
      </div>
      <Show when={target() !== current()?.id}><Feedback /></Show>
      <p>Only agents you can view are listed. Managing an agent lets you drain or resume it without granting permission to run work.</p>
      <AdminTable label="Agents and pools" filter={table} rows={filtered()} columns={["Agent", "Pool", "Status", "Your access", "Admission"]}
        placeholder="Search agent, pool or status…" searchText={a => `${a.id} ${a.pool} ${agentStatus(a)} ${a.draining ? "draining" : ""} ${access(a)}`}
        empty={rows().length ? "No agents match this filter." : "No visible agents."}>{a =>
        <><td><button class="link ac-agent" aria-expanded={selected() === a.id ? "true" : "false"} onClick={() => select(selected() === a.id ? "" : a.id)}>
          <Server /><span>{a.id}</span></button></td>
          <td data-label="Pool">{a.pool || "—"}</td>
          <td data-label="Status"><AgentState agent={a} /></td>
          <td data-label="Your access">{access(a)}</td>
          <td data-label="Admission"><Show when={canToggle(a)} fallback="—">
            <button class="link" aria-label={`${admission(a)} ${a.id}`} disabled={busy()} onClick={() => toggle(a)}>{admission(a)}</button>
          </Show></td></>
      }</AdminTable>
    </Show>
  </AdminPage>
}

function Diagnostics(p: { catalog?: Catalog }) {
  const [attempt, check] = createSignal(0)
  const probes = createQuery(() => attempt() || false, () => Promise.allSettled([
    request<void>("/healthz", { cache: "no-store" }), request<void>("/readyz", { cache: "no-store" }),
  ]))
  return <section class="sheet ac-setting ac-diagnostics">
    <h2><Activity />Diagnostics <a class="link" href="#@insights/system">System metrics <ChevronRight /></a></h2>
    <div class="ac-probes">
      <button class="launch-link" disabled={probes.loading} onClick={() => check(n => n + 1)}>
        <RefreshCw />{probes.loading ? "Checking…" : "Check health"}
      </button>
      <div role="status">
        <Show when={!probes.loading && probes.data}>{results => <>
          <Badge tone={results()[0].status === "fulfilled" ? "green" : "red"}>
            {results()[0].status === "fulfilled" ? "Live" : "Health check failed"}
          </Badge>
          <Badge tone={results()[1].status === "fulfilled" ? "green" : "amber"}>
            {results()[1].status === "fulfilled" ? "Ready" : "Readiness check failed"}
          </Badge>
        </>}</Show>
      </div>
    </div>
    <p><code>/healthz</code> checks that the coordinator is live. <code>/readyz</code> also checks history and whether the coordinator is draining.</p>
    <Show when={p.catalog} fallback={<p>Catalog diagnostics unavailable.</p>}>{catalog =>
      <Show when={catalog().diagnostics?.length} fallback={<p>No catalog issues reported.</p>}>
        <AdminTable compact label="Catalog diagnostics" rows={catalog().diagnostics || []} columns={["Catalog diagnostics"]}
          searchText={text => text} empty="No catalog issues reported.">{text => <td>{text}</td>}</AdminTable>
      </Show>
    }</Show>
  </section>
}

function Settings(p: Props) {
  const query = createMemo(() => new URLSearchParams(p.hash.split("?")[1]))
  const view = createMemo(() => settingsViews.find(tab => tab.id === query().get("view"))?.id)
  return <AdminPage title="Settings" icon={SettingsIcon} actions={
    <a class="launch-link" href="#@access/audit">Audit log <ChevronRight /></a>
  } tabs={
    <nav class="subnav" aria-label="Settings">
      <a href="#@access/settings" aria-current={!view() ? "page" : undefined}><ShieldCheck />General</a>
      <For each={settingsViews}>{tab =>
        <a href={settingsHref(tab.id)} aria-current={view() === tab.id ? "page" : undefined}><tab.icon />{tab.name}</a>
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
    <div class="ac-settings">
      <section class="sheet ac-setting">
        <h2><ShieldCheck />Authentication</h2>
        <Show when={p.me.managed} fallback={<>
          <Badge tone="amber">Trusted local mode</Badge>
          <p>Anyone who can reach this coordinator has administrator access. Create the first administrator to require sign-in and manage permissions.</p>
          <a class="primary" href="#@access/setup">Enable sign-in <ChevronRight /></a>
        </>}>
          <Badge tone="green">Sign-in required</Badge>
          <p>Sign-in stays enabled in this database across restarts. Keep an enabled administrator with a local password.</p>
          <div class="ac-links">
            <a class="link" href="#@access/accounts"><UsersRound />Manage users</a>
            <a class="link" href="#@access/tokens?all"><KeyRound />All tokens and sessions</a>
          </div>
        </Show>
      </section>
      <section class="sheet ac-setting">
        <h2><Server />Coordinator</h2>
        <div class="command"><code>{server}</code><CopyButton what="server address" value={server} /></div>
        <p>Use this server address with <code>nebula login</code> or set <code>NEBULA_SERVER</code> in your terminal.</p>
        <Show when={p.catalog?.timeoutMs}>{ms => <p>Run timeout limit · <strong>{duration(ms() * 1000)}</strong></p>}</Show>
      </section>
    </div>

    <h2>File and environment settings</h2>
    <p>Change these settings in the coordinator’s configuration file or environment, then restart the coordinator to apply them.</p>
    <div class="ac-settings">
      <section class="sheet ac-setting">
        <h2><ShieldUser />OpenID Connect</h2>
        <Badge tone={p.me.oidc ? "green" : "neutral"}>{p.me.oidc ? "Configured" : "Not configured"}</Badge>
        <p>Set the issuer, client ID, secret environment variable and redirect URL under <code>oidc</code>. Register the exact redirect URL with the provider.</p>
        <p>Start with <code>--config</code> and <code>NEBULA_TOKEN</code>, then map each person’s issuer and subject in Users.</p>
        <Show when={p.me.managed}><a class="link" href="#@access/accounts">Manage users <ChevronRight /></a></Show>
      </section>
      <section class="sheet ac-setting">
        <h2><LockKeyhole />Administrator recovery</h2>
        <Badge tone={p.me.tokenAuth ? "violet" : "neutral"}>{p.me.tokenAuth ? "Recovery token enabled" : "No recovery token"}</Badge>
        <p>To recover access, start the coordinator on the same database with a private <code>NEBULA_TOKEN</code>. Keep it secret.</p>
        <p>Set the same token and <code>NEBULA_SERVER</code> in an administration terminal, then reset an administrator’s password:</p>
        <code>nebula user password NAME &lt; new-password-file</code>
        <p>Unset the token in the terminal before testing sign-in.</p>
      </section>
    </div>

    <h2>Operations</h2>
    <div class="ac-settings">
      <section class="sheet ac-setting">
        <h2><SettingsIcon />Live settings</h2>
        <p>Change operational policies without restarting the coordinator. Settings managed in TypeScript are read-only here.</p>
        <For each={settingsViews}>{tab =>
          <a class="link" href={settingsHref(tab.id)}><tab.icon />{tab.name} <ChevronRight /></a>
        }</For>
      </section>
      <Diagnostics catalog={p.catalog} />
    </div>
  </>
}
