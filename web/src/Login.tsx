import { createSignal, Show } from "solid-js"
import { post } from "./catalog"
import { createAction } from "./model"
import { checkSession } from "./session"
import Setup, { AuthError, Coordinator } from "./Setup"

export default function Login(p: { oidc: boolean; setup: boolean }) {
  const [signIn, setSignIn] = createSignal(false)
  return <main>
    <Show when={p.setup && !signIn()} fallback={
      <SignIn oidc={p.oidc} setup={p.setup} start={() => setSignIn(false)} />
    }>
      <Setup local={false} cancel={() => setSignIn(true)} />
    </Show>
  </main>
}

function SignIn(p: { oidc: boolean; setup: boolean; start: () => void }) {
  document.title = "Sign in · Nebula"
  const changed = history.state?.passwordChanged
  if (changed) history.replaceState(null, "", "/")
  const action = createAction()
  function signIn(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const data = new FormData(e.currentTarget)
    void action.run(async () => {
      await post("/auth/login", { name: String(data.get("name")).trim(), password: data.get("password") })
      checkSession()
    })
  }
  return <div class="catalog scroll auth-page">
    <form class="sheet auth-card" method="post" onSubmit={signIn}>
      <Coordinator />
      <h1>Sign in to Nebula</h1>
      <Show when={changed}><p class="auth-success" role="status">Password changed. Sign in with your new password.</p></Show>
      <label>Username<input name="name" autocomplete="username" autocapitalize="none" spellcheck={false} required /></label>
      <label>Password<input name="password" type="password" autocomplete="current-password" required /></label>
      <AuthError message={action.error()} />
      <button class="primary" type="submit" disabled={action.busy()}>{action.busy() ? "Signing in…" : "Sign in"}</button>
      <Show when={p.oidc}>
        <div class="auth-divider">or</div>
        <a class="launch-link" href="/auth/oidc/login">Sign in with OpenID Connect</a>
      </Show>
      <Show when={p.setup}>
        <button type="button" class="link" disabled={action.busy()} onClick={p.start}>Set up the first administrator</button>
      </Show>
    </form>
  </div>
}
