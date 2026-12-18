import { createEffect, createSignal, For, onCleanup, Show, createStore, reconcile } from "solid-js"
import { ChevronRight, CornerLeftUp, GitFork, Link2, RefreshCw } from "@lucide/solid"
import { label, request, runHref, Status, type RunState } from "./model"

type RunRef = { id: string; name?: string; status?: string; phase?: RunState["phase"]; invocation?: number; hasChildren?: boolean }
type Page = {
  parent?: RunRef
  children?: RunRef[] | null
  total?: number
  completed?: number
  related?: (RunRef & { kind: string })[] | null
  next?: number
}

// Keep one window of direct children. The cursor is an invocation ID, not
// a child index, and the server's progress counts cover all windows.
export function createLineage(id: string) {
  const [page, setPage] = createStore<Page>({})
  let cursors: number[] = []
  const [index, setIndex] = createSignal(0)
  const [loading, setLoading] = createSignal(false)
  const [error, setError] = createSignal(false)
  let pending: AbortController | undefined
  onCleanup(() => pending?.abort())
  async function load(stack: number[]) {
    pending?.abort()
    const controller = pending = new AbortController()
    const params = new URLSearchParams({ id })
    if (stack.length) params.set("after", String(stack.at(-1)))
    setLoading(true)
    try {
      const result = await request<Page>(`/api/lineage?${params}`, { signal: controller.signal })
      if (controller.signal.aborted) return
      setPage(reconcile(result ?? {}))
      setError(false)
    } catch {
      if (!controller.signal.aborted) {
        setPage(reconcile({}))
        setError(true)
      }
    } finally {
      if (!controller.signal.aborted) {
        cursors = stack
        setIndex(stack.length)
        setLoading(false)
      }
    }
  }
  const parent = () => page.parent?.id ? page.parent : undefined
  const total = () => page.total ?? page.children?.length ?? 0
  const owned = () => !!parent() || total() > 0
  const visible = () => owned() || !!page.related?.length
  const refresh = () => load(cursors)
  function clear() {
    pending?.abort()
    cursors = []
    setIndex(0)
    setLoading(false)
    setError(false)
    setPage(reconcile({}))
  }

  // Child completions need not advance the parent's journal. Poll only while
  // there is outstanding work and never overlap an in-flight page request.
  createEffect(() => total() > (page.completed ?? 0), watching => {
    if (!watching) return
    const timer = setInterval(() => { if (!document.hidden && !loading()) void refresh() }, 3000)
    return () => clearInterval(timer)
  })
  return {
    page, parent, total, visible, refresh, clear, loading, error,
    relatedOnly: () => !owned() && !!page.related?.length,
    index,
    previous: () => load(cursors.slice(0, -1)),
    next: () => page.next && load([...cursors, page.next]),
  }
}

function RunLink(p: { run: RunRef; parent?: boolean }) {
  return <a class="lineage-link" href={runHref(p.run.id, p.parent ? p.run.invocation : undefined)} title={p.run.id}>
    <div>
      <Show when={p.run.name && p.run.name !== p.run.id}><strong>{p.run.name}</strong></Show>
      <code>{p.run.id}</code>
    </div>
    <Show when={p.run.hasChildren}><GitFork aria-label="Has child runs" /></Show>
    <Show when={p.run.phase ?? p.run.status}>{phase => <Status value={phase()} badge />}</Show>
    <ChevronRight />
  </a>
}

export function Lineage(p: { data: ReturnType<typeof createLineage>; inspect: (id: number) => void }) {
  const { page, total, index, loading } = p.data
  const paged = () => !!page.next || index() > 0
  return <div class="lineage scroll">
    <button class="icon" title="Refresh lineage" aria-label="Refresh lineage" disabled={loading()} onClick={p.data.refresh}>
      <RefreshCw class={loading() ? "spin" : ""} />
    </button>
    <Show when={p.data.error()}><p role="status">Lineage unavailable. <button class="link" onClick={p.data.refresh}>Retry</button></p></Show>
    <Show when={!p.data.visible() && !p.data.error()}><p>{loading() ? "Loading runs…" : "No linked runs available."}</p></Show>
    <Show when={p.data.parent()}>{parent => <>
      <h2><CornerLeftUp />Parent run</h2>
      <div class="lineage-row">
        <Show when={parent().invocation}>{n => <small>#{n()}</small>}</Show>
        <RunLink run={parent()} parent />
      </div>
    </>}</Show>
    <Show when={total() || paged()}>
      <h2><GitFork />Child runs
        <Show when={total()}>
          <progress aria-label="Completed child runs" value={page.completed ?? 0} max={total()} />
          <span>{page.completed ?? 0} / {total()} complete</span>
        </Show>
      </h2>
      <Show when={paged()}>
        <div class="history-pager">
          <button disabled={loading() || !index()} onClick={p.data.previous}>Previous</button>
          <span>Page {index() + 1}</span>
          <button disabled={loading() || !page.next} onClick={p.data.next}>Next</button>
        </div>
      </Show>
      <For each={page.children} fallback={<p>No children on this page.</p>}>{child =>
        <Show when={child?.id}>
          <div class="lineage-row">
            <Show when={child.invocation}>{n =>
              <button class="link" title={`Inspect invocation #${n()}`} onClick={() => p.inspect(n())}>#{n()}</button>
            }</Show>
            <RunLink run={child} />
          </div>
        </Show>
      }</For>
    </Show>
    <Show when={page.related?.length}>
      <h2><Link2 />Related runs</h2>
      <p>Trigger and artifact links are separate from run ownership.</p>
      <For each={page.related}>{run =>
        <Show when={run?.id}>
          <div class="lineage-row">
            <small>{run.kind ? label(run.kind.replace(/[-_]/g, " ")) : "Related"}</small>
            <RunLink run={run} />
          </div>
        </Show>
      }</For>
    </Show>
  </div>
}
