import { createSignal, Show, type JSX } from "solid-js"
import { Tabs } from "@ark-ui/solid/tabs"
import { ArrowRight, History, Pause, Pencil, Play, Trash2 } from "lucide-solid"
import { key, post } from "./catalog"
import { label } from "./model"
import { createAction, editable, endpoint, link, type Source, type Trigger } from "./trigger"
import "./triggers.css"

export function Badge(p: { status: string }) {
  return <span class="state badge" data-outcome={p.status}>{label(p.status)}</span>
}

export function State(p: { item: Trigger | Source; issue: string }) {
  return <Badge status={p.item.paused ? "Paused" : p.issue ? "Needs attention" : "Active"} />
}

export function Controls(p: { item: Trigger | Source; base?: string; refresh: () => Promise<void> }) {
  const action = createAction()
  function change(operation: "pause" | "resume" | "delete") {
    const t = p.item
    if (operation === "delete" && (!editable(t) || !confirm(`Delete trigger ${t.name} for ${key(t)}? This cannot be undone.`))) return
    void action.run(async () => {
      try {
        await post(endpoint(t, operation), { version: t.version })
        if (operation === "delete" && p.base && location.hash === link(p.base, t.id)) location.replace(p.base)
      } finally { await p.refresh() }
    })
  }
  return <div class="trigger-controls">
    <button disabled={action.busy()} onClick={() => change(p.item.paused ? "resume" : "pause")}>
      <Show when={p.item.paused} fallback={<><Pause /> Pause</>}><Play /> Resume</Show>
    </button>
    <Show when={editable(p.item) && p.base}>{base => <>
      <a href={link(base(), p.item.id) + "&edit"}><Pencil /> Edit</a>
      <button class="remove" disabled={action.busy()} onClick={() => change("delete")}><Trash2 /> Delete</button>
    </>}</Show>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
  </div>
}

export function EventPanels(p: { configuration: JSX.Element; history: JSX.Element; test: JSX.Element }) {
  return <Tabs.Root class="sheet trigger-panels" defaultValue="configuration" lazyMount>
    <Tabs.List>
      <Tabs.Trigger value="configuration">Configuration</Tabs.Trigger>
      <Tabs.Trigger value="history"><History /> History</Tabs.Trigger>
      <Tabs.Trigger value="test">Dry run</Tabs.Trigger>
    </Tabs.List>
    <Tabs.Content value="configuration">{p.configuration}</Tabs.Content>
    <Tabs.Content value="history">
      <Tabs.Context>{tabs => <Show when={tabs().value === "history"}>{p.history}</Show>}</Tabs.Context>
    </Tabs.Content>
    <Tabs.Content value="test">{p.test}</Tabs.Content>
  </Tabs.Root>
}

export function RunLink(p: { run?: string }) {
  return <Show when={p.run}>{run => <a class="link" href={`#${encodeURIComponent(run())}`}>Run {run()} <ArrowRight /></a>}</Show>
}

export function TestForm<T extends object>(p: {
  url: string; hint: string; jsonLabel?: string; example: unknown; extraFields?: JSX.Element
  payload?: (value: unknown, data: FormData) => unknown; children: (result: T) => JSX.Element
}) {
  const action = createAction()
  const [result, setResult] = createSignal<T>()
  const initial = JSON.stringify(p.example, null, 2)
  function test(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const data = new FormData(e.currentTarget)
    void action.run(async () => {
      setResult(undefined)
      const value = data.has("payload") ? JSON.parse(String(data.get("payload"))) : {}
      const payload = p.payload ? p.payload(value, data) : value
      const response = await post<T>(p.url, { payload })
      setResult(() => response)
    })
  }
  return <form class="trigger-test" onSubmit={test} onInput={() => setResult(undefined)}>
    <p>{p.hint}</p>
    <Show when={p.jsonLabel}>
      <fieldset disabled={action.busy()}>
        {p.extraFields}
        <label>{p.jsonLabel} (JSON)
          <textarea name="payload" required rows="10" spellcheck={false} value={initial} />
        </label>
      </fieldset>
    </Show>
    <button type="submit" class="primary" disabled={action.busy()}>{action.busy() ? "Testing…" : "Run test"}</button>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <Show when={result()} keyed>{value => <div role="status">{p.children(value)}</div>}</Show>
  </form>
}
