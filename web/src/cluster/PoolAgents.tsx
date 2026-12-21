import { createMemo, createSignal, For, onCleanup, Show } from "solid-js"
import { ArrowRightLeft, UserPlus } from "@lucide/solid"
import { post } from "../catalog"
import { CopyButton, createAction, dateTime, label } from "../model"
import { HeaderActions } from "../PageHeader"
import { AgentStatus } from "./AgentControls"
import { platform } from "./agentState"
import { agentChange, enrollCommand, type AgentAction, type Member, type Registration } from "./poolData"
import { listSearch, localPage, Pager, SearchBox } from "./QueueList"
import { ManagementDialog, SaveError, type Management } from "./ResourceControls"
import { agentHref } from "./types"
import { Badge } from "./ui"

type Props = {
  admin: Management; name: string; members: Member[]; locked: boolean
  refresh: () => void
}
type Selection = { action: AgentAction; agent: Registration } | { action: "enroll" }
type Enrollment = { token: string; expires: number }

function Token(p: { result: Enrollment & { id: string }; close: () => void }) {
  const command = () => enrollCommand(location.origin, p.result.id)
  return <>
    <p>Copy this single-use token now. It expires {dateTime(p.result.expires)} and won’t be shown again.</p>
    <div class="command"><code>{p.result.token}</code><CopyButton what="enrollment token" value={p.result.token} /></div>
    <p>On <strong>{p.result.id}</strong>, set <code>NEBULA_ENROLL_TOKEN</code> to the token and run:</p>
    <div class="command"><code>{command()}</code><CopyButton what="enrollment command" value={command()} /></div>
    <p>Then start the worker from the same directory:</p>
    <div class="command"><code>nebula agent --connect {location.origin} --name {p.result.id}</code></div>
    <footer><button class="primary" onClick={p.close}>Done</button></footer>
  </>
}

function AgentDialog(p: Props & { selection: Selection; close: () => void }) {
  const selection = p.selection
  const save = createAction()
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  const [token, setToken] = createSignal<Enrollment & { id: string }>()
  const moving = selection.action === "move"
  const title = selection.action === "enroll" ? "Enroll agent" : `${label(selection.action)} agent “${selection.agent.id}”`
  const choices = createMemo(() => Object.entries(p.admin.state()?.config.pools ?? {})
    .filter(([name, pool]) => name !== p.name && !pool.archived).map(([name]) => name).sort())
  const reload = () => { p.close(); p.refresh(); void p.admin.reload() }
  function submit(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    if (p.locked) return
    const form = new FormData(e.currentTarget)
    void save.run(async () => {
      if (selection.action === "enroll") {
        const id = String(form.get("id")).trim()
        if (!id) throw new Error("Enter an agent ID.")
        const result = await post<Enrollment>("/api/admin/agents/enroll",
          { id, pool: p.name, ttl: form.get("ttl") }, controller.signal)
        if (!controller.signal.aborted) setToken({ ...result, id })
      } else {
        const body = agentChange(selection.agent, selection.action, p.admin.state()!, String(form.get("pool") || ""))
        await post("/api/admin/agents", body, controller.signal)
        if (!controller.signal.aborted) {
          p.refresh()
          p.close()
        }
      }
    })
  }
  return <ManagementDialog title={token() ? "Enrollment token" : title} close={p.close} busy={save.busy()}>
    <Show when={token()} fallback={
      <form onSubmit={submit}>
        <Show when={selection.action === "enroll"} fallback={
          <Show when={moving} fallback={
            <p>{selection.action === "disable"
              ? `Block new work and connections in ${p.name}. Authorized work can finish. This agent keeps its seat.`
              : selection.action === "revoke"
                ? `Permanently revoke this credential and release its seat in ${p.name}. Wait for work and receipts to clear. Rejoining requires a new invitation and a fresh agent directory.`
                : `Allow this agent to authenticate in ${p.name} again.`}</p>
          }>
            <p>Moving from <strong>{p.name}</strong> changes which pool permissions and placement rules apply to this agent.</p>
            <p class="hint">Take the agent offline or drain it first. Wait for outstanding work and receipts to clear.</p>
            <label>Destination pool
              <select name="pool" required>
                <option value="">Select a pool</option>
                <For each={choices()}>{name => <option value={name}>{name}</option>}</For>
              </select>
            </label>
            <Show when={!choices().length}><p>No other active pools. Create or revive a destination first.</p></Show>
          </Show>
        }>
          <p>Issue a one-time token for a worker joining <strong>{p.name}</strong>. This replaces any outstanding token for the same ID.</p>
          <label>Agent ID<input name="id" required autofocus maxlength="100" autocomplete="off" placeholder="builder-01" /></label>
          <label>Token lifetime
            <select name="ttl">
              <option value="15m">15 minutes</option>
              <option value="5m">5 minutes</option>
              <option value="1h">1 hour</option>
            </select>
          </label>
        </Show>
        <Show when={p.locked}><p role="status">Waiting for current registrations and pool settings.</p></Show>
        <SaveError message={save.error()} reload={reload} />
        <footer class="run-actions">
          <button type="button" onClick={p.close} disabled={save.busy()}>Cancel</button>
          <button class="primary" type="submit" disabled={save.busy() || p.locked || (moving && !choices().length)}>
            {save.busy() ? "Saving…" : selection.action === "enroll" ? "Create token" : `${label(selection.action)} agent`}
          </button>
        </footer>
      </form>
    }>{result => <Token result={result()} close={() => { p.refresh(); p.close() }} />}</Show>
  </ManagementDialog>
}

export function PoolAgents(p: Props) {
  const [selection, select] = createSignal<Selection>()
  const field = listSearch(new Map(), () => p.name)
  const rows = createMemo(() => !field.term() ? p.members : p.members.filter(m => field.matches(
    [m.id, m.registration?.source, m.agent?.os, m.agent?.arch, ...(m.agent?.labels ?? [])].join(" "))))
  const page = localPage(rows, field)
  const archived = () => p.admin.policy(p.name)?.archived
  return <section class="sheet cx-table q-paged mg-members" aria-label="Pool agents">
    <div class="q-bar">
      <h2>Agents <small>{p.members.length}</small></h2>
      <Show when={!archived()}>
        <HeaderActions>
          <button class="primary header-action" disabled={p.locked} onClick={() => select({ action: "enroll" })}
            aria-haspopup="dialog" title="Enroll agent" aria-label="Enroll agent"><UserPlus /><span>Enroll agent</span></button>
        </HeaderActions>
      </Show>
      <Show when={p.members.length > 8 || field.query()}>
        <SearchBox field={field} placeholder="Search agents" first={page.items()[0]?.agent && agentHref(page.items()[0].id)} />
      </Show>
    </div>
    <div class="cx-head" aria-hidden="true"><span>Agent</span><span>Status</span><span>Registration</span><span>Actions</span></div>
    <For each={page.items()} keyed={m => m.id} fallback={
      <div class="q-empty" role="status">{field.term() ? "No matching agents." : "No agents in this pool."}</div>
    }>{member => {
      const registration = () => member().registration
      const source = () => registration()?.source
      const toggle = () => registration()?.disabled ? "enable" : "disable"
      return <div class="cx-row">
        <Show when={member().agent} fallback={<strong>{member().id}</strong>}>{a =>
          <div>
            <a class="link" href={agentHref(member().id)}>{member().id}</a>
            <p class="hint"><a href={agentHref(member().id, "capabilities")}>{platform(a())}</a></p>
          </div>
        }</Show>
        <Show when={!registration()?.disabled} fallback={<Badge tone="red">Disabled</Badge>}>
          <Show when={member().agent} fallback={<Badge>Offline</Badge>}>{a => <AgentStatus agent={a()} />}</Show>
        </Show>
        <span>{source() === "config" ? "Server config" : source() ? label(source()!) : "Fleet only"}</span>
        <div class="cluster-actions">
          <Show when={source() === "enrolled"} fallback={<span class="hint">Read-only</span>}>
            <Show when={registration()?.disabled} fallback={
              <button class="launch-link" disabled={p.locked} aria-label={`Move ${member().id}`}
                onClick={() => select({ action: "move", agent: registration()! })}><ArrowRightLeft />Move</button>
            }>
              <button class="launch-link cluster-danger" disabled={p.locked} aria-label={`Revoke ${member().id}`}
                onClick={() => select({ action: "revoke", agent: registration()! })}>Revoke</button>
            </Show>
            <button class={`launch-link${toggle() === "disable" ? " cluster-danger" : ""}`}
              disabled={p.locked || (archived() && toggle() === "enable")} aria-label={`${label(toggle())} ${member().id}`}
              onClick={() => select({ action: toggle(), agent: registration()! })}>{label(toggle())}</button>
          </Show>
        </div>
      </div>
    }}</For>
    <Pager subject="agents" total={rows().length} start={page.start()} move={page.move} />
    <Show when={selection()} keyed>{s => <AgentDialog {...p} selection={s} close={() => select()} />}</Show>
  </section>
}
