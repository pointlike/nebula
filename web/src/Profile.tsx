import { createMemo, createSignal, For, Show } from "solid-js"
import { ArrowRight, ChevronRight, CircleAlert, LockKeyhole, ShieldCheck, UsersRound, Workflow } from "@lucide/solid"
import { AdminStatus, AdminTable, Choice, subjectHref, tableFilter } from "./AdminUI"
import { AccountSection } from "./admin/AccountSection"
import { personal } from "./navRoutes"
import { permissionsHref } from "./admin/routes"
import { href, key, post, type Catalog } from "./catalog"
import { createAction, dateTime, label } from "./model"
import { checkSession, type Me } from "./session"
import { AuthError, createPassword } from "./Setup"

const canChangePassword = (me: Me) => personal(me) && me.session && me.hasPassword

export function Profile(p: { me: Me; catalog?: Catalog }) {
  const credential = () => p.me.session ? (p.me.hasPassword ? "Browser session" : "OpenID Connect") : "Token"
  const manage = () => p.me.managed && p.me.admin
  const name = () => p.me.name.replace(/^user:/, "")
  const teams = () => p.me.teams || []
  const subject = (name: string) => manage() && !name.startsWith("system:")
    ? <a class="link" href={subjectHref(name)}>{name}</a> : name
  return <>
    <Show when={p.me.managed} fallback={
      <AccountSection title="Trusted local access" icon={ShieldCheck}
        hint="Anyone who can reach this coordinator has administrator access.">
        <p>You’re using Nebula without a personal account.</p>
        <Show when={p.me.admin}>
          <p>Enable sign-in to create the first administrator, add users and control what they can run.</p>
          <a class="primary" href="#@access/setup">Enable sign-in <ChevronRight /></a>
        </Show>
      </AccountSection>
    }>
      <div class="ac-identity">
        <span class="ac-avatar" aria-hidden="true">{name().charAt(0).toUpperCase()}</span>
        <h2>{name()}</h2>
        <span class="ac-role"><ShieldCheck />{p.me.admin ? "Administrator" : "Member"}</span>
      </div>
      <AccountSection title="Account details" icon={UsersRound}
        hint="Your account and team memberships determine which grants apply to you.">
        <div class="ac-info"><span>Account ID</span><code>{p.me.name}</code></div>
        <div class="ac-info"><span>Teams · {teams().length}</span>
          <Show when={teams().length <= 8}>
            <div class="ac-links">
              <For each={teams()} fallback="No team memberships.">{name => <span>{subject(name)}</span>}</For>
            </div>
          </Show>
        </div>
        <Show when={teams().length > 8}>
          <div class="ad-list ac-table">
            <AdminTable compact label="Teams" columns={["Team"]} rows={teams()} searchText={name => name} empty="No teams.">
              {name => <td>{subject(name)}</td>}
            </AdminTable>
          </div>
        </Show>
      </AccountSection>
      <AccountSection title="Security" icon={LockKeyhole} hint={
        p.me.session && !p.me.hasPassword ? "Manage your password with your OpenID Connect provider."
          : "Review active credentials and revoke access you no longer need."
      }>
        <div class="ac-info"><span>Signed in with</span><strong>{credential()}</strong></div>
        <Show when={p.me.expires}>{expires =>
          <div class="ac-info"><span>{p.me.session ? "Session" : "Token"} expires</span><time>{dateTime(expires())}</time></div>
        }</Show>
        <Show when={personal(p.me)}>
          <div class="ac-links">
            <Show when={canChangePassword(p.me)}><a class="link" href="#@access/password">Change password</a></Show>
            <a class="link" href="#@access/sessions">Sessions</a>
            <a class="link" href="#@access/tokens">API tokens</a>
          </div>
        </Show>
      </AccountSection>
    </Show>
    <AccountSection title="Effective grants" icon={ShieldCheck} hint={`Direct and inherited · ${p.me.grants?.length || 0}`}>
      <div class="ad-list ac-table">
        <AdminTable compact label="Effective grants" rows={p.me.grants || []} columns={["Role", "Scope", "Granted to"]}
          searchText={g => `${g.subject} ${g.role} ${g.scope} ${g.subject === p.me.name ? "direct" : "inherited"}`}
          empty="No direct or team grants.">{g =>
          <><td>{g.role}</td><td data-label="Scope"><code>{g.scope}</code></td>
            <td data-label="Granted to">{subject(g.subject)} <span class="hint">{g.subject === p.me.name ? "Direct" : "Inherited"}</span></td></>
        }</AdminTable>
      </div>
    </AccountSection>
    <PipelineAccess catalog={p.catalog} me={p.me} />
  </>
}

function PipelineAccess(p: { me: Me; catalog?: Catalog }) {
  const [project, select] = createSignal("")
  const table = tableFilter()
  const projects = createMemo(() => [...new Set(p.catalog?.pipelines.map(pipe => pipe.project))].sort())
  const rows = createMemo(() => {
    const pipes = p.catalog?.pipelines || []
    return project() ? pipes.filter(pipe => pipe.project === project()) : pipes
  })
  return <AccountSection title="Pipeline access" icon={Workflow} hint={<>
    A run grant lets you request a launch. Execution also depends on pipeline state, revision and permitted agents.
    <Show when={p.me.admin && personal(p.me)}>
      <br /><a class="link ac-jump" href={permissionsHref("explorer", p.me.name)}>Check launch access <ArrowRight /></a>
    </Show>
  </>}>
    <Show when={p.catalog}>
      <div class="ac-links">
        <div class="ac-choice">
          <Choice label="Project" name="project" optional placeholder="All projects" options={projects()} value={project()}
            change={name => { select(name); table.move(0) }} />
        </div>
        <span class="hint">{project() ? `${rows().length} of ` : ""}{p.catalog?.pipelines.length} visible</span>
      </div>
    </Show>
    <div class="ad-list ac-table">
      <AdminTable compact label="Pipeline access" filter={table} rows={rows()} columns={["Pipeline", "Effective actions", "Pipeline state"]}
        searchText={pipe => `${key(pipe)} ${p.catalog?.permissions?.[key(pipe)]?.join(" ") || ""} ${pipe.state}`}
        empty={!p.catalog ? "Pipeline access unavailable." : project() ? "No visible pipelines in this project." : "No visible pipelines."}>{pipe =>
        <><td><a class="ad-open" href={href(pipe)}>{key(pipe)} <ChevronRight class="inline-arrow" /></a></td>
          <td data-label="Actions">{p.catalog?.permissions?.[key(pipe)]?.join(", ") || "—"}</td>
          <td data-label="Pipeline state"><AdminStatus tone={pipe.state === "active" ? "green" : "neutral"}>{label(pipe.state)}</AdminStatus></td></>
      }</AdminTable>
    </div>
  </AccountSection>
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
    <AccountSection title="Local password" icon={LockKeyhole} hint={p.me.name}>
      <form class="auth-fields" method="post" onSubmit={change}>
        <input type="hidden" name="name" autocomplete="username" value={p.me.name.replace(/^user:/, "")} />
        <password.Field name="current" label="Current password" />
        <password.Fields />
        <p class="auth-warning"><CircleAlert aria-hidden="true" /><span>Changing your password signs you out everywhere, including here.
          It also revokes all your CLI credentials and personal tokens.</span></p>
        <AuthError message={action.error()} />
        <div class="auth-options">
          <a class="launch-link" href="#@access">Cancel</a>
          <button class="primary" type="submit" disabled={action.busy()}>{action.busy() ? "Changing password…" : "Change password"}</button>
        </div>
      </form>
    </AccountSection>
  </Show>
}
