import { createMemo, For, Match, Show, Switch } from "solid-js"
import { RefreshCw, SlidersHorizontal } from "@lucide/solid"
import { key, short, type Launch, type Pipeline } from "./catalog"
import { label, request } from "./model"
import { createQuery } from "./query"
import "./launchConfiguration.css"

type Setting<T> = { requested: T; effective: T; source: string; constraints?: string[] }
type Configuration = {
  run?: string; revision?: string; version: number; blocked?: string
  queue: Setting<string>; priority: Setting<string>; jobs: Setting<number>
  timeoutMs: Setting<number>; identity: Setting<string>
}

export function previewURL(pipeline: string, revision: string, overrides?: Partial<Launch>) {
  const q = new URLSearchParams({ pipeline, revision })
  // Only execution selectors belong in this GET, never launch inputs.
  for (const name of ["queue", "priority", "jobs", "timeoutMs"] as const) {
    const value = overrides?.[name]
    if (value) q.set(name, String(value))
  }
  return "/api/admin/config?" + q
}

export function createConfiguration(source: () => string | false, pipeline?: () => Pipeline) {
  // The catalog stream refreshes on project and system edits even when
  // the selected revision and preview URL stay the same.
  const target = createMemo(() => {
    const url = source()
    return url ? { url, pipeline: pipeline?.() } : false
  })
  const query = createQuery(target, async key => ({ key, config: await request<Configuration>(key.url) }))
  const current = createMemo(() => {
    if (!query.error && query.data?.key === target()) return query.data?.config
  })
  return { query, current }
}

function row<T>(name: string, setting: Setting<T>, format: (value: T) => string = String) {
  return { name, ...setting, requested: format(setting.requested), effective: format(setting.effective) }
}

function time(ms: number) {
  if (ms < 1000) return `${ms}ms`
  if (ms % 60_000 === 0) return `${ms / 60_000}m`
  return `${ms / 1000}s`
}

export function ConfigurationTable(p: { data: ReturnType<typeof createConfiguration>; recorded?: boolean }) {
  const config = () => p.data.current()
  const query = p.data.query
  const rows = createMemo(() => {
    const c = config()
    if (!c) return []
    return [
      row("Queue", c.queue),
      row("Priority", c.priority, label),
      row("Parallel steps", c.jobs),
      row("Timeout", c.timeoutMs, time),
      row("Run as", c.identity),
    ] as const
  })
  return <section class="launch-config">
    <div class="lc-heading">
      <SlidersHorizontal />
      <strong>{p.recorded ? "Recorded launch configuration" : "Effective configuration"}</strong>
      <Show when={config()}>{c =>
        <span>Config v{c().version}<Show when={c().revision}>{rev => <> · <code title={rev()}>{short(rev())}</code></>}</Show></span>
      }</Show>
      <Show when={!p.recorded}>
        <button type="button" class="link" disabled={query.loading} onClick={query.refetch} aria-label="Refresh configuration"><RefreshCw /></button>
      </Show>
    </div>
    <Switch>
      <Match when={query.error}>{error =>
        <Show when={!p.recorded || !error().message.startsWith("HTTP 404:")} fallback={<p>No configuration was recorded for this run.</p>}>
          <div class="error" role="alert">{error().message} <button type="button" class="link" onClick={query.refetch}>Retry</button></div>
        </Show>
      }</Match>
      <Match when={config()}>{c => <>
        <p>{p.recorded ? "Values at admission, before any live adjustments." : "Preview for a new run with your identity."}</p>
        <Show when={c().blocked}>{reason => <div class="error" role="alert">Launch blocked: {reason()}</div>}</Show>
        <table>
          <thead><tr><th>Setting</th><th>Requested</th><th>Effective</th><th>Source and constraints</th></tr></thead>
          <tbody>
            <For each={rows()}>{setting =>
              <tr>
                <th scope="row">{setting.name}</th>
                <td>{setting.requested}</td>
                <td><strong class={setting.effective !== setting.requested ? "lc-adjusted" : undefined}>{setting.effective}</strong></td>
                <td>{label(setting.source)}
                  <For each={setting.constraints}>{constraint => <small>{constraint}</small>}</For>
                </td>
              </tr>
            }</For>
          </tbody>
        </table>
      </>}</Match>
      <Match when={query.loading}><p role="status">Loading configuration…</p></Match>
    </Switch>
  </section>
}

export function RunConfiguration(p: { id: string }) {
  const data = createConfiguration(() => "/api/admin/config?run=" + encodeURIComponent(p.id))
  return <ConfigurationTable data={data} recorded />
}

export function PipelineConfiguration(p: { pipe: Pipeline }) {
  const data = createConfiguration(() => previewURL(key(p.pipe), p.pipe.current), () => p.pipe)
  return <div class="sheet form-shell lc-preview"><ConfigurationTable data={data} /></div>
}
