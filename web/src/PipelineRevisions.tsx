import { createEffect, createMemo, createSignal, flush, For, Match, onSettled, Repeat, Show, Switch } from "solid-js"
import { ArrowRight, ChevronRight, CircleCheck, GitCommitHorizontal, GitCompare, Play, Search } from "@lucide/solid"
import { api, canRun, href, key, post, short, type Catalog, type Pipeline, type Revision } from "./catalog"
import { CopyButton, createAction, label, request, RunStart } from "./model"
import { pipelineRunsHref } from "./pipelineFilters"
import { createQuery } from "./query"
import { changedFiles, diffLines, sourcePages } from "./revisionDiff"

const batchSize = 100

function More(p: { remaining: number; more: () => void }) {
  return <Show when={p.remaining > 0}>
    <button class="launch-link revision-more" onClick={p.more}>Show more ({p.remaining} remaining)</button>
  </Show>
}

function Source(p: { digest: string; text?: string }) {
  let pre!: HTMLPreElement
  const [page, select] = createSignal(0)
  const pages = createMemo(() => sourcePages(p.text ?? ""))
  return <div>
    <div class="source-heading">
      <code title={p.digest}>{short(p.digest)}</code>
      <Show when={pages().length > 1}>
        <select aria-label={`Source page for ${short(p.digest)}`} value={page()} onChange={e => {
          select(Number(e.currentTarget.value))
          pre.scrollTop = 0
        }}>
          <Repeat count={pages().length}>{i => <option value={i}>Page {i + 1} of {pages().length}</option>}</Repeat>
        </select>
      </Show>
      <Show when={p.text}><CopyButton value={p.text!} what={`source at ${short(p.digest)}`} /></Show>
    </div>
    <pre ref={pre}>{p.text === undefined ? "File absent" : pages()[page()] || "Empty file"}</pre>
  </div>
}

function FileChange(p: { file: ReturnType<typeof changedFiles>[number]; from: string; current: string; first: boolean }) {
  const [open, setOpen] = createSignal(() => p.first)
  return <details open={open()} onToggle={e => setOpen(e.currentTarget.open)}>
    <summary><ChevronRight />{p.file.path}
      <span>{p.file.before === undefined ? "Added" : p.file.after === undefined ? "Removed" : "Modified"}</span>
    </summary>
    <Show when={open()}>
      <Show when={diffLines(p.file.before, p.file.after)} fallback={
        <div class="form-pair full-sources">
          <Source digest={p.from} text={p.file.before} />
          <Source digest={p.current} text={p.file.after} />
        </div>
      }>{lines =>
        <pre><For each={lines()}>{line => <span data-mark={line[0]}>{line}</span>}</For></pre>
      }</Show>
    </Show>
  </details>
}

function Compare(p: { url: string; from: string; current: string }) {
  const controller = new AbortController()
  onSettled(() => () => controller.abort())
  const [limit, setLimit] = createSignal(batchSize)
  const files = createQuery(() => p.url, url =>
    Promise.all([p.from, p.current].map(id =>
      request<Record<string, string>>(`${url}/sources?revision=${encodeURIComponent(id)}`, { signal: controller.signal }))))
  const changes = createMemo(() => !files.error && files.data && changedFiles(files.data[0], files.data[1]))
  return <div class="comparison">
    <div class="comparison-heading">
      <code>{short(p.from)}</code> <ArrowRight /> <code>{short(p.current)}</code> (current)
    </div>
    <Switch>
      <Match when={files.error}>
        <div class="error" role="alert">{files.error?.message} <button onClick={files.refetch}>Retry</button></div>
      </Match>
      <Match when={files.loading}><p role="status">Loading sources…</p></Match>
      <Match when={changes()}>{list => <>
        <For each={list().slice(0, limit())} fallback={<p>Source files match. Entry point or runtime metadata differs.</p>}>
          {(file, i) => <FileChange file={file} from={p.from} current={p.current} first={i() === 0} />}
        </For>
        <More remaining={list().length - limit()} more={() => setLimit(n => n + batchSize)} />
      </>}</Match>
    </Switch>
  </div>
}

function Confirm(p: { original: Pipeline; digest: string; close: () => void; done: () => void }) {
  let dialog!: HTMLDialogElement
  const action = createAction()
  const close = () => { if (!action.busy()) p.close() }
  onSettled(() => {
    dialog.showModal()
    return () => dialog.close()
  })
  function promote() {
    void action.run(async () => {
      const { version, queue, priority, state, allowRun } = p.original
      await post(api(p.original) + "/settings", { version, queue, priority, state, allowRun, current: p.digest })
      p.done()
    })
    flush()
  }
  return <dialog class="shell-dialog" ref={dialog} aria-labelledby="promote-title" aria-describedby="promote-note"
    onCancel={e => { e.preventDefault(); close() }} onClick={e => { if (e.target === dialog) close() }}>
    <div class="promotion">
      <h2 id="promote-title">Make <code title={p.digest}>{short(p.digest)}</code> current?</h2>
      <p id="promote-note">This will replace <code>{short(p.original.current)}</code> as the default revision for
        {" "}<strong>{key(p.original)}</strong>. Existing runs will keep their revisions.
        <Show when={p.original.state !== "active"}> The pipeline will remain {p.original.state}.</Show>
      </p>
      <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
      <div class="form-end">
        <button autofocus disabled={action.busy()} onClick={close}>Cancel</button>
        <button class="primary" disabled={action.busy()} onClick={promote}>{action.busy() ? "Updating…" : "Make current"}</button>
      </div>
    </div>
  </dialog>
}

export function PipelineRevisions(p: {
  pipe: Pipeline; catalog: Catalog; admin: boolean; entries: Revision[]; refresh: () => void; now: number
  revision?: string
}) {
  let input!: HTMLInputElement
  let list!: HTMLDivElement
  const [query, search] = createSignal("")
  const [limit, setLimit] = createSignal(batchSize)
  const [comparing, compare] = createSignal("")
  const [pending, setPending] = createSignal<{ original: Pipeline; digest: string }>()
  createEffect(() => p.revision, digest => filter(digest || ""))
  const canCompare = () => p.admin || p.catalog.permissions?.[key(p.pipe)]?.some(a => a === "publish" || a === "sources")
  const current = createMemo(() => p.entries.some(r => r.digest === p.pipe.current) && p.pipe.current)
  const matches = createMemo(() => {
    const q = query().trim().toLowerCase()
    return q ? p.entries.filter(r =>
      `${r.digest} ${r.entry} ${r.source} ${r.digest === p.pipe.current ? "current" : ""}`.toLowerCase().includes(q)
    ) : p.entries
  })
  // The dialog's trigger disappears when its revision becomes current.
  createEffect(current, (_, previous) => {
    if (previous && document.activeElement === document.body) list.querySelector<HTMLElement>("article[aria-current]")?.focus()
  })
  function filter(value: string) {
    search(value)
    setLimit(batchSize)
  }
  return <section class="pd-history list-page pipeline-revisions" aria-label="Revision history">
    <div class="pd-toolbar list-tools">
      <h2>Revision history <small aria-live="polite">{matches().length}{query().trim() && ` of ${p.entries.length}`}</small></h2>
      <Show when={p.entries.length}>
        <label class="search"><Search />
          <input ref={input} type="search" aria-label="Search revisions" placeholder="Digest, entry or source…"
            value={query()} onInput={e => filter(e.currentTarget.value)} />
        </label>
      </Show>
    </div>
    <Show when={canCompare() && p.entries.length && !current()}><p role="status">The current revision is unavailable for comparison.</p></Show>
    <div class="rows" ref={list}>
      <For each={matches().slice(0, limit())} keyed={r => r.digest} fallback={<p class="missing">
        <Show when={p.entries.length} fallback="No revisions available.">
          No matching revisions. <button class="link" onClick={() => { filter(""); input.focus() }}>Clear search</button>
        </Show>
      </p>}>{rev => {
        const digest = () => rev().digest
        const id = () => short(digest())
        const isCurrent = () => digest() === p.pipe.current
        const expanded = () => comparing() === digest()
        return <article tabindex="-1" aria-label={`Revision ${id()}`} aria-current={isCurrent() ? "true" : undefined}>
          <div class="revision-line">
            <div class="revision-id">
              <span class="hash" title={digest()}><GitCommitHorizontal />{id()}<CopyButton value={digest()} what={`digest for ${id()}`} /></span>
              <Show when={isCurrent()}><span class="current"><CircleCheck />Current</span></Show>
            </div>
            <div class="revision-meta">
              <strong>{rev().entry}</strong>
              <p>{label(rev().source)} · <RunStart now={p.now} at={rev().created} /></p>
            </div>
            <div class="revision-actions">
              <a href={pipelineRunsHref(href(p.pipe), digest())} aria-label={`View runs for revision ${id()}`}>
                View runs<ArrowRight />
              </a>
              <Show when={!isCurrent()}>
                <Show when={canCompare() && current()}>
                  <button aria-expanded={expanded() ? "true" : "false"} aria-label={`Compare ${id()} with current`}
                    onClick={() => compare(expanded() ? "" : digest())}><GitCompare />Compare</button>
                </Show>
                <Show when={p.admin}>
                  <button aria-haspopup="dialog" aria-label={`Make current: ${id()}`}
                    onClick={() => setPending({ original: { ...p.pipe }, digest: digest() })}>Make current</button>
                </Show>
              </Show>
              <Show when={canRun(p.pipe, p.admin) && (p.admin || isCurrent())}>
                <a class="link" href={`${href(p.pipe)}/run?revision=${digest()}`} aria-label={`Run revision ${id()}`}><Play fill="currentColor" />Run</a>
              </Show>
            </div>
          </div>
          <Show when={expanded() && !isCurrent() && canCompare() && current()} keyed>{target =>
            <Compare from={digest()} current={target} url={api(p.pipe)} />
          }</Show>
        </article>
      }}</For>
    </div>
    <More remaining={matches().length - limit()} more={() => setLimit(n => n + batchSize)} />
    <Show when={p.admin && pending()} keyed>{change =>
      <Confirm original={change.original} digest={change.digest} close={() => setPending()} done={() => {
        setPending()
        compare("")
        p.refresh()
      }} />
    }</Show>
  </section>
}
