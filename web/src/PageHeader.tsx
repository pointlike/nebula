import { createContext, useContext } from "solid-js"
import { Portal, type JSX } from "@solidjs/web"

// Keep controls owned by the active page, including its access checks, form
// state and cleanup. The shell only supplies stable places to display them.
export function createHeaderSlots() {
  const project = document.createElement("div")
  const phase = document.createElement("span")
  const actions = document.createElement("div")
  project.className = "shell-project"
  phase.className = "shell-phase"
  phase.setAttribute("role", "status")
  actions.className = "shell-actions"
  return { project, phase, actions }
}

export const HeaderSlots = createContext<ReturnType<typeof createHeaderSlots>>()

export function HeaderProject(p: { children: JSX.Element }) {
  const slots = useContext(HeaderSlots)
  return <Portal mount={slots.project}>{p.children}</Portal>
}

export function HeaderPhase(p: { children: JSX.Element }) {
  const slots = useContext(HeaderSlots)
  return <Portal mount={slots.phase}>{p.children}</Portal>
}

export function HeaderActions(p: { children: JSX.Element }) {
  const slots = useContext(HeaderSlots)
  return <Portal mount={slots.actions}>{p.children}</Portal>
}
