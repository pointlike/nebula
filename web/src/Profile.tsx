import { For, Show } from "solid-js"
import { ChevronRight, CircleAlert, LockKeyhole, ShieldCheck, UserRound, UsersRound, Workflow } from "@lucide/solid"
import { AdminTable, subjectHref } from "./AdminUI"
import { permissionsHref } from "./admin/routes"
import { href, key, post, type Catalog } from "./catalog"
import { Badge } from "./cluster/ui"
import { createAction, dateTime, label } from "./model"
import { checkSession, type Me } from "./session"
import { AuthError, createPassword } from "./Setup"

const canChangePassword = (me: Me) => me.managed && me.session && me.hasPassword

export function Profile(p: { me: Me; catalog?: Catalog }) {
  const credential = () => p.me.session ? (p.me.hasPassword ? "Browser session" : "OpenID Connect") : "Token"
  const manage = () => p.me.managed && p.me.admin
  const teams = () => p.me.teams || []
  const subject = (name: string) => manage() && !name.startsWith("system:")
    ? <a class="link" href={subjectHref(name)}>{name}</a> : name
  return <>
    <Show when={p.me.managed} fallback={
      <section class="sheet ac-local">
        <h2><ShieldCheck />Trusted local access</h2>
        <p>Anyone who can reach this coordinator has administrator access. You’re using it without a personal account.</p>
        <Show when={p.me.admin}>
          <p>Enable sign-in to create the first administrator, add users and control what they can run.</p>
          <a class="primary" href="#@access/setup">Enable sign-in <ChevronRight /></a>
        </Show>
      </section>
    }>
      <section class="sheet ac-identity" aria-label="Account details">
        <div class="ac-name">
          <span class="glyph" aria-hidden="true"><UserRound /></span>
          <strong>{p.me.name}</strong>
          <Badge tone={p.me.admin ? "violet" : "blue"}>{p.me.admin ? "Administrator" : "Member"}</Badge>
        </div>
        <dl>
          <div><dt>Signed in with</dt><dd>{credential()}</dd></div>
          <Show when={p.me.expires}>{expires =>
            <div><dt>{p.me.session ? "Session" : "Token"} expires</dt><dd>{dateTime(expires())}</dd></div>
          }</Show>
        </dl>
        <Show when={p.me.session && !p.me.hasPassword}>
          <p>Manage your password with your OpenID Connect provider.</p>
        </Show>
      </section>
      <h2><UsersRound />Teams <small>{teams().length}</small></h2>
      <Show when={teams().length > 8} fallback={
        <div class="ac-tags">
          <For each={teams()} fallback={<p>No team memberships.</p>}>{name => <span>{subject(name)}</span>}</For>
        </div>
      }>
        <AdminTable compact label="Teams" columns={["Team"]} rows={teams()} searchText={name => name} empty="No teams.">
          {name => <td>{subject(name)}</td>}
        </AdminTable>
      </Show>
    </Show>

    <h2><ShieldCheck />Effective grants <small>{p.me.grants?.length || 0}</small></h2>
    <AdminTable compact label="Effective grants" rows={p.me.grants || []} columns={["Role", "Scope", "Granted to"]}
      searchText={g => `${g.subject} ${g.role} ${g.scope} ${g.subject === p.me.name ? "direct" : "inherited"}`}
      empty="No direct or team grants.">{g =>
      <><td>{g.role}</td><td data-label="Scope"><code>{g.scope}</code></td>
        <td data-label="Granted to">{subject(g.subject)} <small>{g.subject === p.me.name ? "Direct" : "Inherited"}</small></td></>
    }</AdminTable>
    <h2><Workflow />Pipeline access <Show when={p.catalog}><small>{p.catalog?.pipelines.length}</small></Show></h2>
    <p class="hint">A run grant lets you request a launch. Execution also depends on the pipeline state, revision and permitted agents.
      <Show when={manage() && !p.me.name.startsWith("system:")}>
        {" "}<a class="link" href={permissionsHref("explorer", p.me.name)}>Check launch access</a>
      </Show>
    </p>
    <AdminTable compact label="Pipeline access" rows={p.catalog?.pipelines || []} columns={["Pipeline", "Effective actions", "Pipeline state"]}
      searchText={pipe => `${key(pipe)} ${p.catalog?.permissions?.[key(pipe)]?.join(" ") || ""}`}
      empty={p.catalog ? "No visible pipelines." : "Pipeline access unavailable."}>{pipe =>
      <><td><a class="link" href={href(pipe)}>{key(pipe)}</a></td>
        <td data-label="Actions">{p.catalog?.permissions?.[key(pipe)]?.join(", ") || "—"}</td>
        <td data-label="Pipeline state"><Badge tone={pipe.state === "active" ? "green" : "neutral"}>{label(pipe.state)}</Badge></td></>
    }</AdminTable>
  </>
}

export function ChangePassword(p: { me: Me }) {
  const action = createAction()
  const password = createPassword()
  function change(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    if (!password.validate()) return
    const form = e.currentTarget
    const data = new FormData(form)
    void action.run(async () => {
      await post("/auth/password", { current: data.get("current"), password: data.get("password") })
      form.reset()
      history.replaceState({ passwordChanged: true }, "", "/")
      checkSession()
    })
  }
  return <Show when={canChangePassword(p.me)} fallback={
    <p>{p.me.hasPassword ? "Sign in through the browser to change your password." : "This account has no Nebula password."} <a class="link" href="#@access">Back to my profile</a></p>
  }>
    <form class="sheet auth-password ac-password" method="post" onSubmit={change}>
      <h2><LockKeyhole />Local password for {p.me.name}</h2>
      <input type="hidden" name="name" autocomplete="username" value={p.me.name.replace(/^user:/, "")} />
      <label>Current password<input name="current" type="password" autocomplete="current-password" required /></label>
      <password.Fields />
      <p class="ac-warning"><CircleAlert aria-hidden="true" /><span>Changing your password signs you out everywhere, including here.
        It also revokes all your CLI credentials and personal tokens.</span></p>
      <AuthError message={action.error()} />
      <div class="form-end">
        <a href="#@access">Cancel</a>
        <button class="primary" type="submit" disabled={action.busy()}>{action.busy() ? "Changing password…" : "Change password"}</button>
      </div>
    </form>
  </Show>
}
