import { createMemo, createSignal, For, Show } from "solid-js"
import { ArrowRight, ChevronLeft, ChevronRight, Search, X } from "@lucide/solid"
import { Dialog } from "../cluster/ui"
import { createPager, type Cursor } from "../history"
import { dateTime, duration, label, runPhase, Status, type Run } from "../model"
import { createRunRequest, RequestStatus } from "./runRequest"
import { started } from "./RunUI"

type Page = { runs: Run[]; next?: Cursor }

export function RunSearch(p: {
  side?: "baseline" | "candidate"; current: string; other?: string; link: (id: string) => string; close: () => void
}) {
  const title = p.side ? `${p.side} run` : "run"
  const [query, search] = createSignal("")
  const [status, filter] = createSignal("")
  const [index, highlight] = createSignal(0)
  const pager = createPager()
  const page = createRunRequest<Page>(() => {
    const params = pager.params()
    params.set("limit", "20")
    if (query()) params.set("q", query())
    if (status()) params.set("status", status())
    return `/api/runs?${params}`
  }, 160)
  const results = createMemo(() => page.data?.runs.filter(r => r.id !== p.other) ?? [])
  let list!: HTMLDivElement
  let input!: HTMLInputElement
  function reset() {
    highlight(0)
    list.scrollTop = 0
  }
  function navigate(e: KeyboardEvent) {
    if (e.isComposing || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return
    const n = results().length
    if (e.key === "Enter") {
      e.preventDefault()
      if (n) list.querySelector<HTMLAnchorElement>("[aria-selected=true]")?.click()
      else if (query() && query() !== p.other && !page.loading) {
        location.hash = p.link(query())
        p.close()
      }
    }
    if (!n || (e.key !== "ArrowDown" && e.key !== "ArrowUp")) return
    e.preventDefault()
    const next = (index() + (e.key === "ArrowDown" ? 1 : -1) + n) % n
    highlight(next)
    list.children[next]?.scrollIntoView({ block: "nearest" })
  }
  return <Dialog label={`Choose ${title}`} close={p.close} class="cmp-finder">
    <div class="shell-finder">
      <div class="finder-head">
        <h2>Choose {title}</h2>
        <button class="icon" aria-label="Close" onClick={p.close}><X /></button>
      </div>
      <div class="finder-tools">
        <label class="search"><Search />
          <input autofocus ref={input} role="combobox" autocomplete="off" spellcheck={false} aria-expanded="true"
            aria-autocomplete="list" aria-controls="cmp-results" aria-activedescendant={results().length ? `cmp-run-${index()}` : undefined}
            aria-label={`Search ${title}s`} placeholder="Run ID, name or project/pipeline…"
            onInput={e => { search(e.currentTarget.value.trim()); pager.reset(); reset() }} onKeyDown={navigate} />
        </label>
        <select aria-label="Run status" onChange={e => { filter(e.currentTarget.value); pager.reset(); reset() }}>
          <option value="">All statuses</option>
          <For each={["passed", "failed", "canceled", "active", "interrupted"]}>{s => <option value={s}>{label(s)}</option>}</For>
        </select>
      </div>
      <Show when={query() && query() !== p.other}>
        <a class="link cmp-enter" href={p.link(query())} onClick={p.close}>Use run ID <code>{query()}</code><ArrowRight /></a>
      </Show>
      <div class="finder-list" ref={list} id="cmp-results" role="listbox" aria-label="Matching runs">
        <For each={results()}>{(run, i) =>
          <a role="option" tabindex={-1} id={`cmp-run-${i()}`} href={p.link(run.id)}
            aria-selected={index() === i() ? "true" : "false"} aria-current={p.current === run.id ? "true" : undefined}
            onPointerMove={() => highlight(i())} onClick={p.close}>
            <Status value={runPhase(run)} />
            <div>
              <strong>{[run.project, run.pipeline || run.name].filter(Boolean).join("/") || run.id}</strong>
              <span>{run.id}<Show when={run.revision}> · <code>{run.revision?.slice(0, 10)}</code></Show></span>
            </div>
            <div class="finder-time">{label(runPhase(run))}
              <Show when={run.startedAt} keyed>{at => <>
                <Show when={run.endedAt}>{end => <> · {duration(end() - at)}</>}</Show>
                <time title={dateTime(at)}>{started(at)}</time>
              </>}</Show>
            </div>
          </a>
        }</For>
      </div>
      <RequestStatus request={page} loading="Searching runs…" />
      <Show when={page.data && !results().length}><p role="status">No other matching runs. Try a different ID or status.</p></Show>
      <Show when={page.data?.next || !pager.atStart()}>
        <div class="history-pager">
          <button disabled={pager.atStart()} onClick={() => { pager.previous(); reset(); input.focus() }}>
            <ChevronLeft />Newer
          </button>
          <button disabled={!page.data?.next} onClick={() => {
            if (page.data?.next) pager.more(page.data.next)
            reset()
            input.focus()
          }}>Older<ChevronRight /></button>
        </div>
      </Show>
    </div>
  </Dialog>
}
