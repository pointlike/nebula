import { createMemo, createSignal, createUniqueId, For, onSettled, Show } from "solid-js"
import { ArrowRight, KeyRound, Plus, ScrollText } from "@lucide/solid"
import type { AccessState, Editor } from "../AdminAccess"
import { AdminTable, Choice, EditorError, fields, IdentityIcon, Suggestions, tableFilter, type Submission } from "../AdminUI"
import type { Catalog } from "../catalog"
import { request } from "../model"
import { createQuery } from "../query"
import type { Grant } from "../session"
import { AdminInspector } from "./Layout"
import { coverage, grantProblem, groups, roles } from "./permissions"
import { PermissionPage, RoleGuide, scopes, Subject, SubjectFilter } from "./PermissionUI"
import { permissionsHref } from "./routes"
import { grantOwner, type AdminState } from "./settings"

export function sensitiveGrant(role: string, scope: string) {
  return roles.find(r => r.role === role)?.sensitive || role === "use" && /^(secret|resource):/.test(scope)
}

export function confirmGrant(subject: string, role: string, scope: string) {
  const grant = roles.find(r => r.role === role)
  if (!grant || !sensitiveGrant(role, scope)) return true
  return confirm(`Grant ${role} on ${scope} to ${subject}? ${grant.description}`)
}

export function GrantFields(p: {
  state: AccessState; catalog?: Catalog; role: string; change: (role: string) => void; optional?: boolean
  initialScope?: string; automation?: boolean
}) {
  const id = createUniqueId()
  const selected = createMemo(() => roles.find(r => r.role === p.role))
  const choices = createMemo(() => {
    if (!selected()?.agents) return ["*", ...scopes(p.catalog)]
    const options = new Set(p.state.agents?.flatMap(a => [`pool:${a.pool}`, `agent:${a.id}`]))
    for (const g of p.state.grants ?? []) {
      if (/^(agent|pool):/.test(g.scope) || p.role === "use" && /^(secret|resource):/.test(g.scope)) options.add(g.scope)
    }
    return [...options]
  })
  const initialKind = selected()?.scope
  return <>
    <div class="form-pair">
      <label>{p.optional ? "Initial role (optional)" : "Role"}
        <select name={p.role ? "role" : undefined} value={p.role} onChange={e => p.change(e.currentTarget.value)}>
          <Show when={p.optional}><option value="">No initial grant</option></Show>
          <For each={groups}>{group => <optgroup label={group.group}>
            <For each={group.items}>{([role]) => <option value={role} disabled={p.automation && role !== "use"}>{role}</option>}</For>
          </optgroup>}</For>
        </select>
      </label>
      <Show when={selected()?.scope} keyed>{kind => {
        const [scope, setScope] = createSignal(kind === initialKind ? p.initialScope || "" : "")
        return <label>Scope
          <Show when={p.role !== "admin"} fallback={<input name="scope" value="*" readonly aria-describedby={id} />}>
            <input name="scope" list={`${id}-scopes`} required placeholder={kind} value={scope()}
              spellcheck={false} autocomplete="off" aria-describedby={id} onInput={e => setScope(e.currentTarget.value)} />
            <Suggestions id={`${id}-scopes`} options={choices()} query={scope()} />
          </Show>
        </label>
      }}</Show>
    </div>
    <Show when={selected()}>{grant =>
      <p id={id} class={grant().sensitive ? "access-danger" : "hint"}>
        {grant().description} Scope: <code>{grant().scope}</code>.
      </p>
    }</Show>
  </>
}

function Review(p: { grant: Grant; state: AccessState }) {
  let heading!: HTMLHeadingElement
  onSettled(() => heading.focus())
  const sensitive = () => sensitiveGrant(p.grant.role, p.grant.scope)
  const team = () => p.grant.subject.startsWith("team:")
  const members = createMemo(() => (p.state.members || []).filter(m => m.team === p.grant.subject).length)
  return <div class="ap-review" role="status">
    <h3 ref={heading} tabindex={-1}>Review grant</h3>
    <p>Grant <code>{p.grant.role}</code> on <code>{p.grant.scope}</code> to <strong>{p.grant.subject}</strong>.</p>
    <p>Coverage: {coverage(p.grant)}</p>
    <Show when={team()}><p>This affects {members()} current team {members() === 1 ? "member" : "members"} and anyone added later.</p></Show>
    <Show when={p.state.accounts.some(a => a.name === p.grant.subject && a.disabled)}>
      <p>This account is disabled. The grant will apply when the account is enabled.</p>
    </Show>
    <Show when={sensitive()}><p class="access-danger">Sensitive access. Confirm that the subject and scope are correct.</p></Show>
  </div>
}

type EditorProps = Editor & { subject: string; role: string }

function GrantForm(p: EditorProps & { close: () => void; owner: (g: Grant) => string | undefined }) {
  const subjects = createMemo(() => [...p.state.accounts.map(a => a.name), ...(p.state.teams || []), "system:automation"])
  const [subject, setSubject] = createSignal(subjects().includes(p.subject) ? p.subject : "")
  const automation = () => subject() === "system:automation"
  const initialRole = /^(secret|resource):/.test(p.scope) ? "use" : /^(agent|pool):/.test(p.scope) ? "view" : "viewer"
  const [role, setRole] = createSignal(automation() ? "use" : roles.find(r => r.role === p.role)?.role || initialRole)
  const [review, setReview] = createSignal<Grant>()
  const [problem, setProblem] = createSignal("")
  let form!: HTMLFormElement
  function edit() {
    setProblem("")
    setReview(undefined)
    p.dismiss()
  }
  function submit(e: Submission) {
    const data = fields(e)
    const pending = review()
    const grant = pending || { subject: data.subject, role: data.role, scope: data.scope.trim() }
    const error = !subjects().includes(grant.subject) ? "Choose an account or team." : grantProblem(grant)
    if (error) return setProblem(error)
    const owner = p.owner(grant)
    if (owner) return setProblem(`This grant is managed by ${owner}.`)
    if (p.state.grants?.some(g => g.subject === grant.subject && g.scope === grant.scope && g.role === grant.role)) {
      return setProblem("This direct grant already exists.")
    }
    if (!pending) setReview(grant)
    else if (confirmGrant(grant.subject, grant.role, grant.scope)) p.save("grant", grant, p.close)
  }
  return <form ref={form} class="ap-editor" onSubmit={submit} onInput={edit}>
    <fieldset disabled={!!review() || p.busy}>
      <Choice label="Subject" name="subject" placeholder="Choose an account or team" options={subjects()} value={subject()} change={name => {
        setSubject(name)
        if (name === "system:automation") setRole("use")
      }} />
      <GrantFields state={p.state} catalog={p.catalog} role={role()} change={setRole} automation={automation()} initialScope={p.scope} />
    </fieldset>
    <Show when={problem()}><div role="alert" class="error">{problem()}</div></Show>
    <Show when={review()}>{grant => <Review grant={grant()} state={p.state} />}</Show>
    <div class="form-end">
      <button type="button" disabled={p.busy} onClick={() => {
        if (!review()) return p.close()
        edit()
        onSettled(() => form.querySelector<HTMLElement>("[name=subject]")?.focus())
      }}>{review() ? "Back to edit" : "Cancel"}</button>
      <button class="primary" type="submit" disabled={p.busy}>
        {review() ? role() === "admin" ? "Grant admin access" : "Confirm grant" : "Review grant"}<ArrowRight />
      </button>
    </div>
  </form>
}

export function GrantEditor(p: EditorProps & { create: boolean }) {
  const admin = createQuery(() => true, () => request<AdminState>("/api/admin", { cache: "no-store" }))
  const owner = (g: Grant) => !admin.error && admin.data ? grantOwner(admin.data, g) : undefined
  const filter = tableFilter()
  if (p.subject) filter.search(p.subject)
  const [role, setRole] = createSignal("")
  const [kind, setKind] = createSignal("")
  const [selection, select] = createSignal<Grant | "new" | undefined>(p.create || p.role ? "new" : undefined)
  const creating = () => selection() === "new"
  const selected = () => {
    const row = selection()
    return row === "new" ? undefined : row
  }
  const visible = createMemo(() => {
    const rows = p.state.grants || []
    if (!role() && !kind()) return rows
    return rows.filter(g => (!role() || g.role === role()) && g.subject.startsWith(kind()))
  })
  function open(row?: Grant | "new") {
    p.dismiss()
    select(row)
  }
  function revoke(g: Grant) {
    const impact = g.subject.startsWith("team:") ? " All members will lose this assignment." : ""
    if (confirm(`Revoke ${g.role} on ${g.scope} from ${g.subject}?${impact} Other grants may still provide access.`)) {
      p.save("revoke", g, () => { if (selected() === g) select(undefined) })
    }
  }
  function Actions(a: { grant: Grant }) {
    const g = a.grant
    return <div class="access-actions">
      <Show when={!g.scope.includes(":")}>
        <a class="link" href={permissionsHref("matrix", g.subject, g.scope)}>Matrix</a>
      </Show>
      <Show when={owner(g)} fallback={
        <button class="access-danger" aria-label={`Revoke ${g.role} on ${g.scope} from ${g.subject}`}
          disabled={p.busy || admin.loading || !!admin.error} onClick={() => revoke(g)}>Revoke</button>
      }>{source => <span class="hint">Managed by <strong>{source()}</strong></span>}</Show>
    </div>
  }
  function OwnershipError() {
    return <Show when={admin.error}>{error =>
      <div class="error" role="alert">Couldn’t check grant ownership. {error().message}{" "}
        <button class="link" onClick={admin.refetch}>Retry</button>
      </div>
    }</Show>
  }
  return <PermissionPage view="grants" actions={<>
    <a class="launch-link header-action" href="#@access/audit" title="Audit log" aria-label="Audit log"><ScrollText /><span>Audit log</span></a>
    <button class="primary header-action" title="Grant access" aria-label="Grant access" onClick={() => open("new")}>
      <Plus /><span>Grant access</span>
    </button>
  </>} inspector={
    <AdminInspector open={creating() ? "new" : selected()?.subject || ""} title={creating() ? "Grant access" : "Grant details"}
      icon={KeyRound} close={() => open()}>
      <EditorError error={p.error} dismiss={p.dismiss} />
      <OwnershipError />
      <Show when={selected()} keyed fallback={<GrantForm {...p} owner={owner} close={() => select(undefined)} />}>{g =>
        <div class="ap-detail">
          <dl class="ad-metadata">
            <div><dt>Subject</dt><dd><Subject name={g.subject} /></dd></div>
            <div><dt>Role</dt><dd><strong>{g.role}</strong></dd></div>
            <div><dt>Scope</dt><dd><code>{g.scope}</code></dd></div>
          </dl>
          <p>{roles.find(r => r.role === g.role)?.description}</p>
          <Show when={g.role !== "admin"}><p>Coverage: {coverage(g)}</p></Show>
          <Show when={sensitiveGrant(g.role, g.scope)}><p class="ap-sensitive">Sensitive access</p></Show>
          <Actions grant={g} />
        </div>
      }</Show>
    </AdminInspector>
  }>
    <OwnershipError />
    <div class="ad-list ap-grants">
      <AdminTable label="Grants" unit="grant" rows={visible()} columns={["Subject", "Role", "Scope", "Access", "Actions"]}
        empty={p.state.grants?.length ? "No grants match these filters." : "No grants yet."}
        filter={filter} placeholder="Search subject, role or scope…" searchText={g => `${g.subject} ${g.role} ${g.scope}`}
        clear={role() || kind() ? () => { setRole(""); setKind("") } : undefined}
        tools={<>
          <select aria-label="Role" value={role()} onChange={e => { setRole(e.currentTarget.value); filter.move(0) }}>
            <option value="">All roles</option>
            <For each={roles}>{item => <option>{item.role}</option>}</For>
          </select>
          <SubjectFilter value={kind()} automation change={v => { setKind(v); filter.move(0) }} />
        </>}>{g => <>
        <td><div class="ap-name"><IdentityIcon name={g.subject} /><Subject name={g.subject} /></div></td>
        <td><button class="ad-open" onClick={() => open(g)} aria-current={selected() === g ? "true" : undefined}
          aria-label={`Details for ${g.subject} · ${g.role} on ${g.scope}`}>{g.role}</button>
          <Show when={sensitiveGrant(g.role, g.scope)}><span class="ap-sensitive">Sensitive</span></Show>
        </td>
        <td data-label="Scope"><code>{g.scope}</code></td>
        <td class="ad-note">{roles.find(r => r.role === g.role)?.description}</td>
        <td class="ad-actions-cell"><Actions grant={g} /></td>
      </>}</AdminTable>
    </div>
    <RoleGuide />
  </PermissionPage>
}
