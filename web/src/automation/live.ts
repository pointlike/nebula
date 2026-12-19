import { createEffect, createMemo, createSignal, createStore, reconcile } from "solid-js"
import { createPoll } from "../cluster/poll"

// Poll only the mounted view. A failed refresh keeps its last good data; a
// changed URL must never show the prior selection's records or payload.
export function live<T>(url: () => string | false, revision?: () => number, accept?: (value: T) => void) {
  const key = createMemo(url)
  const [data, setData] = createSignal<T>()
  const poll = createPoll<T>(() => key() || "", () => false, value => {
    accept?.(value)
    setData(() => value)
  })
  createEffect(key, path => {
    setData(undefined)
    if (path) return poll.watch(15_000)
  })
  async function refresh() {
    // Don't let a read started before a mutation overwrite its result.
    poll.cancel()
    await poll.refresh()
  }
  if (revision) createEffect(revision, (_, previous) => { if (previous !== undefined) void refresh() })
  return { data, error: () => key() ? poll.error() : "", loading: () => !!key() && !data() && !poll.error(), refresh }
}

// Keep definition objects stable by id when a refresh updates nextAt or
// backlog. This also preserves keyboard focus and the selected inspector.
export function definitions<T extends { id: string }>(url: string) {
  const [items, update] = createStore<T[]>([])
  const list = live<T[]>(() => url, undefined, rows => update(reconcile(rows || [])))
  return { ...list, items }
}
