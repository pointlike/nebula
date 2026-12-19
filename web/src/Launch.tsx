import { createMemo, createSignal, flush, For, Match, Show, Switch } from "solid-js"
import { ChevronDown, ChevronLeft, GitCommitHorizontal, Play, SlidersHorizontal } from "@lucide/solid"
import { api, canRun, href, key, launch, priorities, short, title, type Catalog, type Field, type Launch, type Pipeline, type Revision } from "./catalog"
import { age, dateTime, label, request, runHref } from "./model"
import { createQuery } from "./query"
import { PipelineForecast } from "./PipelineForecast"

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

function execution(data: FormData) {
  return {
    queue: String(data.get("queue") || ""),
    priority: String(data.get("priority") || ""),
    jobs: Number(data.get("jobs")),
    timeoutMs: Math.round(Number(data.get("timeout")) * 1000),
    previews: data.has("previews"),
  }
}

function ExecutionOptions(p: { pipe: Pipeline; catalog: Catalog; admin: boolean; entry: Revision; defaults?: Launch }) {
  let details!: HTMLDetailsElement
  const reveal = () => { details.open = true }
  const timeout = () => Math.min(p.defaults?.timeoutMs || Infinity, p.catalog.timeoutMs)
  const [overrideMs, setOverrideMs] = createSignal<number>()
  const [values, update] = createSignal<ReturnType<typeof execution>>()
  const summary = createMemo(() => {
    const overrides = values()
    const options = overrides ?? p.defaults
    const queue = options?.queue && p.catalog.queues.includes(options.queue)
      ? options.queue : p.pipe.queue || p.entry.metadata.queue || "default"
    const priority = options?.priority || p.pipe.priority || p.entry.metadata.priority || "normal"
    const items = [`Queue: ${queue}`, `Priority: ${label(priority)}`]
    if (options?.jobs) items.push(`${options.jobs} parallel ${options.jobs === 1 ? "step" : "steps"}`)
    const timeoutMs = overrides ? overrides.timeoutMs || p.catalog.timeoutMs : timeout()
    items.push(`${timeoutMs / 1000}s timeout`)
    if (options?.previews) items.push("Store previews")
    return items.join(" · ")
  })
  return <>
    <PipelineForecast pipe={p.pipe} revision={p.entry.digest}
      timeoutMs={overrideMs() ?? timeout()} />
    <Show when={p.admin} fallback={
      <div class="execution-summary">
        <h2><SlidersHorizontal />Execution</h2>
        <p class="hint">{summary()}</p>
      </div>
    }>
      <details ref={details} onToggle={() => {
        if (!details.open) update(execution(new FormData(details.closest("form")!)))
      }}>
        <summary>
          <SlidersHorizontal />Execution options<ChevronDown />
          <span class="hint">{summary()}</span>
        </summary>
        <ExecutionDefaults entry={p.entry} settings={p.pipe} queues={p.catalog.queues} queue={p.defaults?.queue} priority={p.defaults?.priority} />
        <div class="form-pair">
          <label>Parallel steps
            <input name="jobs" type="number" min="1" step="1" placeholder="Automatic" defaultValue={p.defaults?.jobs || ""} onInvalid={reveal} />
          </label>
          <label>Timeout (seconds)
            <input name="timeout" type="number" min="0.001" max={p.catalog.timeoutMs / 1000} step="0.001"
              onInput={e => setOverrideMs(e.currentTarget.valueAsNumber * 1000 || p.catalog.timeoutMs)}
              defaultValue={timeout() / 1000} placeholder="Default" onInvalid={reveal} />
          </label>
        </div>
        <label class="inline"><input name="previews" type="checkbox" defaultChecked={p.defaults?.previews} /><span>Store small input and output previews</span></label>
      </details>
    </Show>
  </>
}

export function LaunchForm(p: {
  pipe: Pipeline; catalog: Catalog; admin: boolean; revisions: Revision[]; current: string; query: URLSearchParams; now: number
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
  const name = () => revision()?.metadata.title || revision()?.metadata.name || title(p.pipe)
  const revisionTitle = (r: Revision) => `${r.digest} · ${r.entry} · ${label(r.source)} · ${dateTime(r.created)}`
  const current = () => digest() === p.pipe.current
  const defaults = () => previous()?.revision === digest() ? previous() : undefined
  const history = () => href(p.pipe) + "/revisions"
  const back = () => p.query.get("revision") ? history() : href(p.pipe)
  const currentURL = () => `${href(p.pipe)}/run?revision=${p.pipe.current}`
  const allowed = () => canRun(p.pipe, p.admin) && (p.admin || current())
  async function submit(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const rev = revision()
    if (busy() || !rev || !allowed()) return
    const data = new FormData(e.currentTarget)
    let input: unknown
    try { input = parseInput(data, rev.metadata.inputs) }
    catch {
      fail("Enter valid JSON for the pipeline input.")
      e.currentTarget.querySelector("textarea")?.focus()
      return
    }
    fail("")
    setBusy(true)
    flush() // Guard even a second submit in the same event.
    try {
      const params: Launch = { revision: rev.digest, input, ...p.admin && execution(data) }
      await launch(p.pipe, params)
    } catch (e) { fail((e as Error).message); setBusy(false) }
  }
  return <div class="form-shell launch-form">
    <div class="pipeline-path"><a href={back()}><ChevronLeft />{key(p.pipe)}</a></div>
    <h1>{from() ? "Run with changes" : "Run pipeline"}</h1>
    <p>
      <Show when={from()} fallback={revision()?.metadata.description || name()}>{id =>
        <>{name()} · Copy of <a class="link" href={runHref(id())}>{id()}</a></>
      }</Show>
    </p>
    <Switch>
      <Match when={!canRun(p.pipe, p.admin)}><p role="status">Launching is unavailable for this pipeline.</p></Match>
      <Match when={parameters.error}>
        <div class="error" role="alert">{parameters.error?.message} <button onClick={parameters.refetch}>Retry</button></div>
      </Match>
      <Match when={from() && !previous()}><p role="status">Loading recorded inputs…</p></Match>
      <Match when={!p.admin && digest() !== p.current && !current()}>
        <p role="status">Only the current revision can be launched. <a href={currentURL()}>Use {short(p.pipe.current)}</a></p>
      </Match>
      <Match when={!revision()}>
        <div role="alert" class="error">Revision unavailable. <Show when={!current()} fallback={<a href={history()}>View revision history</a>}>
          <a href={currentURL()}>Use the current revision</a>
        </Show></div>
      </Match>
      <Match when={revision()}>{entry => <>
        <Show when={!current() && p.current !== p.pipe.current}>
          <p role="status">The current revision changed. This form still uses <code>{short(digest())}</code>. <a href={currentURL()}>Use {short(p.pipe.current)}</a></p>
        </Show>
        <form class="sheet" onSubmit={submit} onInput={() => fail("")}>
          <div class="pinned-revision">
            <div><h2 id="pin-label"><GitCommitHorizontal />Pipeline revision</h2><a class="link" href={history()}>History</a></div>
            <Show when={p.admin && p.revisions.length > 1} fallback={
              <code title={revisionTitle(entry())}>{short(digest())} · {current() ? "Current" : "Pinned"}</code>
            }>
              <select name="revision" aria-labelledby="pin-label" disabled={busy()} value={digest()}
                title={revisionTitle(entry())}
                onChange={e => { select(e.currentTarget.value); fail("") }}>
                <For each={p.revisions}>{r =>
                  <option value={r.digest}>{short(r.digest)} · {r.digest === p.pipe.current ? "Current" : "Pinned"} · {age(p.now - r.created)} ago</option>
                }</For>
              </select>
            </Show>
            <Show when={previous() && !defaults()}><p>This revision uses its own defaults. Switch back to {short(previous()!.revision)} for the recorded inputs.</p></Show>
          </div>
          <Show when={entry()} keyed>{rev => <>
            <div class="run-parameters">
              <h2>Parameters</h2>
              <div class="launch-fields">
                <Parameters fields={rev.metadata.inputs} input={defaults()?.input} />
              </div>
            </div>
            <ExecutionOptions pipe={p.pipe} entry={rev} catalog={p.catalog} admin={p.admin} defaults={defaults()} />
          </>}</Show>
          <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
          <div class="form-end">
            <a href={back()}>Cancel</a>
            <button type="submit" class="primary" disabled={busy() || !allowed()}><Play />{busy() ? "Starting…" : "Run pipeline"}</button>
          </div>
        </form>
      </>}</Match>
    </Switch>
  </div>
}
