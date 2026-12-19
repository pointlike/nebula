import type { JSX } from "@solidjs/web"
import { onSettled } from "solid-js"
import { Circle, type Cpu } from "@lucide/solid"

type Tone = "violet" | "green" | "blue" | "amber" | "red"

export function Metric(p: {
  icon: typeof Cpu; label: string; value: JSX.Element; note: JSX.Element
  tone?: Tone; onClick: () => void; active?: boolean
}) {
  return <button class="cx-metric" aria-pressed={p.active == null ? undefined : p.active ? "true" : "false"}
    onClick={p.onClick}>
    <span class="cx-tile" data-tone={p.tone || "violet"} aria-hidden="true"><p.icon /></span>
    <span class="cx-label">{p.label}</span>
    <strong>{p.value}</strong>
    <span class="cx-note">{p.note}</span>
  </button>
}

export function Badge(p: { tone?: Tone | "neutral"; children: JSX.Element }) {
  return <span class="cx-badge" data-tone={p.tone || "neutral"}><Circle aria-hidden="true" />{p.children}</span>
}

export function Meter(p: { used: number; total: number; tone?: Tone }) {
  const percent = () => p.total ? Math.min(100, Math.max(0, p.used / p.total * 100)) : 0
  return <span class="cx-meter" data-tone={p.tone || "violet"} aria-hidden="true">
    <i style={{ width: `${percent()}%` }} />
  </span>
}

export function Dialog(p: { label: string; close: () => void; class: string; children: JSX.Element; busy?: boolean }) {
  let modal!: HTMLDialogElement
  onSettled(() => {
    modal.showModal()
    return () => modal.close()
  })
  return <dialog ref={modal} class={`shell-dialog ${p.class}`} aria-label={p.label}
    onCancel={e => { if (p.busy) e.preventDefault(); else p.close() }}
    onClick={e => { if (e.target === modal && !p.busy) p.close() }}>
    {p.children}
  </dialog>
}
