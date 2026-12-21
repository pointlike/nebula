import { createMemo, createSignal, For, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { ChevronRight, Play, Search, X } from "@lucide/solid"
import { ShellDialog } from "./ShellDialog"
import { canRun, href, key, title, type Pipeline } from "./catalog"

type Props = {
  pipelines: Pipeline[]
  project?: string
  admin: boolean
  fallback?: JSX.Element
}

export function RunLauncher(p: Props) {
  const allowed = (pipe: Pipeline) => (!p.project || p.project === pipe.project) && canRun(pipe, p.admin)
  const available = createMemo(() => p.pipelines.some(allowed))
  // Reset the picker when navigating between projects or losing launch access.
  const [open, setOpen] = createSignal(() => { p.project; available(); return false })

  return <Show when={available()} fallback={p.fallback}>
    <button class="primary header-action" aria-label="Run pipeline" title="Run pipeline"
      aria-haspopup="dialog" onClick={() => setOpen(true)}><Play /><span>Run pipeline</span></button>
    <Show when={open()}>
      <Picker pipelines={p.pipelines} allowed={allowed} close={() => setOpen(false)} />
    </Show>
  </Show>
}

function Picker(p: { pipelines: Pipeline[]; allowed: (pipe: Pipeline) => boolean; close: () => void }) {
  const [query, search] = createSignal("")
  const matches = createMemo(() => {
    const q = query().trim().toLowerCase()
    const result: Pipeline[] = []
    for (const pipe of p.pipelines) {
      if (!p.allowed(pipe) || (q && !`${key(pipe)} ${title(pipe)}`.toLowerCase().includes(q))) continue
      result.push(pipe)
      if (result.length > 50) break
    }
    return result
  })
  return <ShellDialog labelledBy="launch-title" close={p.close}>
    <div class="shell-finder launch-picker">
      <div class="finder-head"><h2 id="launch-title">Run pipeline</h2>
        <button class="icon" aria-label="Close" onClick={p.close}><X /></button>
      </div>
      <div class="finder-tools"><label class="search"><Search />
        <input autofocus type="search" aria-label="Find a pipeline" placeholder="Find a pipeline…"
          value={query()} onInput={e => search(e.currentTarget.value)}
          onKeyDown={e => {
            if (e.key === "Enter" && matches().length && !e.isComposing) location.hash = href(matches()[0]) + "/run"
          }} />
      </label></div>
      <div class="finder-list">
        <For each={matches().slice(0, 50)} fallback={<p class="missing">No matching pipelines.</p>}>{pipe =>
          <a href={href(pipe) + "/run"}><Play /><div><strong>{key(pipe)}</strong><span>{title(pipe)}</span></div><ChevronRight /></a>
        }</For>
      </div>
      <Show when={matches().length > 50}><p>Showing the first 50. Narrow your search to see more.</p></Show>
    </div>
  </ShellDialog>
}
