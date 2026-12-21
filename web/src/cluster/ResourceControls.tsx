import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { Archive, ArchiveRestore, Boxes, History, Layers3, Pencil, Plus, RefreshCw, X } from "@lucide/solid"
import { href, key, post, type Catalog } from "../catalog"
import { createAction, dateTime, label, request } from "../model"
import { HeaderActions } from "../PageHeader"
import { createQuery } from "../query"
import { localPage, Pager } from "./QueueList"
import { policy, relatedPipelines, resourceChange, type Edit, type Kind, type Policy, type State } from "./resourceData"
import { Dialog } from "./ui"
import "./management.css"

// Keep configuration separate from scheduler/fleet polling. A successful write
// returns the new state, and a late read must never overwrite that response.
export function createManagement(kind: Kind, active: () => boolean, saved: (name: string) => void) {
  const [state, set] = createSignal<State>()
  const [error, fail] = createSignal("")
  const [loading, pending] = createSignal(false)
  const lifetime = new AbortController()
  let read: AbortController | undefined
  async function reload() {
    read?.abort()
    const c = read = new AbortController()
    pending(true)
    fail("")
    try {
      const result = await request<State>("/api/admin", { signal: AbortSignal.any([c.signal, AbortSignal.timeout(10000)]) })
      if (!c.signal.aborted) set(result)
    } catch (e) {
      if (!c.signal.aborted) fail((e as Error).message)
    } finally {
      if (c === read) pending(false)
    }
  }
  createEffect(createMemo(active), enabled => {
    if (enabled) void reload()
    else set(undefined)
    return () => read?.abort()
  })
  onCleanup(() => lifetime.abort())
  async function save(before: State, edit: Edit) {
    const body = resourceChange(before, kind, edit)
    const result = await post<State>("/api/admin", body, lifetime.signal)
    if (lifetime.signal.aborted || !active()) return
    read?.abort()
    pending(false)
    fail("")
    set(result)
    saved(edit.name)
  }
  return {
    kind, noun: kind === "queues" ? "queue" : "pool", state, loading, error, reload, save,
    owner: (name: string) => state()?.owners?.[`${kind}/${name}`],
    policy: (name: string) => policy(state(), kind, name),
  }
}

export type Management = ReturnType<typeof createManagement>
type Details = { admin: Management; name: string }

export function ConfigWarning(p: { admin: Management }) {
  return <Show when={p.admin.error()}>{error =>
    <div role="alert" class="error">Configuration unavailable. {error()} <button class="link" onClick={p.admin.reload}>Retry</button></div>
  }</Show>
}

export function Reload(p: { admin: Management; refresh?: () => void }) {
  return <button class="icon" title="Refresh configuration" aria-label="Refresh configuration" disabled={p.admin.loading()}
    onClick={() => { void p.admin.reload(); p.refresh?.() }}><RefreshCw /></button>
}

export function ManagementDialog(p: { title: string; close: () => void; children: JSX.Element; busy?: boolean }) {
  return <Dialog label={p.title} class="cx-modal mg-dialog" close={p.close} busy={p.busy}>
    <section>
      <div class="finder-head"><h2>{p.title}</h2><button class="icon" aria-label="Close" disabled={p.busy} onClick={p.close}><X /></button></div>
      {p.children}
    </section>
  </Dialog>
}

export function SaveError(p: { message: string; reload: () => void }) {
  return <Show when={p.message}>{msg =>
    <div class="error" role="alert">{msg()}
      <Show when={msg().startsWith("HTTP 409:")}>
        {" "}<button class="link" onClick={p.reload} type="button">Reload latest and review</button>
      </Show>
    </div>
  }</Show>
}

type Draft = { state: State; name: string; action: Edit["action"] }

function Editor(p: { admin: Management; draft: Draft; close: () => void }) {
  const save = createAction()
  const { action, name, state } = p.draft
  const { kind, noun } = p.admin
  const item = policy(state, kind, name)
  const create = action === "create"
  const fields = create || action === "edit"
  const title = create ? `New ${noun}` : `${label(action)} ${noun} “${name}”`
  function submit(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const form = new FormData(e.currentTarget)
    void save.run(async () => {
      await p.admin.save(state, {
        name: name || String(form.get("name")).trim(), action, description: String(form.get("description") || ""),
        weight: Number(form.get("weight")), limit: Number(form.get("limit")),
      })
      p.close()
    })
  }
  return <ManagementDialog title={title} close={p.close} busy={save.busy()}>
    <form onSubmit={submit}>
      <Show when={fields} fallback={
        <p>{action === "archive"
          ? `This ${noun} will be unavailable for new ${kind === "queues" ? "runs" : "enrollments"}. Its settings and change history are kept.`
          : `Make this ${noun} available again with its saved settings.`}</p>
      }>
        <Show when={create}>
          <label>Name<input name="name" required autofocus maxlength="100" autocomplete="off" placeholder={kind === "queues" ? "builds" : "linux-workers"} /></label>
        </Show>
        <label>Description<textarea name="description" rows={2} value={item?.description || ""} placeholder="Optional" /></label>
        <Show when={kind === "queues"}>
          <label>Queue weight<input name="weight" type="number" min="1" max="2147483647" required value={item?.weight ?? 1} />
            <span class="hint">Higher weights give this queue a larger share of available capacity.</span>
          </label>
        </Show>
        <label>{kind === "queues" ? "Concurrent run limit" : "Agent limit"}
          <input name="limit" type="number" min="0" max="2147483647" required value={item?.maxConcurrentRuns ?? item?.maxAgents ?? 0} />
          <span class="hint">Set to 0 for unlimited.</span>
        </label>
      </Show>
      <SaveError message={save.error()} reload={() => { p.close(); void p.admin.reload() }} />
      <footer class="run-actions">
        <button type="button" disabled={save.busy()} onClick={p.close}>Cancel</button>
        <button class="primary" type="submit" disabled={save.busy()}>
          {save.busy() ? "Saving…" : action === "edit" ? "Save changes" : `${label(action)} ${noun}`}
        </button>
      </footer>
    </form>
  </ManagementDialog>
}

type Revision = {
  version: number; at: number; actor: string; owner?: string
  changes: { key: string; action: string; before?: Policy; after?: Policy }[]
}

function summary(value: Policy) {
  return [
    value.archived ? "Archived" : "Active",
    value.weight == null ? `Agents: ${value.maxAgents || "unlimited"}` :
      `Weight: ${value.weight} · Concurrent runs: ${value.maxConcurrentRuns || "unlimited"}`,
    value.description,
  ].filter(Boolean).join(" · ")
}

function Changes(p: { resource: string; close: () => void }) {
  const query = createQuery(() => p.resource, key => request<Revision[]>(`/api/admin/history?key=${encodeURIComponent(key)}`))
  const rows = createMemo(() => query.error ? [] : (query.data ?? []).flatMap(r =>
    r.changes.filter(c => c.key === p.resource).map(change => ({ ...r, change }))))
  return <ManagementDialog title={`Change history · ${p.resource}`} close={p.close}>
    <div class="mg-history">
      <Show when={!query.error} fallback={<div class="error" role="alert">{query.error?.message} <button class="link" onClick={query.refetch}>Retry</button></div>}>
        <For each={rows()} fallback={<p role="status">{query.loading ? "Loading history…" : "No recorded changes."}</p>}>{row =>
          <article>
            <strong>{label(row.change.action)} · v{row.version}</strong> · {row.actor}
            <p class="hint">{dateTime(row.at)} · {row.owner || "Manual"}</p>
            <Show when={row.change.before}>{v => <p>Before: {summary(v())}</p>}</Show>
            <Show when={row.change.after}>{v => <p>After: {summary(v())}</p>}</Show>
          </article>
        }</For>
      </Show>
    </div>
  </ManagementDialog>
}

export function ResourceActions(p: { admin: Management; name?: string }) {
  const [draft, set] = createSignal<Draft>()
  const [history, show] = createSignal(false)
  const name = () => p.name || ""
  const disabled = () => p.admin.loading() || !p.admin.state() || !!p.admin.error()
  const archived = () => p.admin.policy(name())?.archived
  function edit(action: Edit["action"]) {
    if (!disabled()) set({ action, state: p.admin.state()!, name: name() })
  }
  return <>
    <Show when={name()} fallback={
      <HeaderActions>
        <button class="primary header-action" disabled={disabled()} onClick={() => edit("create")} aria-haspopup="dialog"
          title={`New ${p.admin.noun}`} aria-label={`New ${p.admin.noun}`}><Plus /><span>New {p.admin.noun}</span></button>
      </HeaderActions>
    }>
      <button class="launch-link" onClick={() => show(true)}><History />History</button>
      <Show when={p.admin.policy(name()) && !p.admin.owner(name())}>
        <Show when={!archived()} fallback={
          <button class="primary" disabled={disabled()} onClick={() => edit("revive")}><ArchiveRestore />Revive {p.admin.noun}</button>
        }>
          <button class="launch-link" disabled={disabled()} onClick={() => edit("edit")}><Pencil />Edit {p.admin.noun}</button>
          <Show when={p.admin.kind !== "queues" || name() !== "default"}>
            <button class="launch-link cluster-danger" disabled={disabled()} onClick={() => edit("archive")}><Archive />Archive</button>
          </Show>
        </Show>
      </Show>
    </Show>
    <Show when={draft()} keyed>{data => <Editor admin={p.admin} draft={data} close={() => set()} />}</Show>
    <Show when={history()}><Changes resource={`${p.admin.kind}/${name()}`} close={() => show(false)} /></Show>
  </>
}

export function ResourceName(p: Details) {
  const subtitle = createMemo(() => {
    const policy = p.admin.policy(p.name)
    if (!policy) return ""
    return [policy.description, p.admin.owner(p.name) || "Manual"].filter(Boolean).join(" · ")
  })
  return <div class="cx-identity">
    <Show when={p.admin.kind === "queues"} fallback={<Boxes aria-hidden="true" />}><Layers3 aria-hidden="true" /></Show>
    <div><strong title={p.name}>{p.name}</strong><Show when={subtitle()}>{text => <span title={text()}>{text()}</span>}</Show></div>
  </div>
}

export function ResourceToolbar(p: Details & { refresh: () => void; children: JSX.Element }) {
  return <div class="mg-toolbar">
    {p.children}
    <Show when={p.admin.policy(p.name)}>{item =>
      <div class="mg-info">
        <Show when={item().description}><p>{item().description}</p></Show>
        <Show when={p.admin.owner(p.name)} fallback={<span>Manually managed</span>}>{owner =>
          <span>Managed by <strong>{owner()}</strong>. Edit the manifest to change this {p.admin.noun}.</span>
        }</Show>
      </div>
    }</Show>
    <div class="cluster-actions">
      <Reload admin={p.admin} refresh={p.refresh} />
      <ResourceActions admin={p.admin} name={p.name} />
    </div>
  </div>
}

export function Related(p: Details) {
  const [opened, load] = createSignal(false)
  return <details class="sheet q-paged mg-related" onToggle={() => load(true)}>
    <summary>Related pipelines</summary>
    <p class="hint">{p.admin.kind === "queues" ? "Pipelines that use this queue by default, before launch overrides."
      : "Pipelines in projects that explicitly list this pool. Actual placement also depends on grants, boundaries and step requirements."}</p>
    <Show when={opened()}><PipelineLinks {...p} /></Show>
  </details>
}

function PipelineLinks(p: Details) {
  const query = createQuery(() => true, () => request<Catalog>("/api/pipelines"))
  const rows = createMemo(() => query.error || !p.admin.state() ? [] :
    relatedPipelines(p.admin.state()!, query.data?.pipelines ?? [], p.admin.kind, p.name))
  const page = localPage(rows)
  return <Show when={!query.error} fallback={<div class="error" role="alert">{query.error?.message} <button class="link" onClick={query.refetch}>Retry</button></div>}>
    <For each={page.items()} fallback={<p role="status">{query.loading ? "Loading pipelines…" : "No matching pipelines."}</p>}>{pipeline =>
      <a class="link" href={href(pipeline)}>{key(pipeline)} <small>{label(pipeline.state)}</small></a>
    }</For>
    <Pager subject="pipelines" total={rows().length} start={page.start()} move={page.move} />
  </Show>
}
