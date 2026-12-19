import { createMemo, createSignal, createUniqueId, For, Show } from "solid-js"
import { Check, ChevronDown, FlaskConical, History } from "@lucide/solid"
import { dateTime, request, runHref, Status, type Run, type Times } from "./model"
import { createQuery } from "./query"
import { attemptLabel, type Rerun } from "./rerun"

type Attempt = Times & { id: string; rerun?: Rerun }

export function RunAttempts(p: { run: Run; rerun?: Rerun }) {
  const menu = createUniqueId()
  const [open, setOpen] = createSignal(false)
  const query = createQuery(() => p.run.id, id =>
    request<{ attempts: Attempt[] }>(`/api/attempts?id=${encodeURIComponent(id)}`))
  const attempts = createMemo(() => query.error ? [] : query.data?.attempts ?? [])
  const current = createMemo(() => attempts().findIndex(a => a.id === p.run.id) + 1)
  return <>
    <Show when={current() && attempts().length > 1}>
      <button class="link attempt-switch" popovertarget={menu}>
        <History />Attempt {current()} of {attempts().length}<ChevronDown />
      </button>
      <nav id={menu} class="attempt-menu" popover="auto" aria-label="Run attempts"
        onBeforeToggle={e => {
          setOpen(e.newState === "open")
          if (e.newState === "open" && !query.loading) void query.refetch()
        }}>
        <For each={open() ? attempts() : []} keyed={a => a.id}>{(attempt, index) => {
          const here = () => attempt().id === p.run.id
          return <a href={runHref(attempt().id)} aria-current={here() ? "page" : undefined} title={attempt().id}>
            <Status value={here() ? p.run.status : attempt().status} />
            <div>
              <strong>{index() + 1} · {attemptLabel(attempt().rerun)}</strong>
              <code>{attempt().id}</code>
              <Show when={attempt().startedAt}>{at => <time>{dateTime(at())}</time>}</Show>
            </div>
            <Show when={here()}><Check /></Show>
          </a>
        }}</For>
      </nav>
    </Show>
    <Show when={query.error}><button class="link" onClick={query.refetch}>Retry loading attempts</button></Show>
    <Show when={p.rerun}>{r => <>
      <span class="attempt-kind" data-diagnostic={r().only}>
        <Show when={r().only}><FlaskConical /></Show>{attemptLabel(r())}
      </span>
      <a class="link attempt-source" title={r().source} href={runHref(r().source)}>From {r().source}</a>
    </>}</Show>
  </>
}
