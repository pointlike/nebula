import { createEffect, createMemo, createSignal, createUniqueId, For, onSettled, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import {
  Bot, Box, Boxes, ChartSpline, ChevronDown, ChevronRight, ChevronsUpDown, Circle, CirclePause, CircleUserRound, Command,
  Database, FlaskConical, HardDrive, History, KeyRound, LayoutDashboard, ListOrdered, LockKeyhole,
  Layers3, LogOut, Menu, MonitorSmartphone, Moon, PanelLeft, Radio, ScrollText, Search, Server, Settings,
  ShieldCheck, ShieldHouse, ShieldUser, SquareDashed, Sun, UserRound, UsersRound, Workflow, X, Zap,
} from "@lucide/solid"
import { permissionViews, settingsViews } from "./admin/routes"
import { href, key, type Catalog } from "./catalog"
import { CopyButton, createAction, dateTime, runHref, runPhase, RunStart, Status, type Run } from "./model"
import { runLabel } from "./RunPhase"
import type { Feed } from "./history"
import { signOut, type Me } from "./session"
import { ownsKeyboard } from "./keyboard"
import { Finder } from "./Finder"
import { queueHref, type Queue } from "./cluster/types"

const routes = [
  { group: "Workspace", path: "@overview", name: "Overview", icon: LayoutDashboard, needs: "coordinator" },
  { group: "Workspace", path: "@pipelines", name: "Pipelines", icon: Workflow, needs: "coordinator" },
  { group: "Workspace", path: "@runs", name: "Runs", icon: History, needs: "history" },
  { group: "Workspace", path: "@insights", name: "Insights", icon: ChartSpline, needs: "reports" },
  { group: "Workspace", path: "@simulations", name: "Simulations", icon: FlaskConical, needs: "simulate" },

  { group: "Automation", path: "@triggers", name: "Triggers", icon: Zap, needs: "admin" },
  { group: "Automation", path: "@sources", name: "Sources", icon: Radio, needs: "admin" },

  { group: "Infrastructure", path: "@cluster", name: "Agents", icon: Server, needs: "admin" },
  { group: "Infrastructure", path: "@access/agents", name: "Agents", icon: Server, needs: "scoped" },
  { group: "Infrastructure", path: "@pools", name: "Worker pools", icon: Boxes, needs: "admin" },
  { group: "Infrastructure", path: "@cluster/queues", name: "Queues", icon: ListOrdered, needs: "admin" },
  { group: "Infrastructure", path: "@storage", name: "Storage", icon: HardDrive, needs: "reports", views: [
    { id: "pipelines", name: "Storage by pipeline", icon: Workflow },
    { id: "cleanup", name: "Cleanup simulator", icon: FlaskConical },
  ] },

  { group: "Administration", path: "@access/accounts", name: "Users", icon: UserRound, needs: "manage" },
  { group: "Administration", path: "@access/teams", name: "Teams", icon: UsersRound, needs: "manage" },
  { group: "Administration", path: "@access/grants", name: "Permissions", icon: ShieldCheck, needs: "manage", views: permissionViews },
  { group: "Administration", path: "@access/boundaries", name: "Execution boundaries", icon: SquareDashed, needs: "manage", parent: "@access/grants" },
  { group: "Administration", path: "@access/services", name: "Service accounts", icon: Bot, needs: "manage" },
  { group: "Administration", path: "@access/tokens?all", name: "All tokens and sessions", icon: KeyRound, needs: "manage", parent: "@access/accounts" },
  { group: "Administration", path: "@resources", name: "Secrets & resources", icon: LockKeyhole, needs: "admin" },
  { group: "Administration", path: "@access/audit", name: "Audit log", icon: ScrollText, needs: "admin" },
  { group: "Administration", path: "@access/settings", name: "Settings", icon: Settings, needs: "admin", views: settingsViews },

  { group: "Account", path: "@access", name: "My profile", icon: CircleUserRound, needs: "account" },
  { group: "Account", path: "@access/password", name: "Change password", icon: LockKeyhole, needs: "password" },
  { group: "Account", path: "@access/sessions", name: "Sessions", icon: MonitorSmartphone, needs: "personal" },
  { group: "Account", path: "@access/tokens", name: "API tokens", icon: KeyRound, needs: "personal" },
  { group: "Account", path: "@access/setup", name: "Enable sign-in", icon: ShieldUser, needs: "local" },
] as const
export type Destination = typeof routes[number] & { parent?: string }
const groups = [...new Set(routes.map(item => item.group))].filter(name => name !== "Account")

// The sidebar, account menu and palette share the same permitted route objects.
export function destinations(feed: Feed, admin: boolean, me?: Me): Destination[] {
  const reports = feed.ready && !feed.runner
  const personal = me?.managed && !!me.name && !me.name.startsWith("system:")
  const allowed = {
    history: true, coordinator: feed.coordinator, reports,
    simulate: reports && (!feed.coordinator || admin), admin, manage: admin && me?.managed,
    scoped: feed.coordinator && !admin && !!me, account: !!me, local: me && !me.managed,
    personal, password: personal && me.hasPassword && me.session,
  }
  return routes.filter(item => allowed[item.needs])
}

export function currentDestination(pages: Destination[], hash: string, section: string): Destination | undefined {
  // Run IDs and pipeline detail paths belong to their section. Only these
  // two sections have separately permissioned destinations below the root.
  let path = section
  if (section === "@access" || section === "@cluster") {
    const [route, query] = hash.split("?", 2)
    const child = route.split("/", 2)[1]
    if (child) path += "/" + child
    if (path === "@access/me") path = "@access"
    if (path === "@access/agents") return pages.find(item => item.path === path || item.path === "@cluster")
    if (path === "@access/tokens" && query && new URLSearchParams(query).has("all")) path += "?all"
  }
  return pages.find(item => item.path === path)
}

export function preference(key: string) {
  try { return localStorage.getItem(key) } catch { return null }
}

function remember(key: string, value: string) {
  try { localStorage.setItem(key, value) } catch { /* Storage may be disabled. */ }
}

type Props = {
  feed: Feed; me?: Me; catalog?: Catalog; hash: string; now: number
  pages: Destination[]; page?: Destination; current?: Run; children: JSX.Element
  backlog?: Queue[]
}
type Panel = "drawer" | "runs" | "commands"
const shortcut = /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘ K" : "Ctrl K"

function NavGroup(p: { name: string; compact?: boolean; active?: string; children: JSX.Element; class?: string }) {
  const id = createUniqueId()
  const key = "sidebar." + p.name
  const initial = preference(key) ?? (p.name === "Administration" ? "closed" : "open")
  const [open, setOpen] = createSignal(initial === "open")
  let nav!: HTMLElement
  // Reveal deep links and palette selections without changing the saved layout.
  createEffect(() => p.active, active => { if (active) setOpen(true) })
  createEffect(() => (p.compact || open()) && p.active, active => {
    if (active && active !== "@runs") nav.querySelector("[aria-current]")?.scrollIntoView({ block: "nearest" })
  })
  function toggle() {
    remember(key, open() ? "closed" : "open")
    setOpen(!open())
  }
  return <div class="shell-group">
    <h2>
      <button aria-controls={id} aria-expanded={open() ? "true" : "false"} data-current={p.active && !open() ? "" : undefined} onClick={toggle}>
        {p.name}<ChevronDown />
      </button>
    </h2>
    <nav ref={nav} id={id} aria-label={p.name} class={p.class} hidden={!p.compact && !open()}>
      {p.children}
    </nav>
  </div>
}

function Account(p: { me: Me; context: string; pages: Destination[]; page?: Destination; hash: string; close: () => void }) {
  const id = createUniqueId()
  const action = createAction()
  const [open, setOpen] = createSignal(false)
  const name = () => p.me.managed ? p.me.name : "Trusted local"
  const status = () => !p.me.managed ? "Sign-in disabled" : p.me.admin ? "Administrator" : "Member"
  const links = createMemo(() => p.pages.filter(item => item.group === "Account"))
  let menu!: HTMLElement

  function select() {
    menu.hidePopover()
    p.close()
  }
  function move(e: KeyboardEvent) {
    if (e.key !== "ArrowDown" && e.key !== "ArrowUp") return
    e.preventDefault()
    const items = [...menu.querySelectorAll<HTMLElement>("a, button:enabled")]
    const i = items.indexOf(e.target as HTMLElement)
    items[(i + (e.key === "ArrowDown" ? 1 : -1) + items.length) % items.length].focus()
  }
  createEffect(() => p.hash, () => { if (open()) menu.hidePopover() })
  return <div class="shell-account" onFocusOut={e => {
    if (open() && e.relatedTarget instanceof Node && !e.currentTarget.contains(e.relatedTarget)) menu.hidePopover()
  }}>
    <button class="shell-profile" popovertarget={id} aria-controls={id} aria-expanded={open() ? "true" : "false"}
      data-label={`Account menu: ${name()}`}
      title={`${name()} · ${p.context}`} data-current={p.page?.group === "Account" ? "" : undefined}>
      <span class="shell-avatar" aria-hidden="true">
        <Show when={p.me.managed} fallback={<ShieldHouse />}>{name().split(":").at(-1)?.[0]?.toUpperCase()}</Show>
      </span>
      <span class="shell-identity"><strong>{name()}</strong>
        <span>{status()}</span>
      </span>
      <ChevronsUpDown />
    </button>
    <nav ref={menu} id={id} class="shell-menu" popover="auto" aria-label="Account" onKeyDown={move}
      onBeforeToggle={e => setOpen(e.newState === "open")}>
      <div class="shell-identity"><strong>{name()}</strong><span title={p.context}>{p.context}</span></div>
      <For each={links()}>{item =>
        <a href={"#" + item.path} autofocus={item.path === "@access"} aria-current={p.page === item ? "page" : undefined} onClick={select}>
          <item.icon />{item.name}
        </a>
      }</For>
      <Show when={p.me.session}>
        <button aria-disabled={action.busy() ? "true" : undefined} onClick={() => action.run(signOut)}>
          <LogOut />{action.busy() ? "Signing out…" : "Sign out"}
        </button>
        <Show when={action.error()}><p role="alert" class="error">{action.error()}</p></Show>
      </Show>
    </nav>
  </div>
}

function Sidebar(p: Props & { compact: boolean; mobile: boolean; toggle: () => void; find: () => void; close: () => void }) {
  const toggleLabel = () => p.mobile ? "Close navigation" : p.compact ? "Expand sidebar" : "Collapse sidebar"
  const context = () => p.feed.database || (p.feed.coordinator ? "Coordinator" : "Local history")
  const queues = createMemo(() => {
    if (!p.backlog || p.backlog.length < 2) return []
    return [...p.backlog].sort((a, b) => b.waiting - a.waiting).slice(0, 6)
  })
  return <aside class="shell-sidebar" data-compact={p.compact ? "" : undefined}>
    <div class="shell-brand">
      <img src="/nebula.svg" alt="" /><strong>Nebula</strong>
      <button class="icon" title={toggleLabel()} aria-label={toggleLabel()} aria-expanded={p.compact ? "false" : "true"} onClick={p.toggle}>
        <Show when={p.mobile} fallback={<PanelLeft />}><X /></Show>
      </button>
    </div>
    <button class="shell-find" title="Find a run (/)" aria-label="Find a run" aria-keyshortcuts="/" aria-haspopup="dialog" onClick={p.find}>
      <Search /><span>Find a run</span><kbd>/</kbd>
    </button>
    <div class="shell-links">
      <For each={groups}>{group => {
        const links = createMemo(() => p.pages.filter(item => item.group === group && !item.parent))
        return <Show when={links().length}>
          <NavGroup name={group} compact={p.compact} active={p.page?.group === group ? p.page.path : undefined}>
            <For each={links()}>{item =>
              <a href={"#" + item.path} title={item.path === "@runs" ? "Runs · Follow newest" : item.name}
                aria-label={item.name} aria-current={p.page === item ? "page" : p.page?.parent === item.path ? "location" : undefined}
                onClick={p.close}>
                <item.icon /><span>{item.name}</span>
              </a>
            }</For>
          </NavGroup>
        </Show>
      }}</For>
      <Show when={!p.compact}>
        <Show when={queues().length}>
          <NavGroup name="Queue backlog" class="cx-queue-links">
            <For each={queues()} keyed={q => q.name}>{q =>
              <a href={queueHref(q().name)} onClick={p.close} title={q().name}
                aria-current={p.hash.split(/[/?]/)[2] === encodeURIComponent(q().name) ? "page" : undefined}
                aria-label={`${q().name}, ${q().waiting} queued${q().paused ? ", paused" : ""}`}>
                <Show when={q().paused} fallback={<Layers3 />}><CirclePause class="cx-paused" /></Show>
                <span>{q().name}</span>
                <Show when={q().waiting}><small>{q().waiting}</small></Show>
              </a>
            }</For>
          </NavGroup>
        </Show>
        <NavGroup name="Recent runs" class="shell-recent">
          <For each={p.feed.runs.slice(0, 7)} fallback={<p>{p.feed.ready ? "No runs yet" : "Loading runs…"}</p>}>{run => {
            const name = () => run.project && run.pipeline ? key(run) : run.name
            return <a href={runHref(run.id)} aria-current={p.current?.id === run.id ? "page" : undefined}
              title={[name(), run.id, runLabel(run), run.startedAt && dateTime(run.startedAt)].filter(Boolean).join(" · ")}
              aria-label={`${name()} #${run.id}, ${runLabel(run)}`} onClick={p.close}>
              <Status value={runPhase(run)} /><span>{run.pipeline || run.name || `#${run.id}`}</span>
              <RunStart at={run.startedAt} now={p.now} />
            </a>
          }}</For>
          <button aria-haspopup="dialog" onClick={p.find}>All runs <ChevronRight /></button>
        </NavGroup>
      </Show>
    </div>
    <Show when={p.me} fallback={
      <div class="shell-profile" title={context()}>
        <span class="shell-avatar"><Database /></span>
        <span class="shell-identity"><strong>Local history</strong><Show when={p.feed.database}><span>{p.feed.database}</span></Show></span>
      </div>
    }>{me =>
      <Account me={me()} context={context()} pages={p.pages} page={p.page} hash={p.hash} close={p.close} />
    }</Show>
  </aside>
}

function Breadcrumbs(p: Props & { find: () => void }) {
  const parent = createMemo(() => p.pages.find(item => item.group === p.page?.group))
  const queue = createMemo(() => p.page?.path === "@cluster/queues" && p.backlog?.find(q => encodeURIComponent(q.name) === p.hash.split(/[/?]/)[2]))
  const pipeline = createMemo(() => {
    const run = p.current
    const path = run?.project ? key(run) : p.page?.path === "@pipelines" ? p.hash.split("/").slice(1, 3).join("/") : ""
    if (path) return p.catalog?.pipelines.find(pipe => key(pipe) === path)
  })
  return <nav class="shell-crumbs" aria-label="Breadcrumb">
    <Show when={pipeline()} fallback={<>
      <a class="shell-parent" href={"#" + (parent()?.path || "@runs")}><Box />{p.feed.coordinator ? parent()?.group || "Workspace" : "Local history"}</a>
      <ChevronRight />
      <a href={"#" + (p.page?.path || "@runs")}>{p.page?.name || "Runs"}</a>
      <Show when={queue()}>{q => <><ChevronRight /><a href={queueHref(q().name)}>{q().name}</a></>}</Show>
    </>}>{pipe => <>
      <a class="shell-parent" href={"#@pipelines/" + pipe().project}><Box />{pipe().project}</a>
      <ChevronRight />
      <a href={href(pipe())}>{pipe().pipeline}</a>
    </>}</Show>
    <Show when={p.current}>{run => <>
      <ChevronRight />
      <button class="shell-run" title={`Choose a run · ${run().id}`} aria-haspopup="dialog" onClick={p.find}>
        <span>#{run().id}</span><ChevronDown />
      </button>
      <CopyButton what="run ID" value={run().id} />
    </>}</Show>
  </nav>
}

function Modal(p: { drawer: boolean; close: () => void; children: JSX.Element }) {
  let dialog!: HTMLDialogElement
  onSettled(() => {
    const origin = document.activeElement
    dialog.showModal()
    return () => {
      dialog.close()
      if (origin instanceof HTMLElement && origin.isConnected) origin.focus({ preventScroll: true })
    }
  })
  return <dialog ref={dialog} class={p.drawer ? "shell-dialog shell-drawer" : "shell-dialog"}
    aria-label={p.drawer ? "Navigation" : undefined} aria-labelledby={p.drawer ? undefined : "finder-title"}
    onCancel={p.close} onClick={e => { if (e.target === dialog) p.close() }}>
    {p.children}
  </dialog>
}

export function Navigation(p: Props) {
  const media = matchMedia("(max-width: 760px)")
  const narrow = matchMedia("(max-width: 900px)")
  const [mobile, setMobile] = createSignal(media.matches)
  const [tight, setTight] = createSignal(narrow.matches)
  const [sidebarMode, setMode] = createSignal(preference("sidebar"))
  const compact = () => sidebarMode() ? sidebarMode() === "compact" : tight() && p.page?.path === "@overview"
  const [dark, setDark] = createSignal(preference("theme") === "dark")
  const [panel, show] = createSignal<Panel>()
  const close = () => show(undefined)
  const find = () => show("runs")
  const theme = () => dark() ? "Light theme" : "Dark theme"
  let content!: HTMLSpanElement

  function toggle() {
    if (mobile()) return close()
    const mode = compact() ? "open" : "compact"
    remember("sidebar", mode)
    setMode(mode)
  }
  function toggleTheme() {
    const next = dark() ? "light" : "dark"
    document.documentElement.dataset.theme = next
    remember("theme", next)
    setDark(!dark())
  }
  function shortcuts(e: KeyboardEvent) {
    if (e.defaultPrevented || e.isComposing || e.repeat || e.altKey || e.shiftKey || panel()) return
    const commands = (e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k"
    if (!commands && (e.metaKey || e.ctrlKey || e.key !== "/")) return
    if (ownsKeyboard(e)) return
    e.preventDefault()
    show(commands ? "commands" : "runs")
  }
  createEffect(() => p.hash, () => { close() })
  onSettled(() => {
    const resize = () => {
      if (panel() === "drawer") close()
      setMobile(media.matches)
      setTight(narrow.matches)
    }
    media.addEventListener("change", resize)
    narrow.addEventListener("change", resize)
    window.addEventListener("keydown", shortcuts)
    return () => {
      media.removeEventListener("change", resize)
      narrow.removeEventListener("change", resize)
      window.removeEventListener("keydown", shortcuts)
    }
  })
  const sidebar = () => <Sidebar {...p} compact={!mobile() && compact()} mobile={mobile()} toggle={toggle} find={find} close={close} />
  return <>
    <button class="shell-skip" onClick={() => content.focus()}>Skip to content</button>
    <Show when={!mobile()}>{sidebar()}</Show>
    <main>
      <header class="shell-header">
        <Show when={mobile()}>
          <button class="icon" aria-label="Open navigation" title="Open navigation" aria-haspopup="dialog" onClick={() => show("drawer")}><Menu /></button>
        </Show>
        <Breadcrumbs {...p} find={find} />
        <span class="shell-connection" data-offline={!p.feed.connected ? "" : undefined} role="status" title={p.feed.connected ? "Live" : "Connecting…"}>
          <Circle fill="currentColor" />
          <span>{p.feed.connected ? "Live" : "Connecting…"}</span>
        </span>
        <button class="shell-find" title={`Command palette (${shortcut})`}
          aria-keyshortcuts="Control+k Meta+k" aria-haspopup="dialog" onClick={() => show("commands")}>
          <Command /><span>Commands</span><kbd aria-hidden="true">{shortcut}</kbd>
        </button>
        <button class="icon" title={theme()} aria-label={theme()} onClick={toggleTheme}>
          <Show when={dark()} fallback={<Moon />}><Sun /></Show>
        </button>
        <span class="shell-target" tabindex={-1} ref={content}>Main content</span>
      </header>
      {p.children}
    </main>
    <Show when={panel()}>
      <Modal drawer={panel() === "drawer"} close={close}>
        <Show when={panel() === "drawer"} fallback={
          <Finder runs={panel() === "runs"} feed={p.feed} current={p.current?.id} pages={p.pages}
            catalog={p.catalog} now={p.now} close={close} />
        }>{sidebar()}</Show>
      </Modal>
    </Show>
  </>
}
