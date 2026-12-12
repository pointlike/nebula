import { batch, createEffect, createSignal, onCleanup, Show } from "solid-js"
import { createStore, reconcile } from "solid-js/store"
import type { Run } from "./model"

export type Cursor = { startedAt: number; id: string }
type Feed = {
  runs: Run[]; next?: Cursor; selected?: Run
  database: string; coordinator?: boolean; catalog?: number; runner?: boolean
  ready: boolean; connected: boolean
}

export function watchRuns(params: () => URLSearchParams | undefined, checkSession?: () => void) {
  const [data, setData] = createStore<Feed>({ runs: [], database: "", ready: false, connected: false })
  createEffect(() => {
    const query = params()
    if (!query) return
    // Drop the previous cursor while the new window is in flight.
    setData({ next: undefined, connected: false })
    query.set("delta", "1")
    const feed = new EventSource(`/api/events?${query}`)
    // A policy change ends the old stream even if the run version is unchanged.
    let opened = false
    feed.onopen = () => {
      if (opened) checkSession?.()
      opened = true
    }
    feed.onmessage = e => {
      const event: Feed | { updates: Run[] | null; selected?: Run } = JSON.parse(e.data)
      if ("updates" in event) {
        batch(() => {
          for (const run of event.updates || []) setData("runs", x => x.id === run.id, reconcile(run))
          if (event.selected) setData("selected", reconcile(event.selected))
        })
      } else {
        setData(reconcile({ ...event, ready: true, connected: true }))
      }
    }
    feed.onerror = () => {
      setData("connected", false)
      // EventSource does not expose a failed handshake's HTTP status.
      if (feed.readyState === EventSource.CLOSED) checkSession?.()
    }
    onCleanup(() => feed.close())
  })
  return data
}

// Keep cursors, not all previously visited rows. Reopening a window always
// requests a fresh snapshot, including runs that changed while off screen.
export function createPager() {
  const [stack, set] = createSignal<Cursor[]>([])
  return {
    atStart: () => !stack().length,
    previous: () => set(prev => prev.slice(0, -1)),
    more: (cursor: Cursor) => set(prev => [...prev, { ...cursor }]),
    reset: () => set([]),
    params: () => {
      const cursor = stack().at(-1)
      return new URLSearchParams(cursor && { before: String(cursor.startedAt), beforeID: cursor.id })
    },
  }
}

export function Pager(p: { pager: ReturnType<typeof createPager>; next?: Cursor }) {
  return <Show when={p.next || !p.pager.atStart()}>
    <div class="history-pager">
      <button disabled={p.pager.atStart()} onClick={p.pager.previous}>Newer</button>
      <button disabled={!p.next} onClick={() => p.next && p.pager.more(p.next)}>Older</button>
    </div>
  </Show>
}
