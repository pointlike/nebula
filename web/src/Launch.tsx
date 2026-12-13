import { createEffect, createSignal, For, Match, Show, Switch } from "solid-js"
import { ArrowRight, Play, RotateCcw, SlidersHorizontal } from "@lucide/solid"
import { api, canRun, href, key, launch, priorities, short, title, type Catalog, type Field, type Launch, type Pipeline, type Revision } from "./catalog"
import { dateTime, label, request, type Run } from "./model"

export function RunActions(p: { run: Run; admin: boolean; pipe?: Pipeline }) {
  const [error, fail] = createSignal("")
  const [busy, setBusy] = createSignal(false)
  async function repeat(latest: boolean) {
    if (busy()) return
    setBusy(true)
    try { await launch(p.run, { from: p.run.id, latest }) }
    catch (e) { fail((e as Error).message); setBusy(false) }
  }
  return <>
    <div class="run-actions">
      <a href={href(p.run)}>{key(p.run)}</a><code title={p.run.revision}>{short(p.run.revision!)}</code>
      <Show when={p.pipe && canRun(p.pipe, p.admin)}>
        <Show when={p.admin} fallback={<a href={`${href(p.run)}/run`}><Play /> Run pipeline</a>}>
          <button disabled={busy()} onClick={() => repeat(false)}><RotateCcw /> Run again</button>
          <a href={`${href(p.run)}/run?from=${encodeURIComponent(p.run.id)}`}><SlidersHorizontal /> Run with changes</a>
          <button disabled={busy()} onClick={() => repeat(true)}>Run latest <ArrowRight /></button>
        </Show>
      </Show>
    </div>
    <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
  </>
}

export function ExecutionDefaults(p: { entry: Revision; queues: string[]; queue?: string; priority?: string; settings?: Pipeline }) {
  return <div class="form-pair">
    <label>Queue
      <select name="queue" value={p.queue || ""}>
        <option value="">Inherit ({p.settings?.queue || p.entry.metadata.queue || "default"})</option>
        <For each={p.queues}>{q => <option value={q}>{q}</option>}</For>
      </select>
    </label>
    <label>Priority
      <select name="priority" value={p.priority || ""}>
        <option value="">Inherit ({label(p.settings?.priority || p.entry.metadata.priority || "normal")})</option>
        <For each={priorities}>{level => <option value={level}>{label(level)}</option>}</For>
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
    <Switch fallback={<input name={name} type="text" value={String(initial() ?? "")} required={!optional()} />}>
      <Match when={p.field.type === "enum"}>
        <select name={name} value={String(initial() ?? "")} required={!optional()}>
          <option value="">Choose a value</option>
          <For each={p.field.values}>{v => <option value={v}>{v}</option>}</For>
        </select>
      </Match>
      <Match when={p.field.type === "number"}>
        <input type="number" step="any" name={name} min={p.field.min} max={p.field.max} value={String(initial() ?? "")} required={!optional()} />
      </Match>
      <Match when={p.field.type === "boolean"}>
        <Show when={p.field.optional && p.field.default === undefined} fallback={
          <input type="checkbox" name={name} checked={initial() === true} />
        }>
          <select name={name} value={String(initial() ?? "")}><option value="">Unset</option><option value="true">True</option><option value="false">False</option></select>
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
  const [previous, setPrevious] = createSignal<Launch>()
  const [selected, select] = createSignal<string>()
  const digest = () => selected() || p.query.get("revision") || p.current
  const from = () => p.admin && p.query.get("from")
  const revision = () => p.revisions.find(r => r.digest === digest())
  const stale = () => digest() !== p.pipe.current && !p.revisions.some(r => r.digest === p.pipe.current)
  const defaults = () => previous()?.revision === digest() ? previous() : undefined
  createEffect(() => {
    const run = from()
    return run && `${api(p.pipe)}/parameters?run=${encodeURIComponent(run)}`
  }, url => {
    if (!url) return
    request<Launch>(url).then(params => {
      select(params.revision)
      setPrevious(params)
    }).catch(e => fail(e.message))
  })
  async function submit(e: SubmitEvent & {currentTarget: HTMLFormElement}) {
    e.preventDefault()
    if (busy()) return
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
  return <div class="form-shell">
    <div class="eyebrow"><a href={href(p.pipe)}>{key(p.pipe)}</a></div>
    <h1>Run {revision()?.metadata.title || revision()?.metadata.name || title(p.pipe)}</h1>
    <p>{from() ? `New run using parameters from ${from()}` : revision()?.metadata.description}</p>
    <Show when={stale()}><p role="status">A new revision was published. This form still uses {short(digest())}. <a href={href(p.pipe)}>View current revision</a></p></Show>
    <Show when={error()}><div role="alert" class="error">{error()}</div></Show>
    <Show when={!from() || previous()}>
      <form class="sheet" onSubmit={submit}>
        <label>Pipeline revision
          <select disabled={!p.admin} value={digest()} onChange={e => {select(e.currentTarget.value); fail("")}}>
            <For each={p.revisions.filter(r => p.admin || r.digest === p.pipe.current)}>{r =>
              <option value={r.digest}>{short(r.digest)} {r.digest === p.pipe.current ? "· Current" : ""} · {dateTime(r.created)}</option>
            }</For>
          </select>
        </label>
        <Show when={revision()} keyed fallback={<p>Revision unavailable.</p>}>{rev => <>
          <h3>Parameters</h3>
          <Parameters fields={rev.metadata.inputs} input={defaults()?.input} />
          <h3>Execution</h3>
          <Show when={p.admin} fallback={<p>{p.pipe.queue || rev.metadata.queue || "default"} · {label(p.pipe.priority || rev.metadata.priority || "normal")} priority</p>}>
            <ExecutionDefaults entry={rev} settings={p.pipe} queues={p.catalog.queues} queue={defaults()?.queue} priority={defaults()?.priority} />
            <details>
              <summary>Advanced options</summary>
              <div class="form-pair">
                <label>Timeout (seconds)<input name="timeout" type="number" min="0.001" max={p.catalog.timeoutMs / 1000} step="0.001"
                  value={Math.min(defaults()?.timeoutMs || Infinity, p.catalog.timeoutMs) / 1000} /></label>
                <label>Parallel steps<input name="jobs" type="number" min="1" step="1" placeholder="Automatic" value={defaults()?.jobs || ""} /></label>
              </div>
              <label class="inline"><input name="previews" type="checkbox" checked={defaults()?.previews} /> Store small input and output previews</label>
            </details>
          </Show>
          <div class="form-end"><a href={href(p.pipe)}>Cancel</a>
            <button type="submit" class="primary" disabled={busy() || (!p.admin && digest() !== p.pipe.current)}><Play /> {busy() ? "Starting…" : "Run pipeline"}</button>
          </div>
        </>}</Show>
      </form>
    </Show>
  </div>
}
