import { createEffect, createMemo, createSignal, Show } from "solid-js"
import { RefreshCw } from "@lucide/solid"
import { request } from "../model"

// Keep the pickers available while a report loads or fails. Retain the last
// good result only for a refresh of the very same URL, never across runs.
export function createRunRequest<T>(source: () => string, delay = 0) {
  type Result = { url: string; data?: T; loading: boolean; error?: string }
  const url = createMemo(source)
  const [stamp, setStamp] = createSignal(0)
  const [result, setResult] = createSignal<Result>()
  const current = createMemo(() => result()?.url === url() ? result() : undefined)
  const data = createMemo(() => current()?.data)
  createEffect(() => [url(), stamp()] as const, ([key]) => {
    if (!key) {
      setResult(undefined)
      return
    }
    const controller = new AbortController()
    const { signal } = controller
    setResult(prev => ({ url: key, loading: true, data: prev?.url === key ? prev.data : undefined }))
    async function load() {
      try {
        const data = await request<T>(key, { signal })
        if (!signal.aborted) setResult({ url: key, data, loading: false })
      } catch (e) {
        if (!signal.aborted) setResult(prev => ({ ...prev, url: key, loading: false, error: (e as Error).message }))
      }
    }
    const timer = delay ? setTimeout(load, delay) : undefined
    if (!delay) void load()
    return () => { clearTimeout(timer); controller.abort() }
  })
  return {
    get data() { return data() },
    get loading() { return !!url() && (current()?.loading ?? true) },
    get error() { return current()?.error },
    refresh() { setStamp(n => n + 1) },
  }
}

type Request = ReturnType<typeof createRunRequest>
export function RequestStatus(p: { request: Request; loading: string }) {
  return <>
    <Show when={p.request.loading && !p.request.data}><p role="status">{p.loading}</p></Show>
    <Show when={p.request.error}>{error =>
      <div role="alert" class="error">
        {error()} {p.request.data ? "Showing the previous result. " : ""}
        <button class="link" onClick={p.request.refresh}>Retry</button>
      </div>
    }</Show>
  </>
}

export function Refresh(p: { request: Request; also?: () => void }) {
  return <button class="launch-link icon" title="Refresh data" aria-label="Refresh data"
    disabled={p.request.loading} onClick={() => { p.request.refresh(); p.also?.() }}>
    <RefreshCw class={p.request.loading ? "spin" : ""} />
  </button>
}

export function createPrevious(id: () => string) {
  return createRunRequest<{ id?: string }>(() => id() && `/api/insights/previous?${new URLSearchParams({ id: id() })}`)
}
