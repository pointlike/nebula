import { createMemo, createSignal, onSettled } from "solid-js"
import type { JSX } from "@solidjs/web"
import { GripVertical } from "@lucide/solid"
import { preference, remember } from "./preferences"

export function inspectStep(id: number, inspect: (id: number) => void) {
  const inside = document.activeElement?.closest(".property-panel")
  inspect(id)
  onSettled(() => {
    const target = inside ? ".property-scope" : ".run-tabs"
    document.querySelector<HTMLElement>(`${target} [aria-selected=true]`)?.focus({ preventScroll: true })
  })
}

export function StepSheet(p: { close: () => void; children: JSX.Element; label?: string; focus?: string }) {
  let dialog!: HTMLDialogElement
  onSettled(() => {
    const origin = document.activeElement
    dialog.showModal()
    if (p.focus) dialog.querySelector<HTMLElement>(p.focus)?.focus()
    return () => {
      dialog.close()
      if (origin instanceof HTMLElement && origin.isConnected) origin.focus({ preventScroll: true })
    }
  })
  return <dialog ref={dialog} class="step-sheet" aria-label={p.label || "Step inspector"} onCancel={() => p.close()}
    onClick={e => { if (e.target === dialog) p.close() }}>
    {p.children}
  </dialog>
}

export function createInspectorLayout(key: string, initial: number) {
  const [preferred, setPreferred] = createSignal(Number(preference(key)))
  const [space, setSpace] = createSignal(0)
  const compact = createMemo(() => space() < 900)
  const min = 292
  const max = () => Math.min(560, space() - 540)
  const clamp = (width: number) => Math.round(Math.max(min, Math.min(max(), width)))
  const width = () => clamp(preferred() || initial)
  let workspace: HTMLElement
  onSettled(() => {
    workspace ??= document.querySelector("main")!
    const observer = new ResizeObserver(() => setSpace(workspace.clientWidth))
    observer.observe(workspace)
    setSpace(workspace.clientWidth)
    return () => observer.disconnect()
  })
  function save(px = initial) {
    const next = clamp(px)
    setPreferred(next)
    remember(key, String(next))
  }
  let drag: { x: number; width: number } | undefined
  const splitter = () => <div class="inspector-grip" role="separator" aria-label="Inspector width"
    aria-orientation="vertical" tabindex={0} aria-valuemin={min} aria-valuemax={max()} aria-valuenow={width()}
    title="Drag or use the left and right arrow keys to resize. Double-click or press Enter to reset."
    onKeyDown={e => {
      const step = e.shiftKey ? 48 : 16
      if (e.key === "ArrowLeft") save(width() + step)
      else if (e.key === "ArrowRight") save(width() - step)
      else if (e.key === "Home") save(min)
      else if (e.key === "End") save(max())
      else if (e.key === "Enter") save()
      else return
      e.preventDefault()
    }} onDblClick={() => save()}
    onPointerDown={e => {
      if (e.button || !e.isPrimary) return
      e.currentTarget.setPointerCapture(e.pointerId)
      drag = { x: e.clientX, width: width() }
    }}
    onPointerMove={e => {
      if (drag && e.currentTarget.hasPointerCapture(e.pointerId)) setPreferred(clamp(drag.width + drag.x - e.clientX))
    }}
    onLostPointerCapture={() => { if (drag) save(width()); drag = undefined }}><GripVertical /></div>
  return { ref: (el: HTMLElement) => { workspace = el }, space, compact, width, get splitter() { return splitter() } }
}
