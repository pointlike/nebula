import { createMemo, createSignal, createUniqueId, For, Match, Show, Switch } from "solid-js"
import { ArrowRight, ChevronDown, GitCommitHorizontal, Play, SlidersHorizontal } from "@lucide/solid"
import { api, canRun, href, key, launch, priorities, short, title, type Catalog, type Field, type Launch, type Pipeline, type Revision } from "./catalog"
import { dateTime, label, request, runHref, type Run } from "./model"
import { createQuery } from "./query"

export function RunActions(p: { run: Run; admin: boolean; pipe?: Pipeline }) {
  const [error, fail] = createSignal("")
  const [busy, setBusy] = createSignal(false)
  const options = createUniqueId()
  const recorded = () => short(p.run.revision!)
  async function repeat(latest: boolean) {
    if (busy()) return
    setBusy(true)
    fail("")
    try { await launch(p.run, { from: p.run.id, latest }) }
    catch (e) { fail((e as Error).message); setBusy(false) }
  }
  return <div class="run-actions">
    <div class="run-context">
      <a href={href(p.run)} title={key(p.run)}>{key(p.run)}</a>
      <a class="hash" title={`Run revision · ${p.run.revision}`} href={href(p.run) + "/revisions"}>
        <GitCommitHorizontal /> {recorded()}
      </a>
    </div>
    <Show when={p.pipe && canRun(p.pipe, p.admin) && p.pipe}>{pipe =>
      <Show when={p.admin} fallback={
        <a class="primary" href={`${href(p.run)}/run`} title={`Run current revision ${short(pipe().current)}`}><Play /> Run pipeline</a>
      }>
        <div class="run-split">
          <button class="primary" disabled={busy()} title={`Repeat ${recorded()} with the same inputs and settings`}
            onClick={() => repeat(false)}><Play /> {busy() ? "Starting…" : "Run again"}</button>
          <button class="primary run-toggle" popovertarget={options} disabled={busy()} aria-label="More run options" title="More run options"><ChevronDown /></button>
        </div>
        <div id={options} popover="auto" class="run-options">
          <p><strong>Run again</strong> repeats <code>{recorded()}</code> with the same inputs and execution settings.</p>
          <a href={`${href(p.run)}/run?from=${encodeURIComponent(p.run.id)}`}>
            <SlidersHorizontal /><span>Run with changes<span>Edit inputs or settings from <code>{recorded()}</code>.</span></span>
          </a>
          <button disabled={busy()} popovertarget={options} popovertargetaction="hide" onClick={() => repeat(true)}>
            <ArrowRight /><span>Run latest<span>Revalidate the same inputs on the current revision, <code>{short(pipe().current)}</code>.</span></span>
          </button>
        </div>
      </Show>
    }</Show>
    <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
  </div>
}

export function ExecutionDefaults(p: { entry: Revision; queues: string[]; queue?: string; priority?: string; settings?: Pipeline }) {
  return <div class="form-pair">
    <label>Queue
      <select name="queue">
        <option value="">Inherit ({p.settings?.queue || p.entry.metadata.queue || "default"})</option>
        <For each={p.queues}>{q => <option value={q} defaultSelected={q === p.queue}>{q}</option>}</For>
      </select>
    </label>
    <label>Priority
      <select name="priority">
        <option value="">Inherit ({label(p.settings?.priority || p.entry.metadata.priority || "normal")})</option>
        <For each={priorities}>{level => <option value={level} defaultSelected={level === p.priority}>{label(level)}</option>}</For>
      </select>
    </label>
  </div>
}

function Parameter(p: { name: string; field: Field; value: unknown }) {
  const initial = () => p.value ?? p.field.default
  const optional = () => p.field.optional || p.field.default !== undefined
  const name = "arg:" + p.name
  return <label>
    <span>{p.name} <Show when={p.field.optional}><small>Optional</small></Show></span>
    <Show when={p.field.description}><span class="hint">{p.field.description}</span></Show>
    <Switch fallback={<input name={name} type="text" defaultValue={String(initial() ?? "")} required={!optional()} />}>
      <Match when={p.field.type === "enum"}>
        <select name={name} required={!optional()}>
          <option value="">Choose a value</option>
          <For each={p.field.values}>{v => <option value={v} defaultSelected={v === initial()}>{v}</option>}</For>
        </select>
      </Match>
      <Match when={p.field.type === "number"}>
        <input type="number" step="any" name={name} min={p.field.min} max={p.field.max} defaultValue={String(initial() ?? "")} required={!optional()} />
      </Match>
      <Match when={p.field.type === "boolean"}>
        <Show when={p.field.optional && p.field.default === undefined} fallback={
          <input type="checkbox" name={name} defaultChecked={initial() === true} />
        }>
          <select name={name}>
            <option value="">Unset</option>
            <option value="true" defaultSelected={initial() === true}>True</option>
            <option value="false" defaultSelected={initial() === false}>False</option>
          </select>
        </Show>
      </Match>
    </Switch>
  </label>
}

export function Parameters(p: { fields?: Record<string, Field>; input?: unknown }) {
  const fieldValue = (name: string) => {
    const values = p.input as Record<string, unknown> | undefined
    return values && Object.hasOwn(values, name) ? values[name] : undefined
  }
  return <Show when={p.fields} fallback={<label>JSON input
    <textarea name="json" rows="6" spellcheck={false} required value={JSON.stringify(p.input ?? null, null, 2)} />
  </label>}>{inputs =>
    <For each={Object.entries(inputs())} fallback={<p>No parameters required.</p>}>{([name, field]) =>
      <Parameter name={name} field={field} value={fieldValue(name)} />
    }</For>
  }</Show>
}

export function parseInput(data: FormData, fields?: Record<string, Field>) {
  if (!fields) return JSON.parse(String(data.get("json")))
  const input: Record<string, unknown> = Object.create(null)
  for (const [name, field] of Object.entries(fields)) {
    const value = data.get("arg:" + name)
    if (value === "" && (field.optional || (field.type !== "string" && field.default !== undefined))) continue
    if (field.type === "boolean") input[name] = value === "on" || value === "true"
    else if (field.type === "number") input[name] = Number(value)
    else input[name] = value
  }
  return input
}

export function LaunchForm(p: {
  pipe: Pipeline; catalog: Catalog; admin: boolean; revisions: Revision[]; current: string; query: URLSearchParams
}) {
  const [error, fail] = createSignal("")
  const [busy, setBusy] = createSignal(false)
  const [selected, select] = createSignal<string>()
  const from = () => p.admin ? p.query.get("from") || undefined : undefined
  const parameters = createQuery(() => {
    const run = from()
    return run && `${api(p.pipe)}/parameters?run=${encodeURIComponent(run)}`
  }, url => request<Launch>(url))
  const previous = () => from() && !parameters.error ? parameters.data : undefined
  const digest = () => selected() || previous()?.revision || p.query.get("revision") || p.current
  const revision = createMemo(() => p.revisions.find(r => r.digest === digest()))
  const current = () => digest() === p.pipe.current
  const defaults = () => previous()?.revision === digest() ? previous() : undefined
  const currentURL = () => `${href(p.pipe)}/run?revision=${p.pipe.current}`
  async function submit(e: SubmitEvent & {currentTarget: HTMLFormElement}) {
    e.preventDefault()
    if (busy() || !revision() || (!p.admin && !current())) return
    fail("")
    setBusy(true)
    try {
      const data = new FormData(e.currentTarget)
      const params: Launch = { revision: digest(), input: parseInput(data, revision()!.metadata.inputs) }
      if (p.admin) {
        params.queue = String(data.get("queue"))
        params.priority = String(data.get("priority"))
        params.jobs = Number(data.get("jobs"))
        params.timeoutMs = Math.round(Number(data.get("timeout")) * 1000)
        params.previews = data.has("previews")
      }
      await launch(p.pipe, params)
    } catch (e) { fail((e as Error).message); setBusy(false) }
  }
  return <div class="form-shell launch-form">
    <h1>{from() ? "Run with changes" : "Run pipeline"}</h1>
    <p><strong>{revision()?.metadata.title || revision()?.metadata.name || title(p.pipe)}</strong>
      <Show when={from()} fallback={revision()?.metadata.description && " · " + revision()?.metadata.description}>{id =>
        <> · Copy of <a class="link" href={runHref(id())}>{id()}</a></>
      }</Show>
    </p>
    <Switch>
      <Match when={parameters.error}>
        <div class="error" role="alert">{parameters.error?.message} <button onClick={parameters.refetch}>Retry</button></div>
      </Match>
      <Match when={from() && !previous()}><p role="status">Loading recorded inputs…</p></Match>
      <Match when={!p.admin && digest() !== p.current}>
        <p role="status">Only the current revision can be launched. <a href={currentURL()}>Use {short(p.pipe.current)}</a></p>
      </Match>
      <Match when={!revision()}>
        <p role="alert" class="error">Revision unavailable. <a href={currentURL()}>Use the current revision</a></p>
      </Match>
      <Match when={revision()}>
        <Show when={!current() && p.current !== p.pipe.current}>
          <p role="status">The current revision changed. This form still uses <code>{short(digest())}</code>. <a href={currentURL()}>Use {short(p.pipe.current)}</a></p>
        </Show>
        <form class="sheet" onSubmit={submit}>
          <label>Pipeline revision
            <select disabled={!p.admin} value={digest()} onChange={e => { select(e.currentTarget.value); fail("") }}>
              <For each={p.revisions.filter(r => p.admin || r.digest === p.current)}>{r =>
                <option value={r.digest}>{short(r.digest)} · {r.digest === p.pipe.current ? "Current" : "Pinned"} · {new Date(r.created / 1000).toLocaleDateString()}</option>
              }</For>
            </select>
          </label>
          <Show when={revision()} keyed>{rev => <>
            <div class="revision-info">
              <code>{rev.entry}</code> · {label(rev.source)} · {dateTime(rev.created)}
              <Show when={previous() && !defaults()}><p>This revision uses its own defaults. Switch back to {short(previous()!.revision)} for the recorded inputs.</p></Show>
            </div>
            <h3>Parameters</h3>
            <div class="launch-fields">
              <Parameters fields={rev.metadata.inputs} input={defaults()?.input} />
            </div>
            <h3>Execution</h3>
            <Show when={p.admin} fallback={<p>{p.pipe.queue || rev.metadata.queue || "default"} · {label(p.pipe.priority || rev.metadata.priority || "normal")} priority</p>}>
              <ExecutionDefaults entry={rev} settings={p.pipe} queues={p.catalog.queues} queue={defaults()?.queue} priority={defaults()?.priority} />
              <details>
                <summary>Advanced options</summary>
                <div class="form-pair">
                  <label>Timeout (seconds)<input name="timeout" type="number" min="0.001" max={p.catalog.timeoutMs / 1000} step="0.001"
                    defaultValue={Math.min(defaults()?.timeoutMs || Infinity, p.catalog.timeoutMs) / 1000} /></label>
                  <label>Parallel steps<input name="jobs" type="number" min="1" step="1" placeholder="Automatic" defaultValue={defaults()?.jobs || ""} /></label>
                </div>
                <label class="inline"><input name="previews" type="checkbox" defaultChecked={defaults()?.previews} /> Store small input and output previews</label>
              </details>
            </Show>
            <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
            <div class="form-end">
              <span class="hash" title={digest()}><GitCommitHorizontal /> {short(digest())}</span>
              <a href={href(p.pipe)}>Cancel</a>
              <button type="submit" class="primary" disabled={busy() || (!p.admin && !current())}><Play /> {busy() ? "Starting…" : "Run pipeline"}</button>
            </div>
          </>}</Show>
        </form>
      </Match>
    </Switch>
  </div>
}
