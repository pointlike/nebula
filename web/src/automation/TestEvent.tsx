import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js"
import { ArrowRight, Braces, ChevronDown, ChevronLeft, Clock3, FileJson, FlaskConical, History, ListChecks } from "@lucide/solid"
import { key, post, short } from "../catalog"
import { Badge } from "../cluster/ui"
import { request } from "../model"
import { createQuery } from "../query"
import { endpoint, kinds, scheduled, type SignalRoute, type TestResult, type Trigger } from "../trigger"
import { choices, example, fixture, headerNames, testBody, type History as HistoryRows } from "./fixtures"
import { stamp } from "./Inventory"
import type { Item, Trace, View } from "./types"
import "./testing.css"

type Preview = {
  status: TestResult["status"]; error?: string; event?: { type: string; data: unknown }
  signal?: SignalRoute; results: (TestResult & { triggerId: string; name: string })[]
}
type Target = { trigger: Trigger; revision?: string; version?: number }
const pretty = (value: unknown) => JSON.stringify(value, null, 2)
function outputJSON(value: unknown) {
  const json = pretty(value)
  return json.length < 80 ? json.replace(/\n */g, " ") : json
}

const outcomes = {
  matched: { label: "Matched", tone: "green", reason: "The pipeline input is valid for a new run." },
  filtered: { label: "Filtered", tone: "neutral", reason: "The event did not match the trigger filters." },
  invalid: { label: "Invalid", tone: "red", reason: "The event or resulting pipeline input was invalid." },
} as const

function Results(p: View & { item: Item; preview: Preview; targets: Map<string, Target> }) {
  const { event, signal, results, error, status } = p.preview
  const total = results.length + Number(!!signal)
  const matched = results.filter(r => r.status === "matched").length + Number(!!signal)
  return <>
    <header>
      <h2><ListChecks /> Test results</h2>
      <Show when={total} fallback={<Badge tone={outcomes[status].tone}>{outcomes[status].label}</Badge>}>
        <span class="hint" role="status">{matched} of {total} matched</span>
      </Show>
    </header>
    <Show when={error}><div class="error" role="alert">{error}</div></Show>
    <Show when={event} keyed>{e =>
      <details open>
        <summary>Normalized event <code>{e.type}</code></summary>
        <pre>{outputJSON(e.data)}</pre>
      </details>
    }</Show>
    <Show when={!total && !error}>
      <p>{event ? "No subscriptions or signal routes matched this event." : "The source decoder ignored this request."}</p>
    </Show>
    <Show when={signal} keyed>{route => {
      const target = `${p.item.project}/${route.pipeline}`
      // The coordinator validates the signal envelope before returning a route.
      const address = event!.data as { runId: string; key: string; data: unknown }
      return <article>
        <div class="dry-line">
          <h3>Signal · {route.name} <ArrowRight /><a class="link" href={p.inspect("pipeline", target)}>{target}</a></h3>
          <Badge tone="green">Matched</Badge>
        </div>
        <p>Would send <code>{route.signal}</code> to existing run <code>{address.runId}</code> with key <code>{address.key}</code>.</p>
        <div class="dry-line hint"><strong>Signal data</strong></div>
        <pre>{outputJSON(address.data)}</pre>
        <p class="hint">The target run is checked only on delivery.</p>
      </article>
    }}</Show>
    <For each={results}>{r => {
      const target = p.targets.get(r.triggerId)
      const t = target?.trigger
      const outcome = outcomes[r.status]
      return <article>
        <div class="dry-line">
          <h3>
            <a class="link" href={p.inspect("trigger", r.triggerId)}>{r.name}</a>
            <Show when={t} keyed>{trigger => <>
              <ArrowRight /><a class="link" href={p.inspect("pipeline", key(trigger))}>{key(trigger)}</a>
            </>}</Show>
          </h3>
          <Badge tone={outcome.tone}>{outcome.label}</Badge>
        </div>
        <p>{r.error || outcome.reason}</p>
        <Show when={t?.paused && !("pipeline" in p.item)}><p class="dry-pause">Paused · New events skip this subscription.</p></Show>
        <Show when={r.input !== undefined}>
          <div class="dry-line hint">
            <strong>Pipeline input</strong>
            <Show when={target?.revision}>{revision => <span>
              {t?.revision ? "Pinned" : "Current"} <code title={revision()}>{short(revision())}</code>
            </span>}</Show>
          </div>
          <pre>{outputJSON(r.input)}</pre>
        </Show>
      </article>
    }}</For>
  </>
}

function Playground(p: View & { item: Item }) {
  // The shell keys the editor by item and load ID, independently of the inspector.
  const item = p.item
  const trigger = "pipeline" in item
  const timer = trigger && scheduled(item.kind) ? item : undefined
  const load = timer ? "" : p.query.get("load") || ""
  const upstream = createMemo(() => item.kind === "subscription" ?
    p.sources.find(s => s.project === item.project && s.name === item.stream) : undefined)
  // Read only the chosen payload, independently of the recent history window.
  const lifetime = new AbortController()
  const history = createQuery(() => !timer && endpoint(item, trigger ? "deliveries" : "events"),
    async path => choices(await request<HistoryRows>(path, { signal: lifetime.signal })))
  const retained = () => history.error ? [] : history.data || []
  const selection = createQuery(() => load || false, async id => {
    const path = `/api/automation/${trigger ? "deliveries" : "events"}/${encodeURIComponent(id)}`
    return fixture(item, id, await request<Trace>(path, { signal: lifetime.signal }))
  })
  const sample = { label: "", payload: example(item, p.triggers) }
  const initial = createMemo(() => {
    if (load && (selection.error || selection.loading)) return
    const saved = selection.data
    return { ...(saved || sample), fromHistory: !!saved }
  })
  const [pending, setPending] = createSignal<AbortController>()
  const [tested, test] = createSignal<Preview>()
  const [error, fail] = createSignal<{ message: string; invalid?: boolean }>()
  let form!: HTMLFormElement, editor!: HTMLTextAreaElement, output!: HTMLElement

  onCleanup(() => { lifetime.abort(); pending()?.abort() })

  function clear() {
    pending()?.abort()
    setPending()
    test()
    fail()
  }
  const targets = createMemo(() => {
    const pipelines = new Map(p.catalog.pipelines.map(pipe => [key(pipe), pipe]))
    const list = trigger ? [item] : p.triggers.filter(t => t.project === item.project && t.stream === item.name)
    return new Map(list.map(t => {
      const pipe = pipelines.get(key(t))
      return [t.id, { trigger: t, revision: t.revision || pipe?.current, version: pipe?.version }]
    }))
  })
  // An operator may update the definition or its target while a test is in flight.
  const version = createMemo(() => [item.version, ...Array.from(targets().values(),
    t => `${t.trigger.id}:${t.trigger.version}:${t.revision}:${t.version}`)].join("|"))
  createEffect(version, clear)
  createEffect(tested, result => {
    if (result && output.getBoundingClientRect().top > window.innerHeight * .6) output.scrollIntoView()
  })

  function select(id = "") {
    if (id !== load) location.hash = p.test(item, id)
    else {
      clear()
      form.reset()
    }
  }

  async function check(format = false) {
    const seed = initial()
    if (!seed || pending()) return
    let payload: unknown = {}
    try {
      if (!timer) {
        const text = editor.value
        if (!text.trim()) throw Error("Enter JSON or load an example.")
        if (new TextEncoder().encode(text).length > 1024 * 1024) throw Error("Use a JSON payload of at most 1 MiB.")
        payload = JSON.parse(text)
        if (format) { editor.value = pretty(payload); fail(); return }
      }
    } catch (e) {
      test()
      fail({ invalid: true, message: e instanceof SyntaxError ? `Invalid JSON: ${e.message}` : (e as Error).message })
      return
    }
    clear()
    const controller = new AbortController()
    setPending(controller)
    try {
      const body = testBody(item, payload, seed.fromHistory, new FormData(form))
      const result = await post<TestResult | Preview>(endpoint(item, "test"), body, controller.signal)
      if (controller.signal.aborted) return
      if ("results" in result) test(result)
      else {
        const event = timer || result.status === "invalid" ? undefined :
          { type: "", data: item.kind === "webhook" ? { body: payload } : payload }
        test({ status: result.status, event, results: [{ ...result, triggerId: item.id, name: item.name }] })
      }
    } catch (e) {
      if (!controller.signal.aborted) fail({ message: (e as Error).message })
    } finally { if (!controller.signal.aborted) setPending() }
  }

  return <>
    <div class="catalog-title">
      <div class="dry-line"><h1>{timer ? "Test schedule" : "Test event"}</h1>
        <small>{trigger ? kinds[item.kind] : "Source"} · v{item.version}</small>
      </div>
    </div>
    <p>Dry run on the coordinator. No events are recorded, runs started or signals sent.</p>
    <Show when={item.paused || upstream()?.paused}>
      <p class="dry-pause">Paused · This test still checks the saved configuration.</p>
    </Show>
    <Show when={p.issue(item)}>{issue => <p class="dry-pause">{issue()}</p>}</Show>
    <div class="dry-split">
      <form ref={form} class="sheet dry-editor" onInput={clear} onSubmit={e => { e.preventDefault(); void check() }}>
        <Show when={timer} keyed fallback={<>
          <header>
            <h2><Braces /> Event payload</h2>
            <div class="dry-line">
              <button type="button" class="launch-link" onClick={() => select()}><FileJson /> Example</button>
              <Show when={retained().length}>
                <label class="launch-link"><History /> Load event <ChevronDown />
                  <select aria-label="Load retained event" onChange={e => {
                    const id = e.currentTarget.value
                    e.currentTarget.value = ""
                    select(id)
                  }}>
                    <option value="" disabled selected>Retained events</option>
                    <For each={retained()}>{r => <option value={r.id}>{r.label} · {stamp(r.at)}</option>}</For>
                  </select>
                </label>
              </Show>
            </div>
          </header>
          <Show when={history.error}><div role="alert" class="error">
            Could not load history. {history.error?.message} <button type="button" class="link" onClick={history.refetch}>Retry</button>
          </div></Show>
          <Show when={initial()} keyed fallback={<Show when={selection.error} fallback={<p role="status">Loading retained payload…</p>}>
            <div role="alert" class="error">Could not load payload. {selection.error?.message}
              {" "}<button type="button" class="link" onClick={selection.refetch}>Retry</button>
            </div>
          </Show>}>{seed => <>
            <p class="hint">
              <Show when={seed.fromHistory} fallback={load && "Payload unavailable. Showing the example. "}>
                From <a class="link" href={p.inspect(trigger ? "delivery" : "event", load)}>{seed.label}</a> · Testing the current definition.{" "}
              </Show>
              {!trigger && seed.fromHistory ? "Only the normalized event was retained. This test skips the source decoder." :
                item.kind === "webhook" ? "Enter the webhook request body as JSON. Authentication is skipped." :
                item.kind === "external" ? "Enter the incoming type and data as JSON. Authentication is skipped." :
                item.kind === "subscription" ? "Enter the normalized type and data as JSON." : "Enter a normalized JSON event."}
            </p>
            <Show when={!seed.fromHistory && !trigger && item.kind === "webhook" && item} keyed>{s => <>
              <Show when={s.eventHeader}><label>Event ({s.eventHeader})<input name="event" required autocomplete="off" /></label></Show>
              <For each={headerNames(s)}>{h => <label>{h} (optional)<input name={`header:${h}`} autocomplete="off" /></label>}</For>
            </>}</Show>
            <textarea ref={editor} aria-label="Event payload (JSON)" aria-invalid={error()?.invalid ? "true" : "false"}
              spellcheck={false} rows={12} defaultValue={pretty(seed.payload)}
              onKeyDown={e => {
                if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); form.requestSubmit() }
              }} />
          </>}</Show>
        </>}>{t => <>
          <h2><Clock3 /> Scheduled occurrence</h2>
          <pre>{t.cron ? `${t.cron} · ${t.timezone || "UTC"}` : `Every ${t.every}`}</pre>
          <p>Each occurrence uses the saved input or pipeline defaults. No event payload is needed.</p>
        </>}</Show>
        <Show when={error()}><div role="alert" class="error">{error()?.message}</div></Show>
        <footer>
          <Show when={!timer && initial()}><button type="button" class="link" disabled={!!pending()} onClick={() => check(true)}><Braces /> Prettify</button></Show>
          <Show when={tested()}><span class="hint" role="status">Test complete</span></Show>
          <button type="submit" class="primary" disabled={!initial() || !!pending()} title="Ctrl or ⌘ + Enter">
            <FlaskConical /> {pending() ? "Testing…" : "Run test"}
          </button>
        </footer>
      </form>
      <section ref={output} class="dry-output sheet" aria-label="Test results">
        <Show when={tested()} keyed fallback={<>
          <h2><ListChecks /> Test results</h2>
          <p role="status">{pending() ? "Testing…" : error()?.invalid ? "Fix the JSON to test this event." : "Run the test to preview the outcome."}</p>
        </>}>{preview => <Results {...p} preview={preview} targets={targets()} />}</Show>
      </section>
    </div>
  </>
}

export function TestEvent(p: View) {
  const source = p.query.has("source")
  const id = p.query.get(source ? "source" : "trigger")
  const item = createMemo(() => source ? p.sources.find(s => s.id === id) :
    p.triggers.find(t => t.id === id && (!p.pipe || key(t) === key(p.pipe))))
  return <div class="dry-run">
    <a class="eyebrow" href={source ? p.href({ detail: item()?.id || "" }, "sources") :
      p.href({ inspect: item() ? `trigger:${id}` : "" }, "triggers")}>
      <ChevronLeft /> {source ? "Sources" : "Triggers"}<Show when={item()}>{i => <> / {i().project}/{i().name}</>}</Show>
    </a>
    <Show when={item()?.kind} keyed fallback={<h1>{source ? "Source" : "Trigger"} not found</h1>}>
      {_ => <Playground {...p} item={item()!} />}
    </Show>
  </div>
}
