import { createEffect, createMemo, createSignal, createUniqueId, For, onSettled, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { ChevronDown } from "@lucide/solid"
import { overflowStart } from "./runViewOverflow"

export type RunViewName = "Developer" | "Graph" | "Timeline" | "Steps" | "Lineage" | "Logs" | "Artifacts"
export type RunViewsState = {
  value: RunViewName; change: (name: RunViewName) => void; selected?: number
  lineage?: "Lineage" | "Related runs"
}

// Keep the tab targets in the document. Only mount a view on first use,
// and unmount hidden consoles so only the active one owns shortcuts.
export function RunPanel(p: { name: RunViewName; current: RunViewName; keep?: boolean; class?: string; children: JSX.Element }) {
  const active = () => p.name === p.current
  const mounted = createMemo<boolean>(visited => active() || !!(visited && p.keep))
  return <section id={`run-panel-${p.name}`} role="tabpanel" aria-labelledby={`run-tab-${p.name}`}
    class={p.class ? "run-panel " + p.class : "run-panel"} hidden={!active()} tabindex={0}>
    <Show when={mounted()}>{p.children}</Show>
  </section>
}

function navigate(e: KeyboardEvent) {
  if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(e.key)) return
  e.preventDefault()
  const items = [...(e.currentTarget as HTMLElement).querySelectorAll("button")]
  const index = items.indexOf(e.target as HTMLButtonElement)
  const next = e.key === "Home" ? 0 : e.key === "End" ? -1 : index + (e.key === "ArrowDown" ? 1 : -1)
  items.at(next % items.length)?.focus()
}

export function RunViews(p: { views: RunViewsState; logs: boolean; artifacts: boolean }) {
  const menu = createUniqueId()
  const current = createMemo(() => p.views.value)
  const lineage = createMemo(() => p.views.lineage)
  const names = createMemo(() => {
    const list: RunViewName[] = ["Developer", "Graph", "Timeline", "Steps"]
    if (lineage()) list.push("Lineage")
    if (p.logs) list.push("Logs")
    if (p.artifacts) list.push("Artifacts")
    return list
  })
  const label = (name: RunViewName) => name === "Logs" ? "All logs" : name === "Lineage" ? lineage() : name
  let host!: HTMLDivElement, tabs!: HTMLDivElement, more!: HTMLButtonElement, popup!: HTMLElement
  const [first, setFirst] = createSignal(0)
  const overflow = createMemo(() => names().slice(first()).filter(name => name !== current()))
  const focusTab = () => tabs.querySelector<HTMLButtonElement>("[aria-selected=true]")?.focus({ preventScroll: true })

  // Hidden buttons keep their intrinsic widths. Observe font and label
  // changes as well as available space, publishing only a changed cutoff.
  function measure() {
    const width = (el: Element) => el.getBoundingClientRect().width
    const gap = (el: Element) => parseFloat(getComputedStyle(el).columnGap)
    const buttons = [...tabs.children]
    const selected = buttons.findIndex(button => button.getAttribute("aria-selected") === "true")
    if (selected < 0) return
    const cutoff = overflowStart(buttons.map(width), selected, width(host), width(more) + gap(host), gap(tabs))
    if (cutoff === buttons.length && (more === document.activeElement || popup.matches(":popover-open"))) {
      popup.hidePopover()
      focusTab()
    }
    setFirst(cutoff)
  }
  createEffect(names, () => {
    const observer = new ResizeObserver(measure)
    for (const el of [host, more, ...tabs.children]) observer.observe(el)
    return () => observer.disconnect()
  })

  // A resize or permission change can remove the focused item while More stays open.
  createEffect(overflow, () => {
    if (popup.matches(":popover-open") && document.activeElement === document.body) {
      popup.querySelector("button")?.focus()
    }
  })

  // Logs enters and leaves through hashchange. Move focus only after the
  // selected tab has actually changed, unless the user has moved elsewhere.
  createEffect(current, (_, previous) => {
    if (!previous) return
    onSettled(() => {
      measure()
      if (host.contains(document.activeElement) || document.activeElement === document.body) focusTab()
    })
  })
  function choose(name: RunViewName) {
    if (popup.matches(":popover-open")) popup.hidePopover()
    if (name !== current()) p.views.change(name)
  }
  function move(e: KeyboardEvent) {
    if (e.altKey || e.ctrlKey || e.metaKey || e.isComposing) return
    const list = names(), i = list.indexOf(current())
    let index: number
    if (e.key === "ArrowLeft") index = (i + list.length - 1) % list.length
    else if (e.key === "ArrowRight") index = (i + 1) % list.length
    else if (e.key === "Home") index = 0
    else if (e.key === "End") index = list.length - 1
    else return
    e.preventDefault()
    choose(list[index])
  }
  return <div class="run-views" ref={host} onFocusOut={e => {
    const next = e.relatedTarget
    if (next instanceof Node && next !== more && !popup.contains(next) && popup.matches(":popover-open")) popup.hidePopover()
  }}>
    <div class="run-tabs" role="tablist" aria-label="Run views" ref={tabs} onKeyDown={move}>
      <For each={names()}>{name =>
        <button role="tab" id={`run-tab-${name}`} aria-controls={`run-panel-${name}`}
          inert={overflow().includes(name)}
          aria-selected={name === current() ? "true" : "false"} tabindex={name === current() ? 0 : -1}
          onClick={() => choose(name)}>{label(name)}</button>
      }</For>
    </div>
    <button class="run-more" ref={more} inert={!overflow().length} popovertarget={menu} aria-controls={menu}
      aria-label="More views" title="More views" onKeyDown={e => {
        if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return
        e.preventDefault()
        if (!popup.matches(":popover-open")) more.click()
        popup.querySelector<HTMLButtonElement>(e.key === "ArrowDown" ? "button:first-child" : "button:last-child")?.focus()
      }}><span>More</span><ChevronDown /></button>
    <nav ref={popup} id={menu} class="run-views-menu" aria-label="More views" popover="auto" onKeyDown={navigate}>
      <For each={overflow()}>{(name, i) =>
        <button autofocus={i() === 0} onClick={() => choose(name)}>{label(name)}</button>
      }</For>
    </nav>
  </div>
}
