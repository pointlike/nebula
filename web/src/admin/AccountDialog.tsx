import type { JSX } from "@solidjs/web"
import { Show } from "solid-js"
import { X } from "@lucide/solid"
import { Dialog } from "../cluster/ui"

export function AccountDialog(p: {
  title: string; close?: () => void; busy?: boolean; children: JSX.Element
}) {
  return <Dialog class="cx-modal ac-modal" label={p.title} close={() => p.close?.()} busy={p.busy || !p.close}>
    <section>
      <header class="finder-head">
        <h2>{p.title}</h2>
        <Show when={p.close}><button type="button" class="icon" aria-label="Close dialog" disabled={p.busy} onClick={p.close}><X /></button></Show>
      </header>
      {p.children}
    </section>
  </Dialog>
}
