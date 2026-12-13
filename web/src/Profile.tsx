import { Show } from "solid-js"
import { ChevronRight, ShieldCheck, UserRound } from "@lucide/solid"
import { post } from "./catalog"
import { createAction, dateTime } from "./model"
import { checkSession, type Me } from "./session"
import { AuthError, createPassword } from "./Setup"

const canChangePassword = (me: Me) => me.managed && me.session && me.hasPassword

export function Profile(p: { me: Me }) {
  const credential = () => p.me.session ? (p.me.hasPassword ? "Browser session" : "OpenID Connect") : "Token"
  return <Show when={p.me.managed} fallback={
    <section class="sheet auth-local">
      <h2><ShieldCheck />Trusted local access</h2>
      <p>This coordinator trusts connections from this computer as administrators. You’re using it without a personal account.</p>
      <Show when={p.me.admin}>
        <p>Enable sign-in to create the first administrator, add users and control what they can run.</p>
        <a class="primary" href="#@access/setup">Enable sign-in <ChevronRight /></a>
      </Show>
    </section>
  }>
    <h2><UserRound />Account details</h2>
    <dl class="sheet auth-identity">
      <div><dt>Account</dt><dd>{p.me.name}</dd></div>
      <div><dt>Server role</dt><dd>{p.me.admin ? "Administrator" : "Member"}</dd></div>
      <div><dt>Signed in with</dt><dd>{credential()}</dd></div>
      <Show when={p.me.expires}>{expires =>
        <div><dt>{p.me.session ? "Session" : "Token"} expires</dt><dd>{dateTime(expires())}</dd></div>
      }</Show>
    </dl>
    <Show when={p.me.session && !p.me.hasPassword}>
      <p class="auth-provider">Manage your password with your OpenID Connect provider.</p>
    </Show>
  </Show>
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
    <form class="sheet auth-password" method="post" onSubmit={change}>
      <p>Changing the password for <strong>{p.me.name}</strong> signs you out everywhere, including here. It also revokes all your CLI credentials and personal tokens.</p>
      <input type="hidden" name="name" autocomplete="username" value={p.me.name.replace(/^user:/, "")} />
      <label>Current password<input name="current" type="password" autocomplete="current-password" required /></label>
      <password.Fields />
      <AuthError message={action.error()} />
      <div class="form-end">
        <a href="#@access">Cancel</a>
        <button class="primary" type="submit" disabled={action.busy()}>{action.busy() ? "Changing password…" : "Change password"}</button>
      </div>
    </form>
  </Show>
}
