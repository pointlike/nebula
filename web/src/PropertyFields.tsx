import { createSignal, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { ArrowRight, ChevronRight, Clock3 } from "@lucide/solid"
import { CopyButton, dateTime, Status, time } from "./model"
import "./properties.css"

export function Fact(p: { name: string; children: JSX.Element }) {
  return <div><dt>{p.name}</dt><dd>{p.children}</dd></div>
}

const day = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" })

export function Timestamp(p: { at: number; date?: boolean }) {
  const instant = () => new Date(p.at / 1000)
  return <time datetime={instant().toISOString()} title={dateTime(p.at)}>
    {p.date && day.format(instant()) + ", "}{time(p.at)}
  </time>
}

export function Fold(p: { name: string; icon: JSX.Element; hint?: string; children: JSX.Element }) {
  // Mount potentially expensive contents on first expansion, then retain their state.
  const [loaded, load] = createSignal(false)
  return <details class="prop-fold" onToggle={e => { if (e.currentTarget.open) load(true) }}>
    <summary>{p.icon}<strong>{p.name}</strong><span>{p.hint}</span><ChevronRight /></summary>
    <Show when={loaded()}><div class="prop-fold-body">{p.children}</div></Show>
  </details>
}

export function Identity(p: {
  title: JSX.Element; id: string; status: string; runtime?: string; actions: JSX.Element
}) {
  return <div class="prop-identity">
    <h2 aria-live="polite">{p.title}</h2>
    <div class="prop-meta">
      <Status value={p.status} badge />
      <span>#{p.id}</span>
      <Show when={p.runtime && p.runtime !== "—"}><span><Clock3 />{p.runtime}</span></Show>
    </div>
    <div class="prop-actions">{p.actions}</div>
  </div>
}

export function Context(p: { tone: string; title: string; message?: string; copy?: boolean; inspect?: () => void }) {
  const text = () => <span>
    <strong>{p.title}</strong>
    <Show when={p.message}><span>{p.message}</span></Show>
  </span>
  return <Show when={p.inspect} fallback={
    <div class="prop-context" data-tone={p.tone}>{text()}
      <Show when={p.copy && p.message}>{message => <CopyButton what="error" value={message()} />}</Show>
    </div>
  }>
    <button class="prop-context" data-tone={p.tone} type="button" onClick={() => p.inspect?.()}>
      {text()}<ArrowRight />
    </button>
  </Show>
}
