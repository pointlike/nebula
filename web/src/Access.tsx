import { createMemo, lazy, Match, Show, Switch } from "solid-js"
import type { AccessState, Token } from "./AdminAccess"
import type { Catalog } from "./catalog"
import { request } from "./model"
import { createQuery } from "./query"
import type { Me } from "./session"

const AdminAccess = lazy(() => import("./AdminAccess"))
const Account = lazy(() => import("./admin/Account").then(module => ({ default: module.Account })))
const Audit = lazy(() => import("./admin/Audit").then(module => ({ default: module.Audit })))

const management = ["accounts", "services", "teams", "grants", "boundaries"]

export default function Access(p: { me: Me; hash: string; catalog?: Catalog; server?: string }) {
  const page = createMemo(() => p.hash.split("?")[0].split("/")[1] || "me")
  const query = createMemo(() => new URLSearchParams(p.hash.split("?")[1]))
  const managed = () => p.me.admin && p.me.managed
  const personal = () => p.me.managed && !p.me.name.startsWith("system:")
  const allTokens = () => page() === "tokens" && managed() && (query().has("all") || !personal())
  const credentials = () => page() === "tokens" || page() === "sessions"

  // Only request the full directory on management routes. Keep it mounted
  // across inspector, grant and boundary links, but never across identities.
  const state = createQuery(
    () => managed() && (management.includes(page()) || allTokens()) && p.me.name,
    () => request<AccessState>("/api/access"))
  const own = createQuery(
    () => credentials() && personal() && !allTokens() && p.me.name,
    () => request<Token[]>("/api/tokens"))
  const source = () => allTokens() || management.includes(page()) ? state : own

  return <Switch>
    <Match when={p.me.admin && page() === "audit"}><Audit hash={p.hash} /></Match>
    <Match when={source().error}>{error =>
      <div role="alert" class="blank error">{error().message} <button class="link" onClick={() => void source().refetch()}>Retry</button></div>
    }</Match>
    <Match when={managed() && management.includes(page())}>
      <Show when={state.data} fallback={<LoadingAccess />}>{data =>
        <AdminAccess state={data()} catalog={p.catalog} page={page()} hash={p.hash} me={p.me}
          scope={query().get("scope") || ""} refresh={state.refetch} />
      }</Show>
    </Match>
    <Match when={credentials() && (personal() || allTokens()) && p.hash} keyed>
      <Show when={source().data} fallback={<LoadingAccess />}>
        <Account page={page()} hash={p.hash} me={p.me} catalog={p.catalog} refresh={source().refetch}
          admin={allTokens() ? state.data : undefined} tokens={allTokens() ? undefined : own.data} />
      </Show>
    </Match>
    <Match when={(["me", "agents"].includes(page()) || page() === "settings" && p.me.admin ||
      page() === "password" && p.me.hasPassword && p.me.session) && page()} keyed>
      <Account page={page()} hash={p.hash} me={p.me} catalog={p.catalog} server={p.server} refresh={own.refetch} />
    </Match>
  </Switch>
}

function LoadingAccess() {
  return <div role="status" class="blank">Loading access…</div>
}
