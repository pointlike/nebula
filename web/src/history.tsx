import { createEffect, createMemo, createSignal, createStore, merge, reconcile, Show } from "solid-js"
import type { Run } from "./model"
import { filterRuns } from "./navRoutes"

export type Cursor = { startedAt: number; id: string }
export type Feed = {
  runs: Run[]; next?: Cursor; selected?: Run
  database: string; coordinator?: boolean; catalog?: number; runner?: boolean
  ready: boolean; connected: boolean; failed?: boolean; retry?: () => void
}

export function watchRuns(params: () => URLSearchParams | undefined, checkSession?: () => void) {
  const [data, setData] = createStore<Feed>({ runs: [], database: "", ready: false, connected: false })
  const [attempt, retry] = createSignal(0)
  const current = createMemo(() => {
    attempt()
    const query = params()
    query?.set("delta", "1")
    return query
  })
  const [received, setReceived] = createSignal<URLSearchParams>()
  const [failed, setFailed] = createSignal<URLSearchParams>()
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
        setFailed(undefined)
      }
    }
    feed.onerror = () => {
      setData(d => { d.connected = false })
      setFailed(query)
      // EventSource does not expose a failed handshake's HTTP status.
      if (feed.readyState === EventSource.CLOSED) checkSession?.()
    }
    return () => feed.close()
  })
  // Never page with the previous cursor while a new window is in flight.
  return merge(data, {
    get connected() { return received() === current() && data.connected },
    get failed() { return !!failed() && failed() === current() },
    retry() { retry(n => n + 1) },
    get next() { return received() === current() ? data.next : undefined },
  })
}

// Keep cursors, not all previously visited rows. Reopening a window always
// requests a fresh snapshot, including runs that changed while off screen.
export function createPager(resetWhen?: () => void, restore?: () => Cursor[] | undefined) {
  const [stack, set] = createSignal<Cursor[]>(() => { resetWhen?.(); return restore?.() ?? [] })
  return {
    stack,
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

export function createRunSearch(feed: Feed, query: () => string) {
  const [search, setSearch] = createSignal("")
  const [phase, setPhase] = createSignal("")
  // Reset synchronously so a new filter never opens a stream with an old cursor.
  const pager = createPager(() => { phase(); search() })
  createEffect(() => [query(), search()] as const, ([value, previous]) => {
    if (value === previous) return
    const timer = setTimeout(() => setSearch(value), 200)
    return () => clearTimeout(timer)
  })
  const pending = createMemo(() => query() !== search())
  const params = createMemo(() => {
    const q = pager.params()
    filterRuns(q, undefined, phase())
    if (search()) q.set("q", search())
    return q
  })
  return merge(createRunPage(feed, params, pending), { pager, phase, filter: setPhase })
}

// The first unfiltered page is already live in the shell. Only subscribe to
// another window for a filter or an older page.
export function createRunPage(feed: Feed, params: () => URLSearchParams, pending: () => boolean) {
  const filtered = () => params().size > 0
  const page = watchRuns(() => {
    if (!pending() && filtered()) return new URLSearchParams(params())
  })
  const source = () => filtered() ? page : feed
  const loading = () => pending() || (filtered() ? !page.connected : !feed.ready)
  return {
    loading, source,
    get runs() { return loading() ? [] : source().runs },
    get next() { return loading() ? undefined : source().next },
  }
}

export function Pager(p: { pager: ReturnType<typeof createPager>; next?: Cursor; onPage?: () => void }) {
  return <Show when={p.next || !p.pager.atStart()}>
    <div class="history-pager">
      <button disabled={p.pager.atStart()} onClick={() => { p.pager.previous(); p.onPage?.() }}>Newer</button>
      <button disabled={!p.next} onClick={() => { if (p.next) p.pager.more(p.next); p.onPage?.() }}>Older</button>
    </div>
  </Show>
}
