import { createMemo, createSignal, For, onSettled, Show } from "solid-js"
import { Download, FileBox, Search } from "@lucide/solid"
import { Artifact, CopyButton, Detail, request, size, Step } from "./model"
import { createQuery } from "./query"
import { inspectStep } from "./InspectorLayout"

export function artifacts(nodes: Step[], run: Pick<Detail, "values">) {
  return nodes.flatMap(node => {
    const ref = run.values?.[node.id]?.output as Artifact | undefined
    return node.kind === "step" && ref?.kind === "tree" && typeof ref.digest === "string" && typeof ref.size === "number" ? [{ node, ref }] : []
  })
}

type Previews = ReturnType<typeof artifacts>
type Origin = { inspect?: (id: number) => void; selected?: number }

function ArtifactRow(p: Origin & { item: Artifact; nodes?: Step[]; runID?: string }) {
  return <article data-current={p.nodes?.some(n => n.id === p.selected)}>
    <span class="step-icon"><FileBox /></span>
    <div class="artifact-ref">
      <div>
        <For each={p.nodes} fallback={<strong>Output tree</strong>}>{node =>
          <Show when={p.inspect && node.id !== p.selected} fallback={<strong>{node.name} · #{node.id}</strong>}>
            <button class="link" title={`Inspect step #${node.id}`} onClick={() => inspectStep(node.id, p.inspect!)}>{node.name} · #{node.id}</button>
          </Show>
        }</For>
        <small>{p.runID ? "Tree" : "Tree preview"} · {size(p.item.size)}</small>
      </div>
      <code>{p.item.digest}</code>
    </div>
    <CopyButton what="digest" value={p.item.digest} />
    <Show when={p.runID} fallback={
      <a class="link" download="tree-preview.json" href={`data:application/json;charset=utf-8,${encodeURIComponent(JSON.stringify(p.item, null, 2))}`}>
        <Download />Preview JSON
      </a>
    }>{id =>
      <a class="link" download="" href={`/api/run-artifact?${new URLSearchParams({ id: id(), digest: p.item.digest })}`}>
        <Download />Download tar
      </a>
    }</Show>
  </article>
}

function matches(query: string, item: Artifact, steps?: Step[]) {
  return !query || item.digest.toLowerCase().includes(query) || steps?.some(n => `#${n.id} ${n.name}`.toLowerCase().includes(query))
}

export function Artifacts(p: Origin & { items: Previews }) {
  const [query, setQuery] = createSignal("")
  const visible = createMemo(() => p.items.filter(({ node, ref }) => matches(query(), ref, [node])))
  return <div class="scroll artifacts">
    <Show when={p.items.length > 1}>
      <label class="search"><Search /><input type="search" placeholder="Find by step or digest" aria-label="Search artifacts"
        onInput={e => setQuery(e.currentTarget.value.trim().toLowerCase())} /></label>
    </Show>
    <For each={visible()} fallback={<p class="missing">{p.items.length ? "No matching previews." : "No artifact previews. Use --previews when recording a build."}</p>}>
      {({ node, ref }) => <ArtifactRow nodes={[node]} item={ref} inspect={p.inspect} selected={p.selected} />}
    </For>
  </div>
}

// A preview can identify a step, never authorize a download. Multiple steps
// may share a digest. The coordinator index alone supplies the download rows.
export function RunArtifacts(p: Origin & { id: string; previews: Previews }) {
  const [cursors, setCursors] = createSignal<string[]>([])
  const [query, setQuery] = createSignal("")
  const origins = createMemo(() => {
    const result = new Map<string, Step[]>()
    for (const { node, ref } of p.previews) {
      if (!result.has(ref.digest)) result.set(ref.digest, [])
      result.get(ref.digest)!.push(node)
    }
    return result
  })
  const controller = new AbortController()
  onSettled(() => () => controller.abort())
  const items = createQuery(cursors, stack => {
    const params = new URLSearchParams({ id: p.id })
    if (stack.length) params.set("after", stack.at(-1)!)
    return request<Artifact[]>(`/api/run-artifact?${params}`, { signal: controller.signal })
  })
  const loaded = () => !items.loading && !items.error ? items.data : undefined
  const visible = createMemo(() => {
    const rows = loaded()?.filter(item => matches(query(), item, origins().get(item.digest)))
    if (p.selected && rows) {
      const current = rows.findIndex(item => origins().get(item.digest)?.some(n => n.id === p.selected))
      if (current > 0) rows.unshift(...rows.splice(current, 1))
    }
    return rows
  })
  return <div class="scroll artifacts">
    <div class="history-pager">
      <span>Run exports · Page {cursors().length + 1}</span>
      <label class="search"><Search /><input type="search" placeholder="Find on this page" aria-label="Search artifact page"
        onInput={e => setQuery(e.currentTarget.value.trim().toLowerCase())} /></label>
      <button disabled={items.loading || !cursors().length} onClick={() => setCursors(stack => stack.slice(0, -1))}>Previous</button>
      <button disabled={items.loading} onClick={() => items.refetch()}>Refresh</button>
      <button disabled={loaded()?.length !== 100} onClick={() => setCursors(stack => [...stack, loaded()!.at(-1)!.digest])}>Next</button>
    </div>
    <Show when={items.error}><div class="error" role="alert">{items.error?.message}</div></Show>
    <Show when={items.loading}><p class="missing" role="status">Loading artifacts…</p></Show>
    <Show when={!items.error && !items.loading}>
      <For each={visible()} fallback={<p class="missing">{loaded()?.length ? "No matches on this page." : cursors().length ? "No more artifacts." : "No artifacts available."}</p>}>
        {item => <ArtifactRow item={item} nodes={origins().get(item.digest)} inspect={p.inspect} selected={p.selected} runID={p.id} />}
      </For>
    </Show>
  </div>
}
