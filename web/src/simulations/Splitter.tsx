import { createSignal } from "solid-js"
import { GripVertical } from "@lucide/solid"

export function Splitter(p: { width: number; resize: (width: number) => void }) {
  const min = 294, max = 480
  const set = (next: number) => p.resize(Math.min(max, Math.max(min, Math.round(next))))
  const [origin, start] = createSignal<number>()
  return <div class="inspector-grip" role="separator" aria-label="Scenario width" aria-orientation="vertical"
    tabindex={0} aria-valuemin={min} aria-valuemax={max} aria-valuenow={p.width}
    title="Drag or use arrow keys to resize. Double-click or press Enter to reset."
    onKeyDown={e => {
      const px = e.shiftKey ? 48 : 16
      if (e.key === "ArrowLeft") set(p.width - px)
      else if (e.key === "ArrowRight") set(p.width + px)
      else if (e.key === "Home") set(min)
      else if (e.key === "End") set(max)
      else if (e.key === "Enter") set(336)
      else return
      e.preventDefault()
    }}
    onDblClick={() => set(336)}
    onPointerDown={e => {
      if (e.button || !e.isPrimary) return
      e.currentTarget.setPointerCapture(e.pointerId)
      start(e.clientX - p.width)
    }}
    onPointerMove={e => {
      if (origin() != null && e.currentTarget.hasPointerCapture(e.pointerId)) set(e.clientX - origin()!)
    }}
    onLostPointerCapture={() => start()}><GripVertical /></div>
}
