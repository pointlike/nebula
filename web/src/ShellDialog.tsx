import { onSettled } from "solid-js"
import type { JSX } from "@solidjs/web"

export function ShellDialog(p: { drawer?: boolean; labelledBy?: string; close: () => void; children: JSX.Element }) {
  let dialog!: HTMLDialogElement
  onSettled(() => {
    const origin = document.activeElement
    dialog.showModal()
    if (p.drawer) dialog.querySelector<HTMLElement>("[aria-current]")?.focus()
    return () => {
      dialog.close()
      if (origin instanceof HTMLElement && origin.isConnected) origin.focus({ preventScroll: true })
    }
  })
  return <dialog ref={dialog} class={p.drawer ? "shell-dialog shell-drawer" : "shell-dialog"}
    aria-label={p.drawer ? "Navigation" : undefined} aria-labelledby={p.labelledBy}
    onCancel={p.close} onClick={e => { if (e.target === dialog) p.close() }}>
    {p.children}
  </dialog>
}
