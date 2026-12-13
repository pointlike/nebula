import { createQuery } from "./query"
import { createMemo, createSignal, For, Match, Show, Switch, snapshot, untrack } from "solid-js"
import { CalendarClock, ChevronLeft } from "@lucide/solid"
import { api, key, post, short, type Catalog, type Pipeline, type Revision } from "./catalog"
import { Parameters, parseInput } from "./Launch"
import { createAction, dateTime, label, request } from "./model"
import { auth, dashboardKinds, events, hook, kinds, missed, scheduled, type Kind, type Schedule, type Trigger, type TriggerConfig } from "./trigger"

export function SchedulePreview(p: { schedule: Schedule; activeID?: string }) {
  const action = createAction()
  const [times, setTimes] = createSignal<number[]>()
  const preview = () => action.run(async () => {
    setTimes(undefined)
    setTimes(await post<number[]>("/api/triggers/preview", p.activeID ? { id: p.activeID } : p.schedule))
  })
  return <div class="schedule-preview">
    <button class="launch-link" type="button" disabled={action.busy()} onClick={preview}>
      <CalendarClock /> {action.busy() ? "Checking…" : "Preview schedule"}
    </button>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <Show when={times()}>{dates => <div role="status">
      <p>{p.schedule.every && !p.activeID ? "If started now" : "Upcoming times"} · {Intl.DateTimeFormat().resolvedOptions().timeZone}</p>
      <For each={dates()} fallback={<p>No upcoming times.</p>}>{at => <time>{dateTime(at)}</time>}</For>
    </div>}</Show>
  </div>
}

function ScheduleFields(p: { kind: Kind; original?: Trigger }) {
  const [cron, setCron] = createSignal(() => p.original?.cron || "0 9 * * 1-5")
  const [zone, setZone] = createSignal(() => p.original?.timezone || "UTC")
  const [every, setEvery] = createSignal(() => p.original?.every || "1h")
  const [policy, setPolicy] = createSignal<string>(p.original?.missed || "latest")
  const schedule = createMemo(() => p.kind === "cron"
    ? { cron: cron().trim(), timezone: zone().trim() } : { every: every().trim() })
  return <>
    <Show when={p.kind === "cron"} fallback={
      <label>Interval<input required name="every" value={every()} onInput={e => setEvery(e.currentTarget.value)} />
        <span class="hint">Use one duration unit, such as 15m or 2.5h. Minimum 1s.</span>
      </label>
    }>
      <div class="form-pair">
        <label>Cron expression<input required name="cron" spellcheck={false} value={cron()} onInput={e => setCron(e.currentTarget.value)} />
          <span class="hint">Minute, hour, day of month, month, weekday.</span>
        </label>
        <label>Time zone<input required name="timezone" spellcheck={false} value={zone()} onInput={e => setZone(e.currentTarget.value)} />
          <span class="hint">IANA name, such as America/New_York.</span>
        </label>
      </div>
    </Show>
    <div class="form-pair">
      <label>Missed runs
        <select name="missed" value={policy()} onChange={e => setPolicy(e.currentTarget.value)}>
          <For each={Object.entries(missed)}>{([value, text]) => <option value={value}>{text}</option>}</For>
        </select>
      </label>
      <Show when={policy() === "all"}>
        <label>Catch-up limit<input required type="number" name="limit" min="1" max="100" defaultValue={p.original?.limit || 10} /></label>
      </Show>
    </div>
    <Show when={schedule()} keyed>{value => <SchedulePreview schedule={value} />}</Show>
  </>
}

function HookFields(p: { kind: Kind; original?: Trigger }) {
  const git = p.original?.kind === "github" || p.original?.kind === "gitlab" ? p.original : undefined
  const [event, setEvent] = createSignal<string>(git?.event || "push")
  return <>
    <div class="form-pair">
      <label>Authentication
        <Show when={p.kind === "webhook"} fallback={
          <input readonly value={p.kind === "github" ? auth.hmac : auth.token} />
        }>
          <select name="authentication" value={p.original?.kind === "webhook" ? p.original.authentication : "bearer"}>
            <option value="bearer">{auth.bearer}</option><option value="hmac">{auth.hmac}</option>
          </select>
        </Show>
      </label>
      <label>Secret environment variable
        <input required name="secretEnv" maxlength={128} autocomplete="off" spellcheck={false} pattern="[A-Za-z_][A-Za-z0-9_]*"
          placeholder="NEBULA_HOOK_SECRET" defaultValue={p.original?.secretEnv || ""} />
        <span class="hint">Coordinator variable name only. Never enter the secret itself.</span>
      </label>
    </div>
    <Show when={p.kind !== "webhook"}>
      <div class="form-pair">
        <label>Repository<input name="repository" placeholder="org/repository" defaultValue={git?.repository || ""} />
          <span class="hint">Leave blank for any repository.</span>
        </label>
        <label>Event
          <select name="event" value={event()} onChange={e => setEvent(e.currentTarget.value)}>
            <option value="push">{events.push}</option><option value="tag">{events.tag}</option>
            <option value="pull_request">{p.kind === "gitlab" ? "Merge request" : events.pull_request}</option>
          </select>
        </label>
      </div>
      <label>
        <Show when={event() === "tag"} fallback={<>{event() === "pull_request" ? "Target branch patterns" : "Branch patterns"}
          <input name="branches" defaultValue={git?.branches?.join(", ") || ""} placeholder="main, release/*" />
        </>}>Tag patterns
          <input name="tags" defaultValue={git?.tags?.join(", ") || ""} placeholder="v*" />
        </Show>
        <span class="hint">Use * as a wildcard and separate patterns with commas. Leave blank to match all.</span>
      </label>
    </Show>
  </>
}

function CompletionFields(p: { target: Pipeline; pipelines: Pipeline[]; original?: Trigger }) {
  const sources = createMemo(() => p.pipelines.filter(pipe =>
    pipe.project === p.target.project && pipe.pipeline !== p.target.pipeline))
  return <div class="form-pair">
    <label>Source pipeline
      <select name="source" required value={p.original?.source || ""}>
        <option value="">Choose a pipeline</option>
        <For each={sources()}>{pipe => <option value={pipe.pipeline}>{key(pipe)}</option>}</For>
      </select>
      <Show when={!sources().length}><span class="hint">Publish another pipeline in {p.target.project} to use completion triggers.</span></Show>
    </label>
    <label>When to launch
      <select name="event" value={p.original?.kind === "completion" ? p.original.event : "success"}>
        <option value="success">{events.success}</option><option value="completed">{events.completed}</option>
      </select>
    </label>
  </div>
}

// Only send the active kind's configuration. In particular, omitted webhook
// input passes the body through, while an explicit JSON null is static input.
function condition(kind: Kind, data: FormData): Partial<TriggerConfig> {
  const text = (name: string) => String(data.get(name) || "").trim()
  const patterns = (name: string) => text(name).split(",").map(s => s.trim()).filter(Boolean)
  if (scheduled(kind)) return {
    ...kind === "cron" ? { cron: text("cron"), timezone: text("timezone") } : { every: text("every") },
    missed: text("missed") as Trigger["missed"], limit: data.has("limit") ? Number(data.get("limit")) : undefined,
  }
  const event = text("event")
  if (kind === "completion") return { event, source: text("source") }
  const secretEnv = text("secretEnv")
  if (kind === "webhook") return { secretEnv, authentication: text("authentication") as Trigger["authentication"] }
  return {
    secretEnv, authentication: kind === "github" ? "hmac" : "token", event, repository: text("repository"),
    ...event === "tag" ? { tags: patterns("tags") } : { branches: patterns("branches") },
  }
}

export function TriggerForm(p: {
  catalog: Catalog; pipe?: Pipeline; trigger?: Trigger; cancel: string; saved: (t: Trigger) => Promise<void>
}) {
  // Capture the exact version and defaults being edited, independent of polling
  // or a new catalog publication via SSE.
  const { original, pipelines, initial } = untrack(() => {
    const original = p.trigger && structuredClone(snapshot(p.trigger))
    const pipelines = p.catalog.pipelines.filter(pipe => !original || pipe.project === original.project)
    const initial = original || p.pipe || pipelines.find(pipe => pipe.state === "active") || pipelines[0]
    return { original, pipelines, initial }
  })
  const [targetID, setTarget] = createSignal(initial ? key(initial) : "")
  const target = createMemo(() => pipelines.find(pipe => key(pipe) === targetID()))
  const [digest, setDigest] = createSignal(original?.revision || "")
  const entries = createQuery(target, pipe => request<Revision[]>(api(pipe)))
  const revision = createMemo(() => !entries.error && !entries.loading && entries.data?.find(r => r.digest === (digest() || target()?.current)))
  const [kind, setKind] = createSignal<Kind>(original?.kind || "cron")
  const [override, setOverride] = createSignal(original?.kind === "webhook" && original.input !== undefined)
  const useInput = () => kind() !== "webhook" || override()
  const stale = () => original && p.trigger?.version !== original.version
  const republished = () => !digest() && target()?.current !== p.catalog.pipelines.find(pipe => key(pipe) === targetID())?.current
  const action = createAction()
  function submit(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const data = new FormData(e.currentTarget)
    const pipe = target(), rev = revision()
    if (!pipe || !rev || stale()) return
    void action.run(async () => {
      const config: TriggerConfig = {
        project: pipe.project, pipeline: pipe.pipeline, revision: digest(),
        name: String(data.get("name")), kind: kind(), paused: data.has("paused"), keepPayload: data.has("keepPayload"),
        ...condition(kind(), data),
      }
      if (useInput()) config.input = parseInput(data, rev.metadata.inputs)
      const path = location.hash
      const saved = await post<Trigger>("/api/triggers", { ...config, id: original?.id, version: original?.version })
      if (location.hash === path) await p.saved(saved)
    })
  }
  return <div class="form-shell trigger-editor">
    <a class="eyebrow trigger-back" href={p.cancel}><ChevronLeft /> {original?.name || "Triggers"}</a>
    <h1>{original ? "Edit trigger" : "New trigger"}</h1>
    <form class="sheet" onSubmit={submit}>
      <fieldset>
        <legend>Trigger details</legend>
        <div class="form-pair">
          <label>Trigger name
            <input name="name" required maxlength={100} pattern="[a-zA-Z0-9][a-zA-Z0-9._\-]{0,99}" defaultValue={original?.name || ""}
              title="Start with a letter or digit. Use letters, digits, dots, underscores or hyphens." placeholder="weekday-build" />
          </label>
          <label>Type
            <select name="kind" value={kind()} onChange={e => setKind(e.currentTarget.value as Kind)}>
              <For each={Object.entries(dashboardKinds)}>{([value, text]) => <option value={value}>{text}</option>}</For>
            </select>
          </label>
        </div>
        <div class="form-pair">
          <label>Target project / pipeline
            <select name="target" disabled={!!p.pipe} required value={targetID()} onChange={e => { setTarget(e.currentTarget.value); setDigest("") }}>
              <For each={pipelines}>{pipe =>
                <option value={key(pipe)}>{key(pipe)}{pipe.state !== "active" ? ` · ${label(pipe.state)}` : ""}</option>
              }</For>
            </select>
          </label>
          <Switch>
            <Match when={!target()}><p>No target available. <a class="link" href="#@pipelines">View pipelines</a></p></Match>
            <Match when={entries.error}><div class="error" role="alert">{entries.error?.message} <button type="button" onClick={() => entries.refetch()}>Retry</button></div></Match>
            <Match when={entries.loading}><p>Loading revisions…</p></Match>
            <Match when={entries.data}>{list =>
              <label>Pipeline revision
                <select name="revision" value={digest()} onChange={e => setDigest(e.currentTarget.value)}>
                  <option value="">Follow current · {short(target()!.current)}</option>
                  <For each={list()}>{rev => <option value={rev.digest}>Pin {short(rev.digest)} · {dateTime(rev.created)}</option>}</For>
                </select>
                <Show when={!revision()}><span role="alert">Revision unavailable. Choose another revision.</span></Show>
                <Show when={republished()}><span role="alert">A new revision was published. Saving will validate these inputs against the new current revision.</span></Show>
              </label>
            }</Match>
          </Switch>
        </div>
      </fieldset>
      <fieldset>
        <legend>{kinds[kind()]}</legend>
        <Switch>
          <Match when={scheduled(kind())}><ScheduleFields kind={kind()} original={original} /></Match>
          <Match when={hook(kind())}><HookFields kind={kind()} original={original} /></Match>
          <Match when={target()} keyed>{pipe => <CompletionFields target={pipe} pipelines={pipelines} original={original} />}</Match>
        </Switch>
      </fieldset>
      <fieldset>
        <legend>Pipeline input</legend>
        <Show when={kind() === "webhook"}>
          <label class="inline"><input type="checkbox" checked={override()} onChange={e => setOverride(e.currentTarget.checked)} />
            <span>Use static input instead of the webhook body</span>
          </label>
        </Show>
        <Show when={useInput() && revision()} keyed>{rev =>
          <Parameters fields={rev.metadata.inputs} input={targetID() === key(initial) ? original?.input : undefined} />
        }</Show>
      </fieldset>
      <fieldset>
        <legend>Options</legend>
        <Show when={!scheduled(kind())}>
          <label class="inline"><input name="keepPayload" type="checkbox" defaultChecked={original?.keepPayload} />
            <span>Store event payloads for replay
              <span class="hint">Retained events may include sensitive data. This only affects future deliveries.</span>
            </span>
          </label>
        </Show>
        <label class="inline"><input name="paused" type="checkbox" defaultChecked={original?.paused} />
          <span>Paused<span class="hint">Prevent automatic launches until you resume this trigger.</span></span>
        </label>
      </fieldset>
      <Show when={stale()}><div class="error" role="alert">This trigger changed while you were editing. <a href={p.cancel}>View the latest version</a></div></Show>
      <Show when={action.error()}><div class="error" role="alert">{action.error()}</div></Show>
      <div class="form-end"><a href={p.cancel}>Cancel</a>
        <button class="primary" type="submit" disabled={!revision() || stale() || action.busy()}>
          {action.busy() ? "Saving…" : original ? "Save changes" : "Create trigger"}
        </button>
      </div>
    </form>
  </div>
}
