import { createSignal, Match, Show, Switch } from "solid-js"
import { X } from "@lucide/solid"
import { Directory } from "./admin/Directory"
import { Boundaries } from "./admin/Boundaries"
import { Grants } from "./AdminPermissions"
import { post, type Catalog } from "./catalog"
import { createAction } from "./model"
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
  busy: boolean; error?: string; dismiss: () => void; save: (op: string, fields: object, done?: () => void) => void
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
      if (op === "revoke") setMessage("Grant revoked.")
      if (op === "password") setMessage("Password set. All tokens and sessions for this account were revoked.")
      if (op === "boundary") setMessage("Execution boundary saved.")
      if (op === "clear-boundary") setMessage("Execution boundary cleared.")
      await p.refresh()
      if (location.hash.slice(1) === hash) done?.()
    })
  }
  const error = () => route() === p.hash ? action.error() : ""
  const editor: Pick<Editor, "save" | "dismiss" | "busy" | "error"> = {
    save, dismiss, get busy() { return action.busy() }, get error() { return error() },
  }
  return <>
    <Show when={route() === p.hash && (action.error() || message())}>{notice =>
      <div role={action.error() ? "alert" : "status"} class="ad-message">
        {notice()} <button class="icon" aria-label="Dismiss message" onClick={dismiss}><X /></button>
      </div>
    }</Show>
    <Switch>
      <Match when={p.page === "grants" && p.hash} keyed><Grants {...p} {...editor} /></Match>
      <Match when={p.page === "boundaries" && p.hash} keyed><Boundaries {...p} {...editor} /></Match>
      <Match when={p.page} keyed><Directory {...p} {...editor} /></Match>
    </Switch>
  </>
}
