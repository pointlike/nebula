import { createEffect, createMemo, createSignal, createStore, merge, reconcile, Show } from "solid-js"
import type { Run } from "./model"

export type Cursor = { startedAt: number; id: string }
export type Feed = {
  runs: Run[]; next?: Cursor; selected?: Run
  database: string; coordinator?: boolean; catalog?: number; runner?: boolean
  ready: boolean; connected: boolean
}

export function watchRuns(params: () => URLSearchParams | undefined, checkSession?: () => void) {
  const [data, setData] = createStore<Feed>({ runs: [], database: "", ready: false, connected: false })
  const current = createMemo(() => {
    const query = params()
    query?.set("delta", "1")
    return query
  })
  const [received, setReceived] = createSignal<URLSearchParams>()
  createEffect(current, query => {
    if (!query) return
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
        setData(d => {
          for (const run of event.updates || []) {
            const row = d.runs.find(r => r.id === run.id)
            if (row) reconcile(run)(row)
          }
          if (event.selected) d.selected = event.selected
        })
      } else {
        setData(reconcile({ ...event, ready: true, connected: true }))
        setReceived(query)
      }
    }
    feed.onerror = () => {
      setData(d => { d.connected = false })
      // EventSource does not expose a failed handshake's HTTP status.
      if (feed.readyState === EventSource.CLOSED) checkSession?.()
    }
    return () => feed.close()
  })
  // Never page with the previous cursor while a new window is in flight.
  return merge(data, {
    get connected() { return received() === current() && data.connected },
    get next() { return received() === current() ? data.next : undefined },
  })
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

// The first unfiltered page is already live in the shell. Only subscribe to
// another window while the finder is open on a filter or an older page.
export function createRunSearch(feed: Feed, query: () => string) {
  const [search, setSearch] = createSignal("")
  const [status, setStatus] = createSignal("")
  const pager = createPager()
  createEffect(() => [query(), search()] as const, ([value, previous]) => {
    if (value === previous) return
    const timer = setTimeout(() => { pager.reset(); setSearch(value) }, 200)
    return () => clearTimeout(timer)
  })
  const filtered = () => !!(search() || status() || !pager.atStart())
  const page = watchRuns(() => {
    if (!filtered()) return
    const q = pager.params()
    if (search()) q.set("q", search())
    if (status()) q.set("status", status())
    return q
  })
  const loading = () => query() !== search() || (filtered() ? !page.connected : !feed.ready)
  return {
    pager, status, loading,
    filter(value: string) { pager.reset(); setStatus(value) },
    get runs() { return loading() ? [] : filtered() ? page.runs : feed.runs },
    get next() { return loading() ? undefined : filtered() ? page.next : feed.next },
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
