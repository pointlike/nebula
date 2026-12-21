import { createEffect, createMemo, onCleanup } from "solid-js"
import { request } from "./model"
import { createQuery } from "./query"

// Refresh on meaningful SSE transitions, coalescing bursts. The slower
// fallback also catches changes outside the current window.
export function liveQuery<T>(source: () => string | undefined, changes: () => string, interval: number, minDelay = 500) {
  const url = createMemo(source)
  let controller: AbortController | undefined
  onCleanup(() => controller?.abort())
  let dirty = false, refreshed = 0
  const query = createQuery(url, async path => {
    controller?.abort()
    controller = new AbortController()
    dirty = false
    refreshed = Date.now()
    return { path, data: await request<T>(path, { signal: controller.signal }) }
  })
  createEffect(changes, (_, previous) => { if (previous !== undefined) dirty = true })
  createEffect(url, path => {
    if (!path) {
      controller?.abort()
      return
    }
    const refresh = () => {
      if (!document.hidden && !query.loading && Date.now() - refreshed >= (dirty ? minDelay : interval)) void query.refetch()
    }
    const timer = setInterval(refresh, 500)
    document.addEventListener("visibilitychange", refresh)
    return () => { clearInterval(timer); document.removeEventListener("visibilitychange", refresh) }
  })
  return {
    result: () => !query.error && query.data && query.data.path === url() ? query.data.data : undefined,
    latest: () => !query.error ? query.data : undefined,
    failed: () => !!query.error,
    retry: () => void query.refetch(),
  }
}
