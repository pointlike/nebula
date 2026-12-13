import { createEffect, createMemo, createSignal, For, onSettled, Show } from "solid-js"
import { ArrowDownToLine, ChevronLeft, ChevronRight, Download, ListFilter, Search, X } from "@lucide/solid"
import { CopyButton, dateTime, Log, Step } from "./model"
import { inspectStep } from "./InspectorLayout"

export function stepName(nodes: Step[] | undefined, id: number) {
  return nodes?.[id - (nodes[0]?.id ?? 1)]?.name ?? `#${id}`
}

const limit = 200
const plain = (text: string) => text.replace(/\x1b\[[\d;]*m/g, "").replace(/\r?\n$/, "")
const clock = new Intl.DateTimeFormat("en-GB", { timeStyle: "medium" })
const stamp = (at: number) => `${clock.format(at / 1000)}.${String(Math.floor(at / 1000) % 1000).padStart(3, "0")}`

function Highlight(p: { text: string; query: string }) {
  const offset = createMemo(() => p.query ? p.text.toLowerCase().indexOf(p.query) : -1)
  return <Show when={offset() >= 0} fallback={p.text}>
    {p.text.slice(0, offset())}<mark>{p.text.slice(offset(), offset() + p.query.length)}</mark>{p.text.slice(offset() + p.query.length)}
  </Show>
}

export function Logs(p: { logs: Log[]; nodes?: Step[]; names?: string[]; inspect?: (id: number) => void; filename?: string }) {
  const name = (id: number) => p.names?.[id - 1] ?? stepName(p.nodes, id)
  const [search, setSearch] = createSignal("")
  const [filters, setFilters] = createSignal(false)
  const [stream, setStream] = createSignal("")
  const [step, setStep] = createSignal("")
  const [attempt, setAttempt] = createSignal("")
  const query = createMemo(() => search().trim().toLowerCase())
  const filtered = () => !!(query() || stream() || step() || attempt())
  const options = createMemo(() => {
    const streams = new Set<string>(), steps = new Set<number>(), attempts = new Set<number>()
    for (const log of p.logs) {
      streams.add(log.stream)
      if (p.nodes) steps.add(log.id)
      if (log.attempt) attempts.add(log.attempt)
    }
    return { streams: [...streams], steps: [...steps], attempts: [...attempts].sort((a, b) => a - b) }
  }, { lazy: true })

  // Keep the original entry numbers. Only allocate a full index when filtering;
  // the displayed window and the export cover different amounts of the trace.
  const matches = createMemo(() => {
    if (!filtered()) return
    const q = query(), source = stream(), id = Number(step()), n = Number(attempt())
    const indices: number[] = []
    p.logs.forEach((log, i) => {
      if ((source && log.stream !== source) || (id && log.id !== id) || (n && log.attempt !== n)) return
      if (!q || plain(log.text).toLowerCase().includes(q) || (p.nodes && `#${log.id} ${name(log.id)}`.toLowerCase().includes(q))) indices.push(i)
    })
    return indices
  })
  const count = () => matches()?.length ?? p.logs.length
  const [follow, setFollow] = createSignal(true)
  const [offset, setOffset] = createSignal(0)
  const last = () => Math.max(0, count() - limit)
  const start = () => follow() ? last() : Math.min(offset(), last())
  const end = () => Math.min(count(), start() + limit)
  const indices = createMemo(() => matches()?.slice(start(), end()) ?? Array.from({ length: end() - start() }, (_, i) => start() + i))
  let box!: HTMLDivElement, input!: HTMLInputElement
  function page(at: number) {
    setOffset(Math.max(0, Math.min(last(), at)))
    setFollow(false)
    box.scrollTop = 0
  }
  function pause() {
    if (follow()) { setOffset(start()); setFollow(false) }
  }
  function clear() {
    setSearch(""); setStream(""); setStep(""); setAttempt("")
    page(0)
    input.focus()
  }
  function filter(set: (value: string) => void, value: string) {
    set(value)
    page(0)
  }
  function tail() { box.scrollTop = box.scrollHeight }
  // A single write can contain thousands of lines. Reveal the first hit
  // inside it after filtering or paging, without moving the search field.
  createEffect(() => [query(), start(), stream(), step(), attempt()] as const, ([text]) => {
    if (!text || follow()) return
    const hit = box.querySelector("mark")
    if (hit) box.scrollTop += hit.getBoundingClientRect().top - box.getBoundingClientRect().top - box.clientHeight / 3
  })
  createEffect(() => follow() && count(), pinned => { if (pinned) tail() })
  onSettled(() => {
    const observer = new ResizeObserver(() => { if (follow()) tail() })
    observer.observe(box)
    return () => observer.disconnect()
  })

  const entries = () => {
    const logs = p.logs
    return matches()?.map(i => logs[i]) ?? logs
  }
  function download() {
    const text = entries().map(l => `${stamp(l.at)} ${p.nodes ? `[${l.id}] ${name(l.id)} ` : ""}${l.attempt ? `#${l.attempt} ` : ""}${l.stream} ${plain(l.text)}\n`)
    const link = document.createElement("a")
    link.href = URL.createObjectURL(new Blob(text, { type: "text/plain;charset=utf-8" }))
    link.download = `${p.filename || "run"}${filtered() ? "-filtered" : ""}.log`
    link.click()
    URL.revokeObjectURL(link.href)
  }
  return <div class="logs">
    <div class="log-tools">
      <label class="search"><Search /><input ref={input} type="search" placeholder={p.nodes ? "Search logs or steps" : "Find in logs"}
        aria-label="Search logs" value={search()} onInput={e => filter(setSearch, e.currentTarget.value)}
        onKeyDown={e => { if (e.key === "Escape" && search()) { e.stopPropagation(); filter(setSearch, "") } }} /></label>
      <Show when={filtered() || count() > limit}>
        <div class="log-range" data-filtered={filtered()}>
          <span role={filtered() ? "status" : undefined}>{count() > limit && `${start() + 1}–${end()} of `}{count()} {filtered() ? count() === 1 ? "match" : "matches" : "entries"}</span>
          <Show when={filtered()}><button class="icon" onClick={clear} title="Clear log filters"><X /></button></Show>
          <Show when={count() > limit}>
            <button class="icon" title="Older logs" disabled={!start()} onClick={() => page(start() - limit)}><ChevronLeft /></button>
            <button class="icon" title="Newer logs" disabled={end() === count()} onClick={() => page(end())}><ChevronRight /></button>
          </Show>
        </div>
      </Show>
      <button class="log-toggle" title="Filter logs" aria-label="Filter logs" aria-expanded={filters() ? "true" : "false"} data-active={!!(stream() || step() || attempt())}
        onClick={() => setFilters(!filters())}><ListFilter /><span>Filters</span></button>
      <button class="log-toggle" title={follow() ? "Pause following" : "Follow latest logs"} aria-label="Follow logs"
        aria-pressed={follow() ? "true" : "false"} onClick={() => follow() ? pause() : setFollow(true)}><ArrowDownToLine /><span>Follow</span></button>
      <Show when={count()}>
        <CopyButton what="logs" value={entries().map(l => l.text).join("")} />
        <button class="icon" title="Download logs" onClick={download}><Download /></button>
      </Show>
    </div>
    <Show when={filters()}>
      <div class="log-filters">
        <Show when={p.nodes}>
          <Show when={options().steps.length <= limit} fallback={
            <input type="number" min="1" placeholder="Step #" aria-label="Filter log step" value={step()} onInput={e => filter(setStep, e.currentTarget.value)} />
          }>
            <select aria-label="Filter log step" value={step()} onChange={e => filter(setStep, e.currentTarget.value)}>
              <option value="">All steps</option>
              <For each={options().steps}>{id => <option value={id}>#{id} {name(id)}</option>}</For>
            </select>
          </Show>
        </Show>
        <select aria-label="Filter log stream" value={stream()} onChange={e => filter(setStream, e.currentTarget.value)}>
          <option value="">All streams</option>
          <For each={options().streams}>{source => <option>{source}</option>}</For>
        </select>
        <Show when={options().attempts.length > 1}>
          <select aria-label="Filter log attempt" value={attempt()} onChange={e => filter(setAttempt, e.currentTarget.value)}>
            <option value="">All attempts</option>
            <For each={options().attempts}>{n => <option value={n}>Attempt {n}</option>}</For>
          </select>
        </Show>
      </div>
    </Show>
    <div class="scroll console" tabindex={0} role="region" aria-label="Log entries" ref={box}
      onScroll={() => { if (box.scrollHeight - box.clientHeight - box.scrollTop > 24) pause() }}>
      <For each={indices()} fallback={<div class="blank">{p.logs.length ? "No matching logs" : "No logs recorded"}</div>}>
        {i => {
          const log = createMemo(() => p.logs[i])
          const id = () => log().id
          return <div class="log-row" data-stream={log().stream}>
            <span class="log-number" aria-hidden="true">{i + 1}</span>
            <time title={dateTime(log().at)}>{stamp(log().at)}</time>
            <Show when={p.nodes}>
              <Show when={id() && p.inspect} fallback={<b>{name(id())}</b>}>
                <button class="link" title={`Inspect #${id()} · ${name(id())}`} onFocus={pause} onClick={() => inspectStep(id(), p.inspect!)}>
                  <Highlight text={name(id())} query={query()} />
                </button>
              </Show>
            </Show>
            <Show when={log().attempt}>{n => <span class="attempt" title={`Attempt ${n()}`}>#{n()}</span>}</Show>
            <span class="log-stream">{log().stream}</span>
            <code><Highlight text={plain(log().text)} query={query()} /></code>
          </div>
        }}
      </For>
    </div>
  </div>
}
