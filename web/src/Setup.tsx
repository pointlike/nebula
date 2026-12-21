import { createSignal, createUniqueId, onSettled, Show } from "solid-js"
import { ArrowLeft, ArrowRight, ChevronRight, Eye, EyeOff, KeyRound, LockKeyhole, ShieldCheck, Workflow } from "@lucide/solid"
import { AccountSection } from "./admin/AccountSection"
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
  const [visible, reveal] = createSignal("")
  function validate() {
    reveal("")
    if (password.value === confirm.value) return true
    setMismatch(true)
    confirm.focus()
    return false
  }
  function Field(p: { name: "current" | "password" | "confirm"; label: string }) {
    const id = createUniqueId()
    const shown = () => visible() === p.name
    const invalid = () => p.name === "confirm" && mismatch()
    return <div class="auth-field">
      <label for={id}>{p.label}</label>
      <div class="auth-secret">
        <input ref={el => {
          if (p.name === "password") password = el
          if (p.name === "confirm") confirm = el
        }} id={id} name={p.name} type={shown() ? "text" : "password"} required
          autocomplete={p.name === "current" ? "current-password" : "new-password"}
          spellcheck={false} autocapitalize="none" autocorrect="off"
          onInput={() => { if (p.name !== "current") setMismatch(false) }}
          aria-invalid={invalid() ? "true" : undefined} aria-describedby={invalid() ? "password-error" : undefined} />
        <button type="button" class="icon" aria-label={`${shown() ? "Hide" : "Show"} ${p.label.toLowerCase()}`}
          aria-controls={id} onClick={() => reveal(shown() ? "" : p.name)}>{shown() ? <EyeOff /> : <Eye />}</button>
      </div>
    </div>
  }
  const Fields = () => <>
    <Field name="password" label="New password" />
    <Field name="confirm" label="Confirm password" />
    <Show when={mismatch()}><div id="password-error" role="alert" class="error">The passwords don’t match. Enter the same password in both fields.</div></Show>
  </>
  return { Field, Fields, validate, value: () => password.value }
}

type Props = { local: boolean; cancel: () => void }

export default function Setup(p: Props) {
  if (!p.local) document.title = "Set up Nebula"
  const [review, setReview] = createSignal(false)
  const password = createPassword()
  let username!: HTMLInputElement
  function back() {
    setReview(false)
    onSettled(() => username.focus())
  }
  return <div class="catalog scroll">
    <div class="catalog-body auth-setup">
      <header class="catalog-title">
        <h1 class={p.local ? "sr-only" : undefined}>{p.local ? "Enable sign-in" : "Set up Nebula"}</h1>
        <Coordinator />
      </header>
      <ol class="auth-steps" aria-label="Setup progress">
        <li aria-current={!review() ? "step" : undefined}>1 · Administrator</li>
        <li aria-current={review() ? "step" : undefined}><ChevronRight aria-hidden="true" />2 · Confirm setup</li>
      </ol>
      <form hidden={review()} method="post" onSubmit={e => { e.preventDefault(); if (password.validate()) setReview(true) }}>
        <AccountSection title="First administrator" icon={LockKeyhole} hint={<>
          Create an administrator to manage accounts, pipelines and permissions. {p.local
            ? "Next, you’ll review what changes when you enable sign-in."
            : <>You’ll need the coordinator’s <code>NEBULA_TOKEN</code> in the next step.</>}
        </>}>
          <div class="auth-fields">
            <div class="auth-field">
              <label>Username
                <input ref={username} name="name" autocomplete="username" autocapitalize="none" spellcheck={false} required
                  pattern="[A-Za-z0-9][A-Za-z0-9._\-]{0,63}" aria-describedby="username-help" />
              </label>
              <span class="hint" id="username-help">Start with a letter or number. Use up to 64 letters, numbers, dots, underscores or hyphens.</span>
            </div>
            <password.Fields />
            <div class="auth-options">
              <button type="button" class="launch-link" onClick={p.cancel}>{p.local ? "Cancel" : "Sign in instead"}</button>
              <button type="submit" class="primary">Continue <ArrowRight /></button>
            </div>
          </div>
        </AccountSection>
      </form>
      <Show when={review()}>
        <ConfirmSetup local={p.local} cancel={p.cancel} name={username.value} password={password.value} back={back} />
      </Show>
    </div>
  </div>
}

function ConfirmSetup(p: Props & { name: string; password: () => string; back: () => void }) {
  const action = createAction()
  const [confirmed, confirm] = createSignal(false)
  const title = p.local ? "Review sign-in" : "Authorize setup"
  let form!: HTMLFormElement
  onSettled(() => form.focus())
  function create(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    if (p.local && !confirmed()) return
    const token = p.local ? undefined : new FormData(e.currentTarget).get("token")
    void action.run(async () => {
      await post("/auth/setup", { name: p.name, password: p.password(), token })
      history.replaceState(null, "", "/")
      checkSession()
    })
  }
  return <form method="post" ref={form} tabindex="-1" aria-label={title} onSubmit={create}>
    <AccountSection title={title} icon={ShieldCheck} hint={<>
      You’ll be signed in as <strong>{p.name}</strong>, the first administrator of this coordinator.
    </>}>
      <div class="auth-fields">
        <Show when={p.local} fallback={
          <div class="auth-field">
            <label>Bootstrap token<input type="password" name="token" autocomplete="off" required aria-describedby="token-help" /></label>
            <span class="hint" id="token-help">Enter the value of <code>NEBULA_TOKEN</code> from the coordinator’s environment. Ask the operator who started Nebula if you need it.</span>
          </div>
        }>
          <ul class="auth-changes">
            <li><ShieldCheck /><span>Everyone must sign in. Sign-in stays on after restarts, even on this computer.</span></li>
            <li><KeyRound /><span>Pipe your password into <code>nebula login {location.origin} --user {p.name}</code> to use the CLI. Scripts will need a token.</span></li>
            <li><Workflow /><span>For triggers without a service account, grant <code>system:automation</code> the <code>use</code> role on an agent or pool.</span></li>
          </ul>
          <label class="auth-opt-in"><input type="checkbox" required checked={confirmed()} onChange={e => confirm(e.currentTarget.checked)} />
            Require sign-in on this coordinator from now on</label>
        </Show>
        <AuthError message={action.error()} />
        <div class="auth-options">
          <button type="button" class="link" onClick={p.cancel} disabled={action.busy()}>{p.local ? "Cancel" : "Sign in instead"}</button>
          <button type="button" class="launch-link" onClick={p.back} disabled={action.busy()}><ArrowLeft />Back</button>
          <button type="submit" class="primary" disabled={action.busy() || (p.local && !confirmed())}>
            {action.busy() ? "Creating administrator…" : p.local ? "Create admin and enable sign-in" : "Create administrator"}
          </button>
        </div>
      </div>
    </AccountSection>
  </form>
}
