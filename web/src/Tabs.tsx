import { createContext, createMemo, createUniqueId, Show, useContext, type Accessor } from "solid-js"
import type { JSX } from "@solidjs/web"
import { normalizeProps, useMachine, type PropTypes } from "@zag-js/solid"
import * as tabs from "@zag-js/tabs"

// Use Ark's tab machine directly: its Solid 1 wrapper cannot share Solid 2's
// ownership tree. Keep visited panels mounted unless explicitly opted out.
type Panel = { class?: string; children: JSX.Element }
type Group = Panel & {
  value?: string
  defaultValue?: string
  onValueChange?: (event: { value: string }) => void
  unmountOnExit?: boolean
}
const Context = createContext<{ api: Accessor<tabs.Api<PropTypes>>; group: Group }>()

function Root(p: Group) {
  const id = createUniqueId()
  const service = useMachine(tabs.machine, () => ({
    id, value: p.value, defaultValue: p.defaultValue,
    onValueChange({ value }) { if (value !== null) p.onValueChange?.({ value }) },
  }))
  const api = createMemo(() => tabs.connect(service, normalizeProps))
  return <Context value={{ api, group: p }}>
    <div {...api().getRootProps()} class={p.class}>{p.children}</div>
  </Context>
}

function List(p: Panel & { "aria-label"?: string }) {
  const { api } = useContext(Context)
  return <div {...api().getListProps()} data-part="list" aria-label={p["aria-label"]}>{p.children}</div>
}

function Trigger(p: Panel & { value: string; ref?: (el: HTMLButtonElement) => void }) {
  const { api } = useContext(Context)
  return <button {...api().getTriggerProps({ value: p.value })} data-part="trigger" ref={p.ref}>{p.children}</button>
}

function Content(p: Panel & { value: string; unmountOnExit?: boolean }) {
  const { api, group } = useContext(Context)
  const mounted = createMemo<boolean>(visited => api().value === p.value || (!!visited && !p.unmountOnExit && !group.unmountOnExit))
  return <Show when={mounted()}>
    <div {...api().getContentProps({ value: p.value })} data-part="content" class={p.class}>{p.children}</div>
  </Show>
}

export const Tabs = { Root, List, Trigger, Content }
