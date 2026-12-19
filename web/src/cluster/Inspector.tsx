import { onSettled, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { Server, SquareFunction, X } from "@lucide/solid"
import { createInspectorLayout } from "../InspectorLayout"
import { Dialog } from "./ui"

export function Inspector(p: {
  open: string; title: string; agent?: boolean; icon?: typeof Server; close: () => void; children: JSX.Element
  sheetActions?: JSX.Element; widthKey?: string
}) {
  const layout = createInspectorLayout(p.widthKey ?? "nebula.clusterInspectorWidth", 390)
  function Panel() {
    const Glyph = p.icon ?? (p.agent ? Server : SquareFunction)
    let close!: HTMLButtonElement
    onSettled(() => {
      const origin = document.activeElement
      close.focus({ preventScroll: true })
      return () => {
        if (origin instanceof HTMLElement && origin.isConnected) origin.focus({ preventScroll: true })
      }
    })
    return <aside class="inspector cx-inspector" aria-label={p.title} style={{ "--inspector": `${layout.width()}px` }}>
      <header class="cx-inspector-head">
        <span class="glyph"><Glyph /></span>
        <h2 title={p.title}>{p.title}</h2>
        <Show when={layout.compact()}>{p.sheetActions}</Show>
        <button ref={close} class="icon" aria-label="Close inspector" onClick={p.close}><X /></button>
      </header>
      <div class="scroll cx-inspector-body">{p.children}</div>
    </aside>
  }
  return <Show when={layout.space() && p.open} keyed>{_id =>
    <Show when={layout.compact()} fallback={<>{layout.splitter}<Panel /></>}>
      <Dialog class="cx-sheet" label={p.title} close={p.close}><Panel /></Dialog>
    </Show>
  }</Show>
}
