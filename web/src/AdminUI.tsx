import type { JSX } from "@solidjs/web"
import { createMemo, createSignal, createUniqueId, For, Show } from "solid-js"
import { ChevronLeft, ChevronRight, Search } from "@lucide/solid"
import { DataTable } from "./InsightUI"
import "./admin.css"

export type Submission = SubmitEvent & { currentTarget: HTMLFormElement }

export function fields(e: Submission) {
  e.preventDefault()
  return Object.fromEntries(new FormData(e.currentTarget)) as Record<string, string>
}

export function subjectHref(name: string) {
  const page = name.startsWith("team:") ? "teams" : name.startsWith("service:") ? "services" : "accounts"
  return `#@access/${page}/${encodeURIComponent(name)}`
}

export function tableFilter() {
  const [query, search] = createSignal("")
  const [page, move] = createSignal(0)
  return { query, page, move, search: (value: string) => { search(value); move(0) } }
}

export function AdminTable<T>(p: {
  label: string; columns: string[]; rows: T[]; empty: string; placeholder?: string
  searchText: (row: T) => string; children: (row: T) => JSX.Element
  tools?: JSX.Element; compact?: boolean; filter?: ReturnType<typeof tableFilter>
}) {
  const filter = p.filter || tableFilter()
  const size = p.compact ? 8 : 20
  const matches = createMemo(() => {
    const term = filter.query().trim().toLowerCase()
    return term ? p.rows.filter(row => p.searchText(row).toLowerCase().includes(term)) : p.rows
  })
  const total = () => matches().length
  const page = () => Math.min(filter.page(), Math.max(0, Math.ceil(total() / size) - 1))
  const start = () => page() * size
  const rows = createMemo(() => matches().slice(start(), start() + size))
  const label = () => p.label.toLowerCase()
  return <>
    <Show when={!p.compact || p.rows.length > size || filter.query()}>
      <div class="report-tools admin-tools">
        <label class="search"><Search aria-hidden="true" />
          <input type="search" aria-label={`Search ${label()}`} placeholder={p.placeholder || `Search ${label()}…`}
            value={filter.query()} onInput={e => filter.search(e.currentTarget.value)} />
        </label>
        <div class="admin-pager">
          <span role="status">{total() > size ? `${start() + 1}–${start() + rows().length} of ${total()}`
            : `${total()} ${total() === 1 ? "result" : "results"}`}</span>
          <Show when={total() > size}>
            <button type="button" aria-label={`Previous ${label()} page`} disabled={!page()} onClick={() => filter.move(page() - 1)}><ChevronLeft /></button>
            <button type="button" aria-label={`Next ${label()} page`} disabled={start() + size >= total()} onClick={() => filter.move(page() + 1)}><ChevronRight /></button>
          </Show>
        </div>
        {p.tools}
      </div>
    </Show>
    <DataTable label={p.label} rows={rows()} columns={p.columns}
      empty={filter.query().trim() ? `No matching ${label()}.` : p.empty}>{p.children}</DataTable>
  </>
}

// Keep native controls for keyboard and touch, but bound the DOM even for large catalogs.
const maxOptions = 60

export function Suggestions(p: { id: string; options: string[]; query: string }) {
  const matches = createMemo(() => {
    const term = p.query.toLowerCase()
    const out: string[] = []
    for (const option of p.options) {
      if (option.toLowerCase().includes(term)) out.push(option)
      if (out.length === maxOptions) break
    }
    return out
  })
  return <datalist id={p.id}><For each={matches()}>{value => <option value={value} />}</For></datalist>
}

export function Choice(p: {
  label: string; name: string; placeholder: string; options: string[]; value: string
  change: (value: string) => void; optional?: boolean; disabled?: Set<string>
}) {
  const id = createUniqueId()
  return <label>{p.label}
    <Show when={p.options.length > maxOptions} fallback={
      <select name={p.name} value={p.value} required={!p.optional} onChange={e => p.change(e.currentTarget.value)}>
        <option value="">{p.placeholder}</option>
        <For each={p.options}>{value =>
          <option value={value} disabled={p.disabled?.has(value)}>{value}{p.disabled?.has(value) && " · Disabled"}</option>
        }</For>
      </select>
    }>
      <input name={p.name} list={id} value={p.value} required={!p.optional} placeholder={p.placeholder}
        autocomplete="off" spellcheck={false} onInput={e => {
          const input = e.currentTarget
          const invalid = input.value && (!p.options.includes(input.value) || p.disabled?.has(input.value))
          input.setCustomValidity(invalid ? "Choose an available option from the list." : "")
          p.change(input.value)
        }} />
      <Suggestions id={id} options={p.disabled ? p.options.filter(o => !p.disabled?.has(o)) : p.options} query={p.value} />
    </Show>
  </label>
}
