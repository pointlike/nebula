import { createSignal } from "solid-js"
import { request } from "../model"

// Keep the last snapshot mounted across refreshes. Neither a hidden tab nor a
// failed read may leave placement controls or shutdown clearance enabled.
export function createPoll<T>(url: () => string, busy: () => boolean, accept: (data: T) => void, failed?: () => void) {
  const [error, fail] = createSignal("")
  const [stale, markStale] = createSignal(true)
  let pending: AbortController | undefined
  let active = false

  function cancel() {
    pending?.abort()
    pending = undefined
  }
  async function refresh() {
    if (!active || pending || document.hidden) return
    const target = url()
    const c = pending = new AbortController()
    try {
      const data = await request<T>(target, { signal: AbortSignal.any([c.signal, AbortSignal.timeout(8000)]) })
      if (c.signal.aborted || target !== url()) return
      accept(data)
      fail("")
      markStale(false)
    } catch (e) {
      if (c.signal.aborted || target !== url()) return
      markStale(true)
      fail((e as Error).message)
      failed?.()
    } finally {
      if (pending === c) pending = undefined
    }
  }
  function watch(interval: number) {
    active = true
    fail("")
    markStale(true)
    const poll = () => { if (!busy()) void refresh() }
    const visibility = () => {
      if (document.hidden) {
        markStale(true)
        cancel()
      } else poll()
    }
    poll()
    const timer = setInterval(poll, interval)
    document.addEventListener("visibilitychange", visibility)
    return () => {
      active = false
      clearInterval(timer)
      document.removeEventListener("visibilitychange", visibility)
      cancel()
    }
  }
  return { watch, refresh, cancel, error, stale }
}
