import { createMemo, createSignal, createStore, For, Match, onSettled, Show, snapshot, Switch, untrack } from "solid-js"
import {
  CalendarClock, ChevronLeft, ChevronRight, Clock3, CodeXml, GitBranch, ListChecks, Radio, Rss,
  SlidersHorizontal, Webhook, Workflow,
} from "@lucide/solid"
import { api, key, post, short, type Identity, type Pipeline, type Revision } from "../catalog"
import { Parameters, parseInput } from "../Launch"
import { createAction, dateTime, label, request } from "../model"
import { createQuery } from "../query"
import { auth, editable, events, missed, type Trigger } from "../trigger"
import { category, definition, draft, expression, nameError, previewTiming, simple, sources, type Choice, type Draft, type Editable } from "./form"
import { occurrences, zone } from "./schedule"
import type { View } from "./types"
import "./editor.css"

const cards = {
  schedule: { title: "Schedule", icon: CalendarClock, tone: "violet", text: "Run at a local time, on a cron schedule or at a fixed interval." },
  git: { title: "Git event", icon: GitBranch, tone: "green", text: "Respond to pushes, tags and pull or merge requests on GitHub or GitLab." },
  webhook: { title: "Webhook", icon: Webhook, tone: "amber", text: "Receive a signed or token-authenticated JSON request from another service." },
  completion: { title: "Pipeline completion", icon: Workflow, tone: "violet", text: "Start a new run when another pipeline succeeds or finishes." },
  subscription: { title: "Subscription", icon: Rss, tone: "blue", text: "Share an event source across pipelines. See how to subscribe in nebula.ts." },
}
type Fields = { d: Draft; update: (patch: Partial<Draft>) => void }

function Choices(p: { editing: boolean; choose: (type: Choice) => void }) {
  const options = (Object.keys(cards) as Choice[]).filter(key => !p.editing || key !== "subscription")
  return <>
    <p>What should start a pipeline run?</p>
    <div class="ae-choices">
      <For each={options}>{key => {
        const card = cards[key]
        return <button type="button" class="sheet" onClick={() => p.choose(key)}>
          <span class="cx-tile" data-tone={card.tone}><card.icon /></span>
          <span><strong>{card.title}</strong><Show when={key === "subscription"}><small>Code only</small></Show>
            <span>{card.text}</span>
          </span>
          <ChevronRight />
        </button>
      }}</For>
    </div>
  </>
}

const subscription = `// nebula.ts · inside project({ ... })
pipelines: { build },
sources: { releases },
triggers: {
  stable: releases.on("release.published", build, {
    when: release => !release.version.includes("-rc"),
    input: release => ({ revision: release.version }),
  }),
},`

function Guide(p: { original?: Trigger; choose: () => void; sources: string }) {
  const sub = () => !p.original || p.original.kind === "subscription"
  return <section class="sheet ae-guide">
    <h2><CodeXml />{sub() ? "Subscriptions" : "Code-owned triggers"} are defined in nebula.ts</h2>
    <Show when={p.original}>{t =>
      <p>Edit <strong>{t().project}/{t().name}</strong> in the project’s <code>triggers</code> declaration.
        Republishing updates this trigger and preserves its pause state.</p>
    }</Show>
    <Show when={sub()}>
      <p>Call <code>.on()</code> on an existing source. In this example the <code>releases</code> source decodes
        a version string. Only stable releases start <code>build</code>, with that version as its revision input.</p>
      <pre tabindex="0" aria-label="Example subscription"><code>{subscription}</code></pre>
    </Show>
    <p>Run <code>nebula publish DIR</code> from your terminal, then use Dry run to check an example event.</p>
    <div>
      <Show when={!p.original}><button class="launch-link" onClick={p.choose}><ChevronLeft />Choose another type</button></Show>
      <Show when={sub()}><a class="launch-link" href={p.sources}><Radio />Browse sources</a></Show>
    </div>
  </section>
}

const modes = { simple: "Simple", cron: "Advanced cron", interval: "Interval" }
const weekdays = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"]
const policy = {
  latest: "After downtime, run only the most recent missed slot.",
  skip: "Skip slots more than one second late.",
  all: "Run the most recent missed slots in chronological order, up to the limit.",
}

function ScheduleFields(p: Fields) {
  function mode(next: string) {
    if (p.d.mode === next) return
    const cron = p.d.mode === "simple" && simple(p.d.cron) ? expression(p.d) : p.d.cron
    p.update({ mode: next, cron, ...next === "simple" && simple(cron) })
  }
  const timezones = ["UTC", ...(Intl.supportedValuesOf?.("timeZone") ?? [])]
  return <>
    <div class="ae-modes" role="group" aria-label="Schedule mode">
      <For each={Object.entries(modes)}>{([id, label]) =>
        <button type="button" aria-pressed={p.d.mode === id ? "true" : "false"} onClick={() => mode(id)}>{label}</button>
      }</For>
    </div>
    <Switch>
      <Match when={p.d.mode === "simple"}>
        <div class="ae-time">
          <label>Repeat
            <select name="frequency" value={p.d.frequency} onChange={e => p.update({ frequency: e.currentTarget.value })}>
              <option value="weekdays">Weekdays</option><option value="daily">Daily</option><option value="weekly">Weekly</option>
            </select>
          </label>
          <Show when={p.d.frequency === "weekly"}>
            <label>Day of week
              <select name="weekday" value={p.d.weekday} onChange={e => p.update({ weekday: e.currentTarget.value })}>
                <For each={weekdays}>{(day, i) => <option value={i()}>{day}</option>}</For>
              </select>
            </label>
          </Show>
          <label>Time<input required name="time" type="time" value={p.d.time} onInput={e => p.update({ time: e.currentTarget.value })} /></label>
        </div>
      </Match>
      <Match when={p.d.mode === "cron"}>
        <label>Cron expression
          <input required name="cron" spellcheck={false} value={p.d.cron} onInput={e => p.update({ cron: e.currentTarget.value })} />
          <span class="hint">Minute, hour, day of month, month, day of week. Example: <code>0 9 * * MON-FRI</code></span>
        </label>
      </Match>
      <Match when={p.d.mode === "interval"}>
        <label>Interval
          <input required name="every" spellcheck={false} value={p.d.every} onInput={e => p.update({ every: e.currentTarget.value })} />
          <span class="hint">Use one duration, from 1s to 36500d. For example, 15m or 2.5h.</span>
        </label>
      </Match>
    </Switch>
    <div class="form-pair">
      <label>{p.d.mode === "interval" ? "Preview time zone" : "Time zone"}
        <input required name="timezone" list="ae-zones" autocomplete="off" spellcheck={false} value={p.d.timezone}
          onInput={e => p.update({ timezone: e.currentTarget.value })} />
        <datalist id="ae-zones"><For each={timezones}>{z => <option value={z} />}</For></datalist>
      </label>
      <label>Missed runs
        <select name="missed" value={p.d.missed} onChange={e => p.update({ missed: e.currentTarget.value as Draft["missed"] })}>
          <For each={Object.entries(missed)}>{([value, text]) => <option value={value}>{text}</option>}</For>
        </select>
      </label>
    </div>
    <div class="ae-policy">
      <span class="hint">{policy[p.d.missed]}</span>
      <Show when={p.d.missed === "all"}>
        <label>Catch-up limit
          <input required type="number" name="limit" min="1" max="100" value={p.d.limit} onInput={e => p.update({ limit: e.currentTarget.value })} />
        </label>
      </Show>
    </div>
  </>
}

function HookFields(p: Fields & { git: boolean }) {
  const tag = () => p.d.event === "tag"
  return <>
    <Show when={p.git}>
      <div class="form-pair">
        <label>Provider
          <select name="provider" value={p.d.provider} onChange={e => p.update({ provider: e.currentTarget.value })}>
            <option value="github">GitHub</option><option value="gitlab">GitLab</option>
          </select>
        </label>
        <label>Event
          <select name="event" value={p.d.event} onChange={e => p.update({ event: e.currentTarget.value })}>
            <option value="push">Push</option><option value="tag">Tag</option>
            <option value="pull_request">{p.d.provider === "gitlab" ? "Merge request" : "Pull request"}</option>
          </select>
        </label>
      </div>
      <div class="form-pair">
        <label>Repository
          <input name="repository" placeholder="org/repository" value={p.d.repository} onInput={e => p.update({ repository: e.currentTarget.value })} />
        </label>
        <label>{tag() ? "Tag patterns" : p.d.event === "pull_request" ? "Target branch patterns" : "Branch patterns"}
          <input name={tag() ? "tags" : "branches"} placeholder={tag() ? "v*" : "main, release/*"} value={tag() ? p.d.tags : p.d.branches}
            onInput={e => p.update(tag() ? { tags: e.currentTarget.value } : { branches: e.currentTarget.value })} />
        </label>
      </div>
      <span class="hint">Repository names match exactly. Separate ref patterns with commas. <code>*</code> matches across slashes. Leave filters blank to match all.</span>
    </Show>
    <div class="form-pair">
      <label>Authentication
        <Show when={p.git} fallback={
          <select name="authentication" value={p.d.authentication} onChange={e => p.update({ authentication: e.currentTarget.value as Draft["authentication"] })}>
            <option value="bearer">{auth.bearer}</option><option value="hmac">{auth.hmac}</option>
          </select>
        }>
          <input readonly value={p.d.provider === "gitlab" ? auth.token : auth.hmac} />
        </Show>
      </label>
      <label>Secret environment variable
        <input name="secretEnv" required maxlength={128} autocomplete="off" spellcheck={false} pattern="[A-Za-z_][A-Za-z0-9_]*"
          placeholder="RELEASE_KEY" title="Enter a variable name, such as RELEASE_KEY." value={p.d.secretEnv}
          onInput={e => p.update({ secretEnv: e.currentTarget.value })} aria-describedby="ae-env" />
      </label>
    </div>
    <span id="ae-env" class="hint">Enter the coordinator environment variable name only. Never enter a secret value.</span>
  </>
}

function CompletionFields(p: Fields & { sources: Identity[] }) {
  return <>
    <div class="form-pair">
      <label>Source pipeline
        <select name="source" required value={p.d.source} onChange={e => p.update({ source: e.currentTarget.value })}>
          <option value="">Choose a pipeline</option>
          <For each={p.sources}>{pipe => <option value={pipe.pipeline}>{key(pipe)}</option>}</For>
        </select>
      </label>
      <label>When to launch
        <select name="event" value={p.d.completion} onChange={e => p.update({ completion: e.currentTarget.value })}>
          <option value="success">Successful runs</option><option value="completed">All completed runs</option>
        </select>
      </label>
    </div>
    <Show when={p.d.source && !p.sources.some(t => t.pipeline === p.d.source)}>
      <span class="ae-error" role="alert">This source is no longer available. Choose another pipeline.</span>
    </Show>
    <p class="hint">{p.sources.length ? "Only pipelines in the same project are available. Pipelines that would create a cycle are excluded."
      : "No eligible source in this project. Publish another pipeline or choose a different target."}</p>
  </>
}

function preview(d: Draft, now: number, original?: Trigger) {
  try {
    const timeZone = d.timezone.trim()
    if (!timeZone || /^[+-]/.test(timeZone)) throw Error("Enter an IANA time zone, such as Europe/Warsaw.")
    const times = occurrences(previewTiming(d, original), now, 5)
    const date = new Intl.DateTimeFormat("en-GB", { timeZone, weekday: "short", day: "numeric", month: "short", year: "numeric" })
    const time = new Intl.DateTimeFormat("en-GB", {
      timeZone, hour: "2-digit", minute: "2-digit", timeZoneName: "shortOffset",
      second: d.mode === "interval" ? "2-digit" : undefined,
      fractionalSecondDigits: times.some(at => at % 1e6) ? 3 : undefined,
    })
    return { slots: times.map(at => ({ at, date: date.format(at / 1000), time: time.format(at / 1000) })) }
  } catch (error) {
    return { error: (error as Error).message }
  }
}

function summary(type: Editable, d: Draft) {
  if (type === "completion") return d.source ? `${d.source} · ${events[d.completion]}` : "Choose a source pipeline"
  if (type === "webhook") return `${auth[d.authentication]} · ${d.override ? "Static input" : "Use JSON body"}`
  if (type === "git") {
    const lab = d.provider === "gitlab"
    const event = lab && d.event === "pull_request" ? "Merge request" : events[d.event]
    const refs = d.event === "tag" ? d.tags : d.branches
    return `${lab ? "GitLab" : "GitHub"} · ${event}${refs.trim() ? " → " + refs : ""} · ${d.repository.trim() || "any repository"}`
  }
  if (d.mode === "interval") return `Every ${d.every}`
  if (d.mode === "cron") return `${d.cron} · ${d.timezone}`
  const days = d.frequency === "weekly" ? weekdays[Number(d.weekday)] : label(d.frequency)
  return `${days} at ${d.time} · ${d.timezone}`
}

type Target = Pick<Pipeline, "project" | "pipeline" | "state" | "current">

function Configure(p: { view: View; original?: Trigger; pipelines: Target[]; type: Editable; change: () => void; back: string }) {
  const { original, pipelines, project } = untrack(() => ({ original: p.original, pipelines: p.pipelines, project: p.view.query.get("project") }))
  const initial = original || pipelines.find(t => t.project === project && t.state === "active")
    || pipelines.find(t => t.project === project) || pipelines.find(t => t.state === "active") || pipelines[0]
  const [d, write] = createStore(draft(key(initial), zone, original))
  const update = (patch: Partial<Draft>) => write(state => { Object.assign(state, patch) })
  const target = createMemo(() => pipelines.find(pipe => key(pipe) === d.target))
  const liveTarget = createMemo(() => p.view.catalog.pipelines.find(pipe => key(pipe) === d.target))
  const republished = () => !d.revision && target()?.current !== liveTarget()?.current
  const entries = createQuery(target, pipe => request<Revision[]>(api(pipe)))
  const revision = createMemo(() => entries.error || entries.loading ? undefined :
    entries.data?.find(r => r.digest === (d.revision || target()?.current)))
  const options = createMemo(() => {
    const pipe = target()
    return p.type === "completion" && pipe ? sources(p.view.catalog.pipelines, p.view.triggers, pipe, original?.id) : []
  })
  const invalid = createMemo(() => {
    const pipe = target()
    return d.name && pipe && nameError(d.name, pipe.project, p.view.triggers, original?.id)
  })
  const schedule = createMemo(() => p.type === "schedule" ? preview(d, p.view.now, original) : undefined)
  const stale = createMemo(() => {
    if (!original) return false
    const live = p.view.triggers.find(t => t.id === original.id)
    return !live || !editable(live) || live.version !== original.version
  })
  const useInput = () => p.type !== "webhook" || d.override
  const action = createAction()
  const blocked = () => action.busy() || stale() || !liveTarget() || !revision() || !!invalid() || !!schedule()?.error ||
    p.type === "completion" && !options().some(t => t.pipeline === d.source)

  function submit(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const rev = revision()
    if (blocked() || !rev) return
    const form = e.currentTarget
    void action.run(async () => {
      let input: unknown
      if (useInput()) {
        try { input = parseInput(new FormData(form), rev.metadata.inputs) }
        catch {
          form.querySelector("textarea")?.focus()
          throw new Error("Enter valid JSON for the pipeline input.")
        }
      }
      const path = location.hash
      try {
        const result = await post<Trigger>("/api/triggers", definition(p.type, d, input, original))
        if (location.hash === path) await p.view.saved(result)
        else await p.view.refresh()
      } catch (error) {
        // Keep the draft and its version fence. Cancel should return to
        // the winning definition, not an already stale set of controls.
        if ((error as Error).message.startsWith("HTTP 409:")) await p.view.refresh()
        throw error
      }
    })
  }

  return <form class="ae-form" onSubmit={submit}>
    <div class="sheet ae-fields">
      <h2><Show when={cards[p.type].icon} keyed>{Icon => <Icon />}</Show>{cards[p.type].title}
        <button type="button" class="link" onClick={p.change}>Change type</button>
      </h2>
      <label>Trigger name
        <input required name="name" maxlength={100} spellcheck={false} value={d.name} placeholder={
          { schedule: "weekday-build", git: "on-push", webhook: "publish-release", completion: "after-build" }[p.type]
        } aria-invalid={invalid() ? "true" : undefined} onInput={e => update({ name: e.currentTarget.value })} />
        <Show when={invalid()}><span class="ae-error" role="alert">{invalid()}</span></Show>
      </label>
      <div class="form-pair">
        <label>Target pipeline
          <select name="target" required disabled={!!p.view.pipe} value={d.target}
            onChange={e => update({ target: e.currentTarget.value, revision: "", source: "" })}>
            <For each={pipelines}>{item =>
              <option value={key(item)}>{key(item)}{item.state !== "active" ? ` · ${label(item.state)}` : ""}</option>
            }</For>
          </select>
          <Show when={!liveTarget()}><span class="ae-error" role="alert">Target unavailable. Choose another pipeline.</span></Show>
        </label>
        <Switch>
          <Match when={entries.error}>
            <div class="error" role="alert">{entries.error?.message} <button type="button" class="link" onClick={entries.refetch}>Retry</button></div>
          </Match>
          <Match when={entries.loading}><p role="status">Loading revisions…</p></Match>
          <Match when={entries.data}>{list =>
            <label>Pipeline revision
              <select name="revision" value={d.revision} onChange={e => update({ revision: e.currentTarget.value })}>
                <option value="">Follow current · {short(target()!.current)}</option>
                <For each={list()}>{rev => <option value={rev.digest}>Pin {short(rev.digest)} · {dateTime(rev.created)}</option>}</For>
              </select>
              <Show when={!revision()}><span class="ae-error" role="alert">Revision unavailable. Choose another revision.</span></Show>
              <Show when={republished()}>
                <span role="alert">A new revision was published. Saving will validate these inputs against the new current revision.</span>
              </Show>
            </label>
          }</Match>
        </Switch>
      </div>
      <div class="ae-rule">
        <Switch>
          <Match when={p.type === "schedule"}><ScheduleFields d={d} update={update} /></Match>
          <Match when={p.type === "completion"}><CompletionFields d={d} update={update} sources={options()} /></Match>
          <Match when={p.type === "git" || p.type === "webhook"}><HookFields d={d} update={update} git={p.type === "git"} /></Match>
        </Switch>
        <Show when={schedule()?.error}><span class="ae-error" role="alert">{schedule()?.error}</span></Show>
      </div>
      <div class="ae-rule">
        <h2><SlidersHorizontal />Pipeline input</h2>
        <Show when={p.type === "webhook"}>
          <label><input name="override" type="checkbox" checked={d.override} onChange={e => update({ override: e.currentTarget.checked })} />
            Use static input instead of the webhook body</label>
        </Show>
        <Show when={!useInput()}><p class="hint">The JSON request body becomes the pipeline input.</p></Show>
        <Show when={revision()} keyed>{rev =>
          <fieldset class="launch-fields" hidden={!useInput()} disabled={!useInput()}>
            <Parameters fields={rev.metadata.inputs} input={original && d.target === key(original) ? original.input : undefined} />
          </fieldset>
        }</Show>
      </div>
    </div>
    <section class="sheet ae-review">
      <h2><ListChecks />Summary</h2>
      <dl>
        <div><dt>When</dt><dd>{schedule()?.error ? "Check schedule" : summary(p.type, d)}</dd></div>
        <Show when={p.type === "schedule" && d.mode === "simple" && d.time}>
          <div><dt>Cron</dt><dd><code>{expression(d)}</code></dd></div>
        </Show>
        <div><dt>Run</dt><dd>{d.target}</dd></div>
        <div><dt>Revision</dt><dd title={d.revision || liveTarget()?.current}>
          {d.revision ? "Pinned · " + short(d.revision) : "Current · " + short(liveTarget()?.current || "")}
        </dd></div>
      </dl>
      <Show when={schedule()}>{result =>
        <div class="ae-rule ae-times" aria-live="polite">
          <h2><Clock3 />Next 5 runs</h2>
          <Show when={result().slots} fallback={<p class="hint">Check the schedule to preview upcoming times.</p>}>{slots =>
            <>
              <span class="hint">{d.paused ? "If resumed now · " : ""}{d.timezone}</span>
              <For each={slots()}>{slot =>
                <time datetime={new Date(slot.at / 1000).toISOString()}><span>{slot.date}</span><strong>{slot.time}</strong></time>
              }</For>
              <p class="hint">{d.mode === "interval" ? "Intervals measure elapsed time from activation, even across clock changes."
                : "At daylight saving changes, skipped minutes never run and repeated minutes run twice."}</p>
            </>
          }</Show>
        </div>
      }</Show>
      <div class="ae-rule">
        <Show when={p.type !== "schedule"}>
          <label><input type="checkbox" name="keepPayload" checked={d.keepPayload} onChange={e => update({ keepPayload: e.currentTarget.checked })} />
            Store event payloads for replay</label>
          <p class="hint">Retained events may include sensitive data. This only affects future deliveries.</p>
        </Show>
        <label><input type="checkbox" name="paused" checked={d.paused} onChange={e => update({ paused: e.currentTarget.checked })} />
          {original ? "Paused" : "Start paused"}</label>
        <Show when={d.paused}><p class="hint">No automatic launches until you resume. Paused time is never caught up.</p></Show>
      </div>
      <Show when={stale()}><p role="alert" class="ae-error">This trigger changed. <a class="link" href={p.back}>View the latest version</a></p></Show>
      <Show when={action.error()}><p class="error" role="alert">{action.error()}</p></Show>
      <div class="form-end">
        <a href={p.back}>Cancel</a>
        <button class="primary" type="submit" disabled={blocked()}>
          {action.busy() ? "Saving…" : original ? "Save changes" : "Create trigger"}
        </button>
      </div>
    </section>
  </form>
}

function EditorBody(p: { view: View; original?: Trigger }) {
  // Snapshot the targets, not the live store proxies. A catalog publication
  // should signal a change without swapping out the schema under a draft.
  const original = untrack(() => p.original)
  const pipelines = untrack(() => p.view.catalog.pipelines
    .filter(pipe => (!original || pipe.project === original.project) && (!p.view.pipe || key(pipe) === key(p.view.pipe)))
    .map(({ project, pipeline, current, state }) => ({ project, pipeline, current, state })))
  const back = () => p.view.href({ inspect: original ? "trigger:" + original.id : "" }, "triggers")
  const initial = original && editable(original) ? category(original) : undefined
  const [type, select] = createSignal<Editable | undefined>(initial === "subscription" ? undefined : initial)
  const [screen, show] = createSignal(!original ? "choices" : initial ? "form" : "guide")
  let heading!: HTMLHeadingElement
  function change(next?: Choice) {
    if (next && next !== "subscription") select(next)
    show(!next ? "choices" : next === "subscription" ? "guide" : "form")
    onSettled(() => { heading.focus() })
  }

  return <div class="ae-editor">
    <a class="eyebrow" href={back()}><ChevronLeft />{original?.name || "Triggers"}</a>
    <h1 tabindex={-1} ref={heading}>{original ? "Edit trigger" : "New trigger"}</h1>
    <Show when={screen() === "choices"}><Choices editing={!!original} choose={change} /></Show>
    <Show when={screen() === "guide"}>
      <Guide original={original} choose={() => change()} sources={p.view.href({ inspect: "" }, "sources")} />
    </Show>
    <div hidden={screen() !== "form"}>
      <Show when={pipelines.length} fallback={<p>No target pipelines are available. <a class="link" href="#@pipelines">View pipelines</a></p>}>
        <Show when={type()}>{choice =>
          <Configure view={p.view} original={original} pipelines={pipelines} type={choice()} back={back()} change={() => change()} />
        }</Show>
      </Show>
    </div>
  </div>
}

export function Editor(p: View) {
  // The shell keys by trigger ID. Capture the first loaded version once,
  // even when a later poll reconciles or removes the live definition.
  const id = untrack(() => p.query.get("trigger"))
  const original = createMemo<Trigger | undefined>(previous => {
    if (!id || previous) return previous
    const t = p.triggers.find(t => t.id === id && (!p.pipe || key(t) === key(p.pipe)))
    return t && structuredClone(snapshot(t))
  })
  return <Show when={!id || original()} fallback={
    <p role="alert">This trigger is no longer available. <a class="link" href={p.href({}, "triggers")}>View triggers</a></p>
  }>
    <EditorBody view={p} original={original()} />
  </Show>
}
