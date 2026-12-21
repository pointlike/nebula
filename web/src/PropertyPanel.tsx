import { createEffect, createUniqueId, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { X } from "@lucide/solid"
import { StepSheet } from "./InspectorLayout"
import "./propertyPanel.css"

export type PropertyScope = "run" | "step"
type Props = {
  scope: PropertyScope; change: (scope: PropertyScope) => void; step?: number
  compact: boolean; close: () => void; children: JSX.Element
}

export function PropertyPanel(p: Props) {
  const id = createUniqueId()

  function move(e: KeyboardEvent) {
    if (e.altKey || e.ctrlKey || e.metaKey || e.isComposing || !p.step) return
    let next: PropertyScope
    if (e.key === "Home") next = "run"
    else if (e.key === "End") next = "step"
    else if (e.key === "ArrowLeft" || e.key === "ArrowRight") next = p.scope === "run" ? "step" : "run"
    else return
    e.preventDefault()
    document.getElementById(`${id}-${next}`)?.focus({ preventScroll: true })
    p.change(next)
  }

  const tab = (scope: PropertyScope, label: string) =>
    <button type="button" role="tab" id={`${id}-${scope}`} aria-controls={id} disabled={scope === "step" && !p.step}
      aria-selected={p.scope === scope ? "true" : "false"} tabindex={p.scope === scope ? 0 : -1}
      onClick={() => p.change(scope)}>{label}</button>

  function contents() {
    let body!: HTMLDivElement
    createEffect(() => p.scope === "step" ? p.step : "run", () => { body.scrollTop = 0 })
    return <>
      <div class="property-toolbar">
        <div class="property-scope" role="tablist" aria-label="Properties" onKeyDown={move}>
          {tab("run", "Run")}{tab("step", "Step")}
        </div>
        <button type="button" class="icon property-close" title="Close properties" aria-label="Close properties" onClick={p.close}><X /></button>
      </div>
      <div ref={body} class="property-body" id={id} role="tabpanel" aria-labelledby={`${id}-${p.scope}`} tabindex={0}>
        {p.children}
      </div>
    </>
  }

  return <Show when={p.compact} fallback={<aside class="property-panel" aria-label="Properties">{contents()}</aside>}>
    <StepSheet label="Properties" close={p.close} focus=".property-scope [aria-selected=true]">
      <div class="property-panel">{contents()}</div>
    </StepSheet>
  </Show>
}
