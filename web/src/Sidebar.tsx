import { createEffect, createMemo, createSignal, createUniqueId, For, Show } from "solid-js"
import {
  ArrowLeft, Check, ChevronDown, ChevronLeft, ChevronRight, ChevronsUpDown, Database,
  Keyboard, LayoutGrid, LogOut, PanelLeftClose, PanelLeftOpen, Search, Server, ShieldHouse, X, Zap,
} from "@lucide/solid"
import { createAction } from "./model"
import { projectColor } from "./ProjectIcon"
import type { Destination } from "./Navigation"
import { modifier } from "./keyboard"
import { preference, remember } from "./preferences"
import { projectHref } from "./navRoutes"
import { signOut, type Me } from "./session"
import "./sidebar.css"

type Props = {
  pages: Destination[]; page?: Destination; hash: string; projects: string[]; project?: string
  me?: Me; context: string; mobile: boolean; compact: boolean; settings: boolean; back: string
  close: () => void; toggle: () => void; search: () => void; shortcuts: () => void
}

const workspaceMenu = ["@access/settings", "@access/accounts", "@access/grants", "@appearance"]
const primary = ["@overview", "@pipelines", "@runs"]
const groups = [{ name: "Automation", icon: Zap }, { name: "Infrastructure", icon: Server }] as const

// Keep explicit disclosure choices when the drawer remounts. A deep link
// reveals its branch without overwriting the user's choice.
function createDisclosure(name: string, activeHash: () => string | undefined) {
  const key = "sidebar." + name
  const initial = preference(key) ?? (name === "Projects" ? "open" : "closed")
  const [open, setOpen] = createSignal<boolean>((prev = initial === "open") => activeHash() !== undefined || prev)
  function toggle() {
    const next = !open()
    remember(key, next ? "open" : "closed")
    setOpen(next)
  }
  const current = () => !open() && activeHash() !== undefined ? "location" : undefined
  return { open, toggle, current }
}

function plainClick(e: MouseEvent) {
  return !e.defaultPrevented && !e.ctrlKey && !e.metaKey && !e.shiftKey && !e.altKey
}

function menuKeys(e: KeyboardEvent) {
  if (!["ArrowDown", "ArrowUp", "Home", "End"].includes(e.key)) return
  e.preventDefault()
  const items = [...(e.currentTarget as HTMLElement).querySelectorAll<HTMLElement>("a, button:enabled")]
  const i = items.indexOf(e.target as HTMLElement)
  const next = e.key === "Home" ? 0 : e.key === "End" ? items.length - 1 : i + (e.key === "ArrowDown" ? 1 : -1)
  items.at(next % items.length)?.focus()
}

function SignOut() {
  const action = createAction()
  return <>
    <button class="sb-item sb-signout" aria-disabled={action.busy() ? "true" : undefined} onClick={() => action.run(signOut)}>
      <LogOut />{action.busy() ? "Signing out…" : "Sign out"}
    </button>
    <Show when={action.error()}><p role="alert" class="error">{action.error()}</p></Show>
  </>
}

function Menu(p: Pick<Props, "me" | "context" | "pages" | "shortcuts" | "compact"> & { account?: boolean }) {
  const id = createUniqueId()
  const [open, setOpen] = createSignal(false)
  const links = createMemo(() => p.account ? p.pages.filter(item => item.group === "Account") :
    p.pages.filter(item => workspaceMenu.includes(item.path))
      .sort((a, b) => workspaceMenu.indexOf(a.path) - workspaceMenu.indexOf(b.path)))
  const name = () => !p.me ? "Local history" : p.me.managed ? p.me.name : "Trusted local"
  const status = () => !p.me ? p.context : !p.me.managed ? "Sign-in disabled" : p.me.admin ? "Administrator" : "Member"
  let menu!: HTMLElement

  return <>
    <button class={p.account ? "sb-account" : "sb-brand"} popovertarget={id} aria-controls={id}
      aria-expanded={open() ? "true" : "false"} aria-label={p.account ? `${name()}, account menu` : "Nebula, workspace menu"}
      title={p.account && !p.compact ? `${name()} · ${p.context}` : undefined}>
      <Show when={p.account} fallback={<>
        <img src="/nebula.svg" alt="" />
        <Show when={!p.compact}>Nebula<ChevronDown /></Show>
      </>}>
        <span class="sb-avatar" aria-hidden="true">
          <Show when={p.me} fallback={<Database />}>
            <Show when={p.me?.managed} fallback={<ShieldHouse />}>{name().split(":").at(-1)?.[0]?.toUpperCase()}</Show>
          </Show>
        </span>
        <Show when={!p.compact}>
          <span class="sb-identity"><strong>{name()}</strong><Show when={status() !== name()}><span>{status()}</span></Show></span>
          <ChevronsUpDown />
        </Show>
      </Show>
    </button>
    <nav ref={menu} id={id} popover="auto" class="sb-popup sb-menu" aria-label={p.account ? "Account" : "Workspace menu"}
      onBeforeToggle={e => setOpen(e.newState === "open")} onKeyDown={menuKeys}>
      <Show when={p.account}><div class="sb-identity"><strong>{name()}</strong>
        <Show when={p.context !== name()}><span>{p.context}</span></Show>
      </div></Show>
      <For each={links()}>{(item, i) =>
        <a class="sb-item" href={"#" + item.path} autofocus={i() === 0}>
          <item.icon />{item.path === "@access/settings" ? "Workspace settings" : item.name}
        </a>
      }</For>
      <Show when={!p.account}>
        <button class="sb-item" aria-haspopup="dialog" onClick={() => { menu.hidePopover(); p.shortcuts() }}>
          <Keyboard />Keyboard shortcuts<kbd>?</kbd>
        </button>
      </Show>
      <Show when={p.account && p.me?.session}><SignOut /></Show>
    </nav>
  </>
}

function Mark(p: { project: string; initials?: boolean }) {
  return <span class="sb-mark" aria-hidden="true" style={{ "--mark": projectColor(p.project) }}>
    {p.initials && p.project.slice(0, 2).toUpperCase()}
  </span>
}

const pageSize = 32
function ProjectPicker(p: Pick<Props, "projects" | "project" | "compact"> & { choose: (project: string) => void }) {
  const id = createUniqueId()
  const [open, setOpen] = createSignal(false)
  const [query, setQuery] = createSignal("")
  const results = createMemo(() => {
    if (!open()) return []
    const term = query().trim().toLowerCase()
    return term ? p.projects.filter(name => name.toLowerCase().includes(term)) : p.projects
  })
  const [cursor, setCursor] = createSignal(() => { results(); return 0 })
  const start = createMemo(() => cursor() - cursor() % pageSize)
  const rows = createMemo(() => results().slice(start(), start() + pageSize))
  let input!: HTMLInputElement
  let list!: HTMLDivElement

  function move(i: number) {
    input.focus({ preventScroll: true })
    setCursor(i)
  }
  function navigate(e: KeyboardEvent) {
    if (e.isComposing || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return
    const n = results().length
    if (!n) return
    if (e.key === "Enter") {
      e.preventDefault()
      list.querySelector<HTMLAnchorElement>("[aria-selected=true]")?.click()
    }
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return
    e.preventDefault()
    move((cursor() + (e.key === "ArrowDown" ? 1 : -1) + n) % n)
  }
  createEffect(() => [rows(), cursor()] as const, ([, i]) => {
    list.children[i % pageSize]?.scrollIntoView({ block: "nearest" })
  })

  return <>
    <button class="sb-item sb-all" popovertarget={id} aria-controls={id} aria-label="All projects" aria-expanded={open() ? "true" : "false"}>
      <LayoutGrid /><Show when={!p.compact}>All projects<span aria-hidden="true">{p.projects.length}</span></Show>
    </button>
    <div id={id} class="sb-popup sb-picker" popover="auto" onBeforeToggle={e => {
      setOpen(e.newState === "open")
      setQuery("")
    }}>
      <label><Search /><input ref={input} autofocus autocomplete="off" spellcheck={false} role="combobox"
        aria-label="Search projects" placeholder="Search projects…" aria-controls={`${id}-list`}
        aria-expanded="true" aria-autocomplete="list" aria-activedescendant={results().length ? `${id}-${cursor()}` : undefined}
        value={query()} onInput={e => setQuery(e.currentTarget.value)} onKeyDown={navigate} /></label>
      <div id={`${id}-list`} ref={list} role="listbox" aria-label="Projects">
        <For each={rows()}>{(project, i) => {
          const index = () => start() + i()
          return <a class="sb-item" role="option" id={`${id}-${index()}`} tabindex={-1}
            href={projectHref("@overview", project)} title={project} aria-selected={cursor() === index() ? "true" : "false"}
            aria-setsize={results().length} aria-posinset={index() + 1} onPointerMove={() => setCursor(index())}
            onMouseDown={e => e.preventDefault()} onClick={e => { if (plainClick(e)) p.choose(project) }}>
            <Mark project={project} /><span class="sb-label">{project}</span><Show when={p.project === project}><Check /></Show>
          </a>
        }}</For>
      </div>
      <Show when={!results().length}><p role="status">No matching projects</p></Show>
      <Show when={results().length > pageSize}>
        <div class="sb-pager">
          <button aria-label="Previous projects" disabled={!start()} onClick={() => move(start() - pageSize)}><ChevronLeft /></button>
          <span>{start() + 1}–{start() + rows().length} of {results().length}</span>
          <button aria-label="Next projects" disabled={start() + pageSize >= results().length}
            onClick={() => move(start() + pageSize)}><ChevronRight /></button>
        </div>
      </Show>
    </div>
  </>
}

type LinkProps = { items: Destination[]; active?: Destination; project?: string }
function Links(p: LinkProps & { nested?: boolean; compact?: boolean }) {
  return <For each={p.items}>{item => {
    const automation = p.project && item.path === "@triggers"
    return <a class="sb-item" href={projectHref(item.path, p.project)} aria-label={p.compact ? item.name : undefined}
      aria-current={p.active?.path === item.path ? "page" : automation && p.active?.path === "@sources" ? "location" : undefined}>
      <Show when={!p.nested}><item.icon /></Show>
      <Show when={!p.compact}>{automation ? "Automation" : item.name}</Show>
    </a>
  }}</For>
}

// Compact groups open beside their button without changing the full sidebar's disclosures.
function Flyout(p: LinkProps & { name: string; icon?: Destination["icon"] }) {
  const id = createUniqueId()
  const [open, setOpen] = createSignal(false)
  let trigger!: HTMLButtonElement
  return <>
    <button ref={trigger} class="sb-item" popovertarget={id} aria-controls={id} aria-label={p.name}
      aria-current={p.active ? "location" : undefined} aria-expanded={open() ? "true" : "false"}>
      <Show when={p.icon} keyed fallback={<Mark project={p.name} initials />}>{Icon => <Icon />}</Show>
    </button>
    <nav id={id} class="sb-popup sb-flyout" popover="auto" aria-label={p.name} onKeyDown={menuKeys}
      onBeforeToggle={e => {
        setOpen(e.newState === "open")
        if (e.newState === "open") e.currentTarget.style.setProperty("--trigger-top", `${trigger.getBoundingClientRect().top}px`)
      }}
      onToggle={e => {
        if (e.newState !== "open") return
        const menu = e.currentTarget
        const link = menu.querySelector<HTMLElement>("[aria-current]") ?? menu.querySelector("a")
        link?.focus()
      }}>
      <Show when={open()}>
        <strong>{p.name}</strong>
        <Links items={p.items} project={p.project} active={p.active} />
      </Show>
    </nav>
  </>
}

const projectLimit = 4
function Projects(p: Props) {
  const { open, toggle, current } = createDisclosure("Projects", () => p.project ? p.hash : undefined)
  const [expanded, expand] = createSignal(() => { p.hash; return p.project })
  const shown = createMemo(() => {
    const first = p.projects.slice(0, projectLimit)
    if (p.project && !first.includes(p.project)) first[projectLimit - 1] = p.project
    return first
  })
  const links = createMemo(() => p.pages.filter(item => primary.includes(item.path) || item.path === "@triggers"))
  return <nav aria-label="Projects">
    <Show when={!p.compact}>
      <h2><button class="sb-projects" aria-expanded={open() ? "true" : "false"} onClick={toggle}
        aria-current={current()}>Projects<ChevronRight /></button></h2>
    </Show>
    <Show when={p.compact || open()}>
      <For each={shown()}>{project => {
        const active = () => p.project === project
        const revealed = () => expanded() === project
        return <Show when={!p.compact} fallback={
          <Flyout name={project} project={project} items={links()} active={active() ? p.page : undefined} />
        }>
          <div class="sb-pair" data-scope={active() ? "" : undefined}>
            <a class="sb-item" href={projectHref("@overview", project)} title={project}
              aria-current={active() && !revealed() ? "location" : undefined} onClick={e => { if (plainClick(e)) expand(project) }}>
              <Mark project={project} /><span class="sb-label">{project}</span>
            </a>
            <button class="sb-side" aria-label={`${revealed() ? "Collapse" : "Expand"} ${project}`}
              aria-expanded={revealed() ? "true" : "false"} onClick={() => expand(revealed() ? undefined : project)}>
              <ChevronRight />
            </button>
          </div>
          <Show when={revealed()}>
            <div class="sb-children" role="group" aria-label={project}>
              <Links items={links()} active={active() ? p.page : undefined} project={project} nested />
            </div>
          </Show>
        </Show>
      }}</For>
      <Show when={p.projects.length > projectLimit}><ProjectPicker {...p} choose={expand} /></Show>
    </Show>
  </nav>
}

function Workspace(p: Props) {
  const active = () => p.project ? undefined : p.page
  const main = createMemo(() => p.pages.filter(item => primary.includes(item.path)))
  const other = createMemo(() => p.pages.filter(item => item.group === "Workspace" && !primary.includes(item.path)))
  const sections = createMemo(() => groups.filter(g => p.pages.some(item => item.group === g.name)))
  return <>
    <nav aria-label="Main"><Links items={main()} active={active()} compact={p.compact} /></nav>
    <Show when={p.projects.length && main().some(item => item.path === "@overview")}><Projects {...p} /></Show>
    <Show when={other().length || sections().length}>
      <nav aria-label="Workspace">
        <Show when={!p.compact}><h2>Workspace</h2></Show>
        <Links items={other()} active={active()} compact={p.compact} />
        <For each={sections()}>{group => {
          const links = createMemo(() => p.pages.filter(item => item.group === group.name))
          const { open, toggle, current } = createDisclosure(group.name, () => active()?.group === group.name ? p.hash : undefined)
          return <Show when={!p.compact} fallback={
            <Flyout name={group.name} icon={group.icon} items={links()} active={active()?.group === group.name ? active() : undefined} />
          }>
            <button class="sb-item sb-group" aria-expanded={open() ? "true" : "false"} onClick={toggle} aria-current={current()}>
              <group.icon />{group.name}<ChevronRight />
            </button>
            <Show when={open()}>
              <div class="sb-children" role="group" aria-label={group.name}>
                <Links items={links()} active={active()} nested />
              </div>
            </Show>
          </Show>
        }}</For>
      </nav>
    </Show>
  </>
}

function Settings(p: Props) {
  return <For each={["Administration", "Account"]}>{group => {
    const label = group === "Administration" ? "Workspace" : group
    const links = createMemo(() => p.pages.filter(item => item.group === group))
    return <Show when={links().length}>
      <nav aria-label={`${label} settings`}>
        <Show when={!p.compact}><h2>{label}</h2></Show>
        <Links items={links()} active={p.page} compact={p.compact} />
      </nav>
    </Show>
  }}</For>
}

export function Sidebar(p: Props) {
  let sidebar!: HTMLElement
  let scroll!: HTMLDivElement
  let restoreFocus = false
  const toggleLabel = () => p.mobile ? "Close navigation" : p.compact ? "Expand sidebar" : "Collapse sidebar"
  const popup = () => sidebar.querySelector<HTMLElement>(":popover-open")
  createEffect(() => p.hash, () => { popup()?.hidePopover() })
  createEffect(() => [p.hash, p.page, p.project, p.compact], () => {
    const active = scroll.querySelector<HTMLElement>("[aria-current]")
    if (restoreFocus) active?.focus({ preventScroll: true })
    restoreFocus = false
    active?.scrollIntoView({ block: "nearest" })
  })

  return <aside ref={sidebar} class="shell-sidebar" data-compact={p.compact ? "" : undefined} aria-label="Navigation" onClick={e => {
    if (!(e.target instanceof Element) || !e.target.closest("a") || !plainClick(e)) return
    // The trigger disappears when entering or leaving the settings navigation.
    restoreFocus = !!e.target.closest(".sb-menu, .sb-back")
    popup()?.hidePopover()
    p.close()
  }} onKeyDown={e => {
    if (e.key !== "Escape" || e.isComposing) return
    const menu = popup()
    if (!menu) return
    e.preventDefault()
    e.stopPropagation()
    menu.hidePopover()
  }} onFocusOut={e => {
    const menu = popup()
    const next = e.relatedTarget
    if (!menu || !(next instanceof Node) || menu.contains(next)) return
    if (next instanceof HTMLButtonElement && next.popoverTargetElement === menu) return
    menu.hidePopover()
  }}>
    <div class="sb-top">
      <Show when={p.settings} fallback={<Menu {...p} />}>
        <a class="sb-back" href={p.back} aria-label="Back to workspace"><ArrowLeft /><Show when={!p.compact}>Back to workspace</Show></a>
      </Show>
      <button class="sb-collapse" aria-label={toggleLabel()} aria-keyshortcuts="Control+b Meta+b"
        title={p.compact ? undefined : p.mobile ? toggleLabel() : `${toggleLabel()} (${modifier} B)`} onClick={p.toggle}>
        {p.mobile ? <X /> : p.compact ? <PanelLeftOpen /> : <PanelLeftClose />}
      </button>
    </div>
    <Show when={!p.settings}>
      <button class="sb-search" aria-label="Search" aria-haspopup="dialog" aria-keyshortcuts="Control+k Meta+k /" onClick={p.search}>
        <Search /><Show when={!p.compact}>Search<kbd aria-hidden="true">{modifier} K</kbd></Show>
      </button>
    </Show>
    <div class="sb-scroll" ref={scroll}>
      <Show when={p.settings} fallback={<Workspace {...p} />}><Settings {...p} /></Show>
    </div>
    <Show when={!p.settings}><div class="sb-bottom"><Menu {...p} account /></div></Show>
  </aside>
}
