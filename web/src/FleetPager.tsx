import { Show } from "solid-js"
import { ChevronRight } from "@lucide/solid"

export const pageSize = 10

export function FleetPager(p: { count: number; start: number; move: (offset: number) => void; subject?: string }) {
  const end = () => Math.min(p.start + pageSize, p.count)
  const page = () => p.subject ? `${p.subject} page` : "page"
  return <div class="fleet-pager">
    <span role="status">{p.count > 0 && `${p.start + 1}–${end()} of `}{p.count}</span>
    <Show when={p.count > pageSize}>
      <button type="button" aria-label={`Previous ${page()}`} disabled={!p.start} onClick={() => p.move(p.start - pageSize)}><ChevronRight style="transform: rotate(180deg)" /></button>
      <button type="button" aria-label={`Next ${page()}`} disabled={end() === p.count} onClick={() => p.move(end())}><ChevronRight /></button>
    </Show>
  </div>
}
