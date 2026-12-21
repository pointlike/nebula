import { createMemo, createSignal, For, Show } from "solid-js"
import { ChevronDown, ChevronLeft, ChevronRight, ListFilter as FilterIcon, Search } from "@lucide/solid"
import { pageSize } from "./types"

type Settings = { query: string; offset: number }

// Keep the window with the query so returning from a run restores the
// correct rows beneath the shell's saved scroll position.
export function listSearch(memory: Map<string, unknown>, key: () => string) {
  const id = createMemo(() => `queue-list:${key()}`)
  const [settings, set] = createSignal(() => (memory.get(id()) as Settings) || { query: "", offset: 0 })
  function update(value: Settings) {
    if (value.query || value.offset) memory.set(id(), value)
    else memory.delete(id())
    set(value)
  }
  const query = createMemo(() => settings().query)
  const term = createMemo(() => query().trim().toLowerCase())
  return {
    query, term, matches: (text: string) => text.toLowerCase().includes(term()),
    search: (text: string) => update({ query: text, offset: 0 }),
    offset: () => settings().offset, move: (offset: number) => update({ query: query(), offset }),
  }
}

export function ListFilter<T extends string>(p: {
  label: string; options: Record<T, string>; value: T; choose: (value: T) => void
}) {
  return <label class="cx-filter"><FilterIcon />{p.options[p.value]}<ChevronDown />
    <select aria-label={p.label} value={p.value} onChange={e => p.choose(e.currentTarget.value as T)}>
      <For each={Object.keys(p.options) as T[]}>{key => <option value={key}>{p.options[key]}</option>}</For>
    </select>
  </label>
}

export function SearchBox(p: { field: ReturnType<typeof listSearch>; placeholder: string; first?: string }) {
  return <label class="search"><Search />
    <input type="search" aria-label={p.placeholder} placeholder={`${p.placeholder}…`} value={p.field.query()}
      aria-description="Press Enter to open the first result." onInput={e => p.field.search(e.currentTarget.value)}
      onKeyDown={e => {
        if (e.isComposing) return
        if (e.key === "Escape" && p.field.query()) {
          e.preventDefault()
          p.field.search("")
        }
        if (e.key === "Enter" && p.first) location.hash = p.first
      }} />
  </label>
}

// The ready list is paged by the server; inventory, leases and runs are
// complete snapshots. Window those locally and clamp as work finishes.
export function localPage<T>(rows: () => T[], field?: ReturnType<typeof listSearch>) {
  const [offset, move] = field ? [field.offset, field.move] as const : createSignal(0)
  const start = createMemo(() => Math.min(offset(), Math.max(0, Math.ceil(rows().length / pageSize) - 1) * pageSize))
  const items = createMemo(() => rows().slice(start(), start() + pageSize))
  return { items, start, move }
}

export function Pager(p: { subject: string; start: number; total: number; move: (offset: number) => void }) {
  const end = () => Math.min(p.start + pageSize, p.total)
  const last = () => Math.max(0, Math.ceil(p.total / pageSize) - 1) * pageSize
  function go(control: HTMLElement, offset: number) {
    p.move(Math.min(last(), Math.max(0, offset)))
    control.closest(".q-paged")?.scrollIntoView({ block: "start" })
  }
  return <Show when={p.total > pageSize || p.start}>
    <div class="q-pager">
      <span role="status">{p.start < p.total ? `${p.start + 1}–${end()} of ` : ""}{p.total} {p.subject}</span>
      <button class="icon" aria-label={`Previous ${p.subject} page`} disabled={!p.start}
        onClick={e => go(e.currentTarget, p.start - pageSize)}><ChevronLeft /></button>
      <Show when={p.total > 2 * pageSize}>
        <input type="number" aria-label={`Page number for ${p.subject}`} title="Enter a page number and press Enter"
          min={1} max={Math.ceil(p.total / pageSize)} value={1 + p.start / pageSize}
          onBlur={e => e.currentTarget.value = String(1 + p.start / pageSize)}
          onKeyDown={e => {
            if (e.key === "Enter" && e.currentTarget.value && e.currentTarget.reportValidity()) {
              go(e.currentTarget, (e.currentTarget.valueAsNumber - 1) * pageSize)
            }
          }} />
      </Show>
      <button class="icon" aria-label={`Next ${p.subject} page`} disabled={end() >= p.total}
        onClick={e => go(e.currentTarget, end())}><ChevronRight /></button>
    </div>
  </Show>
}
