import { createQuery } from "./query"
import { createMemo, createSignal, For, Match, Show, Switch } from "solid-js"
import { Cpu, KeyRound, LogOut, RefreshCw, ShieldCheck, Workflow } from "@lucide/solid"
import { AdminAccess, type AccessState, type Agent, type Token } from "./AdminAccess"
import { href, key, post, type Catalog } from "./catalog"
import { DataTable } from "./InsightUI"
import { CopyButton, createAction, dateTime, label, request } from "./model"
import { checkSession, type Me } from "./session"
import "./insights.css"
import "./access.css"

type Issued = { token: Token; secret: string }
type VisibleAgent = Agent & { canUse: boolean; canManage: boolean }
type Event = { id: number; at: number; actor: string; action: string; target: string; result: string }
type Props = { me: Me; hash: string; catalog?: Catalog }

function Effective(p: Props) {
  return <>
    <h2><ShieldCheck />Effective grants</h2>
    <p>Teams: {p.me.teams?.join(", ") || "None"}</p>
    <DataTable rows={p.me.grants || []} columns={["Granted to", "Role", "Scope"]} empty="No direct or team grants.">{g =>
      <><td>{g.subject}</td><td>{g.role}</td><td><code>{g.scope}</code></td></>
    }</DataTable>
    <h2><Workflow />Pipeline access</h2>
    <DataTable rows={p.catalog?.pipelines || []} columns={["Pipeline", "Effective actions", "Launch"]} empty="No visible pipelines.">{pipe =>
      <><td><a class="link" href={href(pipe)}>{key(pipe)}</a></td>
        <td>{p.catalog?.permissions?.[key(pipe)]?.join(", ") || "—"}</td>
        <td>{pipe.state !== "active" ? label(pipe.state) : p.me.admin || pipe.allowRun ? "Allowed" : "Unavailable"}</td></>
    }</DataTable>
  </>
}

function Tokens(p: { rows: Token[]; admin?: AccessState; refresh: () => void }) {
  const action = createAction()
  const [issued, setIssued] = createSignal<Issued>()
  function issue(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const form = e.currentTarget
    const data = new FormData(form)
    void action.run(async () => {
      const result = await post<Issued>("/api/access", {
        op: "issue", name: data.get("name") || undefined, label: String(data.get("label")).trim(), ttl: String(data.get("ttl")).trim(),
      })
      setIssued(result)
      form.reset()
      p.refresh()
    })
  }
  function revoke(t: Token) {
    if (!confirm(`Revoke ${t.session ? "session" : "token"} ${t.id} for ${t.name}?`)) return
    void action.run(async () => {
      await post("/api/access", { op: "revoke-token", id: t.id })
      if (issued()?.token.id === t.id) setIssued(undefined)
      checkSession()
      p.refresh()
    })
  }
  return <>
    <Show when={issued()} fallback={
      <form class="sheet access-bar" onSubmit={issue}>
        <Show when={p.admin}>{state =>
          <label>Owner<select name="name" required>
            <option value="">Choose an account</option>
            <For each={state().accounts.filter(a => !a.disabled)}>{a => <option>{a.name}</option>}</For>
          </select></label>
        }</Show>
        <label>Token label<input name="label" placeholder="CLI on laptop" required /></label>
        <label>Lifetime<input name="ttl" value="720h" required title="Duration from 1s to 8760h" /></label>
        <button class="primary" type="submit" disabled={action.busy()}>Issue token</button>
      </form>
    }>{result =>
      <section class="sheet token-secret" role="status">
        <strong>Token for {result().token.name}</strong>
        <p>Copy this secret now. You won’t be able to view it again.</p>
        <div><code>{result().secret}</code><CopyButton what="token" value={result().secret} />
          <button class="link" onClick={() => setIssued(undefined)}>Done</button></div>
      </section>
    }</Show>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <h2>Active tokens and sessions</h2>
    <DataTable rows={p.rows} columns={["Label", "Owner", "ID", "Expires", ""]} empty="No active credentials.">{t =>
      <><td>{t.label || "—"} {t.session && <small>Session</small>}</td><td>{t.name}</td>
        <td><code>{t.id}</code></td><td><time>{dateTime(t.expires)}</time></td>
        <td><button class="link" disabled={action.busy()} onClick={() => revoke(t)}>Revoke</button></td></>
    }</DataTable>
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
      <button class="icon" title="Refresh agents" onClick={() => agents.refetch()} disabled={agents.loading}><RefreshCw /></button>
    </div>
    <Show when={action.error() || agents.error}><div class="error" role="alert">{action.error() || agents.error?.message}</div></Show>
    <Show when={!agents.error && agents.data}>{rows =>
      <DataTable rows={rows()} columns={["Agent", "Pool", "Status", "Your access", "Admission"]} empty="No visible agents.">{a =>
        <><td>{a.id}</td><td>{a.pool || "—"}</td>
          <td>{a.disabled ? "Disabled" : a.online ? "Online" : "Offline"}{a.draining && " · Draining"}</td>
          <td>{["view", a.canUse && "use", a.canManage && "manage"].filter(Boolean).join(", ")}</td>
          <td><Show when={a.canManage && a.online && !a.disabled} fallback="—">
            <button class="link" disabled={action.busy()} onClick={() => toggle(a)}>{a.draining ? "Resume" : "Drain"}</button>
          </Show></td></>
      }</DataTable>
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
    <form class="sheet access-bar" onSubmit={e => {
      e.preventDefault()
      setPage({ q: String(new FormData(e.currentTarget).get("q")).trim(), cursors: [] })
    }}>
      <label>Search audit history<input type="search" name="q" placeholder="Actor, action, target or result" /></label>
      <button type="submit" class="primary">Search</button>
    </form>
    <Show when={events.error}><div role="alert" class="error">{events.error?.message} <button onClick={() => events.refetch()}>Retry</button></div></Show>
    <Show when={!events.error && !events.loading && events.data}>{rows => <>
      <DataTable rows={rows()} limit={100} columns={["Time", "Actor", "Action", "Target", "Result"]} empty="No matching events.">{event =>
        <><td><time title={`Event ${event.id}`}>{dateTime(event.at)}</time></td><td>{event.actor}</td>
          <td>{event.action}</td><td>{event.target}</td><td>{event.result}</td></>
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

const adminPages = ["accounts", "teams", "grants", "boundaries"]

export default function Access(p: Props) {
  const action = createAction()
  const page = createMemo(() => p.hash.split("?")[0].split("/")[1] || "me")
  const query = createMemo(() => new URLSearchParams(p.hash.split("?")[1]))
  const manage = () => p.me.admin && p.me.managed
  const personal = () => p.me.managed && !p.me.name.startsWith("system:")
  const allTokens = () => manage() && (query().has("all") || !personal())
  const pages = () => ["me", ...(personal() || manage() ? ["tokens"] : []), "agents",
    ...(manage() ? adminPages : []), ...(p.me.admin ? ["audit"] : [])]
  const state = createQuery(
    () => manage() && (adminPages.includes(page()) || page() === "tokens" && allTokens()),
    () => request<AccessState>("/api/access"))
  const own = createQuery(
    () => page() === "tokens" && personal() && !allTokens(), () => request<Token[]>("/api/tokens"))
  function signOut() {
    void action.run(async () => {
      await post("/auth/logout", {})
      history.replaceState(null, "", "/")
      checkSession()
    })
  }
  return <div class="catalog scroll"><div class="catalog-body insights access">
    <div class="catalog-title">
      <h1>Access</h1>
      <div class="access-user">
        <strong>{p.me.name}</strong>{p.me.admin && <small>Admin</small>}
        <Show when={p.me.session}><button class="link" disabled={action.busy()} onClick={signOut}><LogOut />Sign out</button></Show>
      </div>
    </div>
    <div class="subnav">
      <For each={pages()}>{item =>
        <a aria-current={page() === item ? "page" : undefined} href={item === "me" ? "#@access" : `#@access/${item}`}>
          {item === "me" ? "My access" : label(item)}
        </a>
      }</For>
    </div>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <Show when={state.error || own.error}>{error =>
      <div role="alert" class="error">{error().message} <button onClick={() => state.error ? state.refetch() : own.refetch()}>Retry</button></div>
    }</Show>
    <Switch fallback={<Effective {...p} />}>
      <Match when={page() === "tokens" && (personal() || manage())}>
        <h2><KeyRound />{allTokens() ? "All account tokens" : "Personal tokens"}
          <Show when={manage() && personal()}>
            <a href={allTokens() ? "#@access/tokens" : "#@access/tokens?all"}>{allTokens() ? "My tokens" : "Manage all tokens"}</a>
          </Show>
        </h2>
        <Show when={allTokens()} fallback={
          <Show when={!own.error && own.data}>{rows => <Tokens rows={rows()} refresh={() => void own.refetch()} />}</Show>
        }>
          <Show when={!state.error && state.data}>{all => <Tokens rows={all().tokens} admin={all()} refresh={() => void state.refetch()} />}</Show>
        </Show>
      </Match>
      <Match when={page() === "agents"}><Agents /></Match>
      <Match when={p.me.admin && page() === "audit"}><Audit /></Match>
      <Match when={manage() && adminPages.includes(page()) && page()} keyed>{section =>
        <Show when={!state.error && state.data} keyed>{data =>
          <AdminAccess state={data} catalog={p.catalog} page={section} scope={query().get("scope") || ""}
            refresh={() => { checkSession(); void state.refetch() }} />
        }</Show>
      }</Match>
    </Switch>
  </div></div>
}
