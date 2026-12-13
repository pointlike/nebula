import { createSignal, createUniqueId, onSettled, Show } from "solid-js"
import { ChevronDown, ChevronUp, Maximize, Minimize, X } from "@lucide/solid"

const preference = "nebula.inspectorHeight"

// The originating control leaves the page when a log, artifact or dependency
// opens its step. Keep focus in the run, including jumps to a new page.
export function inspectStep(id: number, inspect: (id: number) => void) {
  inspect(id)
  onSettled(() => document.querySelector<HTMLElement>(".run-toolbar [aria-selected=true]")?.focus({ preventScroll: true }))
}

function readHeight() {
  try {
    const height = Number(localStorage.getItem(preference))
    if (Number.isFinite(height) && height > 0) return height
  } catch { /* Storage is optional. */ }
}

export function createInspectorLayout(close: () => void) {
  const id = createUniqueId()
  const [preferred, setPreferred] = createSignal(readHeight())
  const [space, setSpace] = createSignal(580)
  const [mode, setMode] = createSignal<"split" | "expanded" | "collapsed">("split")
  const min = () => Math.min(196, Math.round(space() * .55))
  const max = () => Math.max(min(), space() - Math.min(120, Math.round(space() * .3)))
  const clamp = (height: number) => Math.round(Math.max(min(), Math.min(max(), height)))
  const height = () => clamp(preferred() ?? Math.max(248, space() * .46))
  let panel!: HTMLElement

  onSettled(() => {
    const workspace = panel.parentElement!
    // Wrapped toolbars, the invocation pager and zoom all change the split.
    const measure = () => {
      let available = workspace.clientHeight
      for (const child of workspace.children) {
        if (child !== panel && child instanceof HTMLElement && child.dataset.part !== "content") available -= child.offsetHeight
      }
      if (available > 0) setSpace(available)
    }
    const observer = new ResizeObserver(measure)
    observer.observe(workspace)
    for (const child of workspace.children) observer.observe(child)
    measure()
    return () => observer.disconnect()
  })

  function save(px?: number) {
    setPreferred(px)
    try {
      if (px == null) localStorage.removeItem(preference)
      else localStorage.setItem(preference, String(px))
    } catch { /* Keep the current split when storage is disabled. */ }
  }
  function key(e: KeyboardEvent) {
    const step = e.shiftKey ? 48 : 16
    if (e.key === "ArrowUp") save(clamp(height() + step))
    else if (e.key === "ArrowDown") save(clamp(height() - step))
    else if (e.key === "Home") save(min())
    else if (e.key === "End") save(max())
    else if (e.key === "Enter") save()
    else return
    e.preventDefault()
    e.stopPropagation()
  }
  let drag: { top: number; height: number } | undefined
  const splitter = <div class="inspector-grip" role="separator" aria-label="Inspector height"
    hidden={mode() !== "split"} aria-orientation="horizontal" aria-controls={id} tabindex={0}
    aria-valuemin={min()} aria-valuemax={max()} aria-valuenow={height()} aria-valuetext={`${height()} pixels`}
    title="Drag or use ↑ and ↓ to resize. Double-click or press Enter to reset."
    onKeyDown={key} onDblClick={() => save()}
    onPointerDown={e => {
      if (e.button || !e.isPrimary) return
      e.currentTarget.setPointerCapture(e.pointerId)
      drag = { top: e.clientY, height: height() }
    }}
    onPointerMove={e => {
      if (drag && e.currentTarget.hasPointerCapture(e.pointerId)) setPreferred(clamp(drag.height + drag.top - e.clientY))
    }}
    onLostPointerCapture={() => { if (drag) save(height()); drag = undefined }} />

  const actions = <div class="inspector-actions">
    <button class="icon" title={mode() === "collapsed" ? "Reopen inspector" : "Collapse inspector"}
      aria-expanded={mode() === "collapsed" ? "false" : "true"} aria-controls={id} onClick={() => setMode(mode() === "collapsed" ? "split" : "collapsed")}>
      <Show when={mode() === "collapsed"} fallback={<ChevronDown />}><ChevronUp /></Show>
    </button>
    <button class="icon" title={mode() === "expanded" ? "Restore inspector" : "Expand inspector"}
      aria-pressed={mode() === "expanded" ? "true" : "false"} onClick={() => setMode(mode() === "expanded" ? "split" : "expanded")}>
      <Show when={mode() === "expanded"} fallback={<Maximize />}><Minimize /></Show>
    </button>
    <button class="icon" title="Close inspector" onClick={close}><X /></button>
  </div>
  return { ref: (el: HTMLElement) => { panel = el }, id, mode, height, splitter, actions }
}
