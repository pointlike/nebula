import { createSignal, Show } from "solid-js"
import { ArrowRight, ChevronLeft, KeyRound, ShieldCheck, Workflow } from "@lucide/solid"
import { post } from "./catalog"
import { createAction } from "./model"
import { checkSession } from "./session"
import "./auth.css"

export function Coordinator() {
  return <div class="auth-coordinator"><img src="/nebula.svg" alt="" width="34" height="34" />{location.host}</div>
}

export function AuthError(p: { message: string }) {
  const text = () => {
    if (p.message === "HTTP 401: invalid credentials") return "The username or password is incorrect. Try again."
    if (p.message.startsWith("HTTP 401:")) return "Your session has expired. Sign in again."
    if (p.message.startsWith("HTTP 429:")) return "The coordinator is busy. Try again in a moment."
    return p.message.replace(/^HTTP \d+: /, "")
  }
  return <Show when={p.message}><div role="alert" class="error">{text()}</div></Show>
}

export function createPassword() {
  let password!: HTMLInputElement, confirm!: HTMLInputElement
  const [mismatch, setMismatch] = createSignal(false)
  function validate() {
    if (password.value === confirm.value) return true
    setMismatch(true)
    confirm.focus()
    return false
  }
  const Fields = () => <>
    <label>New password
      <input ref={password} name="password" type="password" required autocomplete="new-password" onInput={() => setMismatch(false)} />
    </label>
    <label>Confirm password
      <input ref={confirm} name="confirm" type="password" required autocomplete="new-password" onInput={() => setMismatch(false)}
        aria-invalid={mismatch() ? "true" : undefined} aria-describedby={mismatch() ? "password-error" : undefined} />
    </label>
    <Show when={mismatch()}><div id="password-error" role="alert" class="error">The passwords don’t match. Enter the same password in both fields.</div></Show>
  </>
  return { Fields, validate, value: () => password.value }
}

type Props = { local: boolean; cancel: () => void }

export default function Setup(p: Props) {
  if (!p.local) document.title = "Set up Nebula"
  const [review, setReview] = createSignal(false)
  const password = createPassword()
  let username!: HTMLInputElement
  function back() {
    setReview(false)
    queueMicrotask(() => username.focus())
  }
  return <div class="catalog scroll auth-page">
    <div class="sheet auth-card auth-setup">
      <Coordinator />
      <ol class="auth-steps" aria-label="Setup progress">
        <li aria-current={!review() ? "step" : undefined}>1 · Administrator</li>
        <li aria-current={review() ? "step" : undefined}>2 · Confirm setup</li>
      </ol>
      <form hidden={review()} method="post" onSubmit={e => { e.preventDefault(); if (password.validate()) setReview(true) }}>
        <div class="auth-intro">
          <h1>Welcome to Nebula</h1>
          <p>Create the first administrator to manage accounts, pipelines and access. {p.local
            ? "Next, you’ll review what changes when you enable sign-in."
            : <>You’ll need the coordinator’s <code>NEBULA_TOKEN</code> in the next step.</>}</p>
        </div>
        <div class="auth-field">
          <label>Username
            <input ref={username} name="name" autocomplete="username" autocapitalize="none" spellcheck={false} required
              pattern="[A-Za-z0-9][A-Za-z0-9._\-]{0,63}" aria-describedby="username-help" />
          </label>
          <span class="hint" id="username-help">Start with a letter or number. Use up to 64 letters, numbers, dots, underscores or hyphens.</span>
        </div>
        <password.Fields />
        <button type="submit" class="primary">Continue <ArrowRight /></button>
        <button type="button" class="link" onClick={p.cancel}>{p.local ? "Cancel" : "Sign in instead"}</button>
      </form>
      <Show when={review()}>
        <ConfirmSetup local={p.local} cancel={p.cancel} name={username.value} password={password.value} back={back} />
      </Show>
    </div>
  </div>
}

function ConfirmSetup(p: Props & { name: string; password: () => string; back: () => void }) {
  const action = createAction()
  function create(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const token = p.local ? undefined : new FormData(e.currentTarget).get("token")
    void action.run(async () => {
      await post("/auth/setup", { name: p.name, password: p.password(), token })
      history.replaceState(null, "", "/")
      checkSession()
    })
  }
  return <form method="post" onSubmit={create}>
    <div class="auth-intro">
      <h1 tabindex="-1" ref={el => queueMicrotask(() => el.focus())}>{p.local ? "Enable sign-in" : "Authorize setup"}</h1>
      <p>You’ll be signed in as <strong>{p.name}</strong>, the first administrator of this coordinator.</p>
    </div>
    <Show when={p.local} fallback={
      <div class="auth-field">
        <label>Bootstrap token<input type="password" name="token" autocomplete="off" required aria-describedby="token-help" /></label>
        <span class="hint" id="token-help">Enter the value of <code>NEBULA_TOKEN</code> from the coordinator’s environment. Ask the operator who started Nebula if you need it.</span>
      </div>
    }>
      <ul class="auth-changes">
        <li><ShieldCheck /><span>Sign-in stays on after restarts, even on this computer.</span></li>
        <li><KeyRound /><span>Pipe your password into <code>nebula login {location.origin} --user {p.name}</code> to use the CLI. Scripts will need a token.</span></li>
        <li><Workflow /><span>For triggers without a service account, grant <code>system:automation</code> the <code>use</code> role on an agent or pool.</span></li>
      </ul>
      <label class="auth-opt-in"><input type="checkbox" required />Require sign-in on this coordinator from now on</label>
    </Show>
    <AuthError message={action.error()} />
    <button type="submit" class="primary" disabled={action.busy()}>
      {action.busy() ? "Creating administrator…" : p.local ? "Create admin and enable sign-in" : "Create administrator"}
    </button>
    <div class="auth-options">
      <button type="button" onClick={p.back} disabled={action.busy()}><ChevronLeft />Back</button>
      <button type="button" class="link" onClick={p.cancel} disabled={action.busy()}>{p.local ? "Cancel" : "Sign in instead"}</button>
    </div>
  </form>
}
