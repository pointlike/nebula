import { Show } from "solid-js"
import { Orbit } from "@lucide/solid"
import { post } from "./catalog"
import { createAction } from "./model"
import { checkSession } from "./session"

export default function Login(p: { oidc: boolean }) {
  document.title = "Sign in · Nebula"
  const action = createAction()
  function signIn(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const data = new FormData(e.currentTarget)
    void action.run(async () => {
      await post("/auth/login", { name: String(data.get("name")).trim(), password: data.get("password") })
      checkSession()
    })
  }
  return <main class="catalog scroll login">
    <form class="sheet" onSubmit={signIn}>
      <Orbit />
      <h1>Sign in to Nebula</h1>
      <label>Username<input name="name" autocomplete="username" autocapitalize="none" spellcheck={false} required /></label>
      <label>Password<input name="password" type="password" autocomplete="current-password" required /></label>
      <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
      <button class="primary" type="submit" disabled={action.busy()}>{action.busy() ? "Signing in…" : "Sign in"}</button>
      <Show when={p.oidc}><a class="launch-link" href="/auth/oidc/login">Sign in with OpenID Connect</a></Show>
    </form>
  </main>
}
