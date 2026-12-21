import { createEffect, createMemo, createSignal, onSettled, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import {
  Bot, Box, Boxes, ChartSpline, ChevronDown, Circle, CircleUserRound, FlaskConical,
  HardDrive, History, KeyRound, LayoutDashboard, ListOrdered, LockKeyhole, Menu, MonitorSmartphone, Palette,
  Radio, ScrollText, Search, Server, Settings, ShieldCheck, ShieldUser, SquareDashed,
  UserRound, UsersRound, Workflow, X, Zap,
} from "@lucide/solid"
import { permissionViews, settingsViews } from "./admin/routes"
import { href, key, type Catalog } from "./catalog"
import { CopyButton, type Run } from "./model"
import { projectColor } from "./ProjectIcon"
import type { Feed } from "./history"
import type { Me } from "./session"
import { modifier, ownsKeyboard } from "./keyboard"
import { clusterRoute, poolHref, queueHref } from "./cluster/types"
import { destinationAccess, pipelineKey, projectHref } from "./navRoutes"
import { compactID } from "./runHistory"
import { preference, remember } from "./preferences"
import { Finder } from "./Finder"
import { createHeaderSlots, HeaderSlots } from "./PageHeader"
import { ShellDialog } from "./ShellDialog"
import { Sidebar } from "./Sidebar"

const routes = [
  { group: "Workspace", path: "@overview", name: "Overview", icon: LayoutDashboard, needs: "coordinator" },
  { group: "Workspace", path: "@pipelines", name: "Pipelines", icon: Workflow, needs: "coordinator" },
  { group: "Workspace", path: "@runs", name: "Runs", icon: History, needs: "always" },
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
    { id: "categories", name: "Storage by category", icon: HardDrive },
    { id: "pins", name: "Pinned runs", icon: History },
    { id: "cleanup", name: "Cleanup simulator", icon: FlaskConical },
  ] },

  { group: "Administration", path: "@access/accounts", name: "Users", icon: UserRound, needs: "manage" },
  { group: "Administration", path: "@access/teams", name: "Teams", icon: UsersRound, needs: "manage" },
  { group: "Administration", path: "@access/grants", name: "Permissions", icon: ShieldCheck, needs: "manage", views: permissionViews },
  { group: "Administration", path: "@access/boundaries", name: "Execution boundaries", icon: SquareDashed, needs: "manage" },
  { group: "Administration", path: "@access/services", name: "Service accounts", icon: Bot, needs: "manage" },
  { group: "Administration", path: "@access/tokens?all", name: "All tokens and sessions", icon: KeyRound, needs: "manage" },
  { group: "Administration", path: "@resources", name: "Secrets & resources", icon: LockKeyhole, needs: "admin", views: [
    { id: "providers", name: "Providers", icon: LockKeyhole },
  ] },
  { group: "Administration", path: "@access/audit", name: "Audit log", icon: ScrollText, needs: "admin" },
  { group: "Administration", path: "@access/settings", name: "Settings", icon: Settings, needs: "admin", views: settingsViews },

  { group: "Account", path: "@access", name: "My profile", icon: CircleUserRound, needs: "account" },
  { group: "Account", path: "@access/password", name: "Change password", icon: LockKeyhole, needs: "password" },
  { group: "Account", path: "@access/sessions", name: "Sessions", icon: MonitorSmartphone, needs: "personal" },
  { group: "Account", path: "@access/tokens", name: "API tokens", icon: KeyRound, needs: "personal" },
  { group: "Account", path: "@access/setup", name: "Enable sign-in", icon: ShieldUser, needs: "local" },
  { group: "Account", path: "@appearance", name: "Appearance", icon: Palette, needs: "always" },
] as const
export type Destination = typeof routes[number]

// The sidebar, account menu and palette share the same permitted route objects.
export function destinations(feed: Feed, admin: boolean, me?: Me): Destination[] {
  const allowed = destinationAccess(feed, admin, me)
  return routes.filter(item => allowed[item.needs])
}

type Props = {
  feed: Feed; me?: Me; catalog?: Catalog; admin: boolean; hash: string; now: number
  pages: Destination[]; page?: Destination; current?: Run; children: JSX.Element
  project?: string; projects: string[]
}
type Panel = "drawer" | "runs" | "search" | "shortcuts"

function Separator() {
  return <i aria-hidden="true">/</i>
}

function Breadcrumbs(p: Props & { find: () => void; picker: HTMLElement; phase: HTMLElement; mobile: boolean }) {
  const parent = createMemo(() => p.pages.find(item => item.group === p.page?.group))
  const resource = createMemo(() => {
    if (p.page?.path === "@pools") {
      const pool = new URLSearchParams(p.hash.split("?", 2)[1]).get("pool")
      if (pool) return { name: pool, href: poolHref(pool) }
    }
    if (p.page?.path === "@cluster/queues") {
      const queue = clusterRoute(p.hash).name
      if (queue) return { name: queue, href: queueHref(queue) }
    }
  })
  const selection = createMemo(() => {
    const run = p.current
    if (run?.project && run.pipeline) return key(run)
    if (p.page?.path === "@pipelines") return pipelineKey(p.hash)
  })
  const pipeline = createMemo(() => {
    const path = selection()
    if (path) return p.catalog?.pipelines.find(pipe => key(pipe) === path)
  })
  const section = () => p.page?.path || "@runs"
  const localName = () => p.current?.pipeline || p.current?.name
  return <nav class="shell-crumbs" aria-label="Breadcrumb">
    {p.picker}
    <Show when={pipeline()} fallback={<>
      <Show when={p.project} fallback={
        <a class="shell-parent" href={"#" + (parent()?.path || "@runs")}><Box />{p.feed.coordinator ? p.page?.group || "Workspace" : "Local history"}</a>
      }>{project => <a class="shell-parent" href={projectHref("@overview", project())}><Box />{project()}</a>}</Show>
      <Separator />
      <Show when={p.current && localName() && localName() !== p.current.id} fallback={
        <a href={projectHref(section(), p.project)}>{p.page?.name || "Runs"}</a>
      }>
        <a href={projectHref("@runs", p.project)} title={localName()}>{localName()}</a>
      </Show>
      <Show when={resource()}>{r => <><Separator /><a href={r().href} title={r().name}>{r().name}</a></>}</Show>
    </>}>{pipe => <>
      <a class="shell-parent shell-pipeline-project" href={projectHref("@pipelines", pipe().project)} title={pipe().project}>
        <Show when={p.current} fallback={<Box />}>
          <span class="pc-mark" aria-hidden="true" style={{ "--mark": projectColor(pipe().project) }} />
        </Show>
        {pipe().project}
      </a>
      <Separator />
      <a href={href(pipe())} title={pipe().pipeline}>{pipe().pipeline}</a>
    </>}</Show>
    <Show when={p.current}>{run => <>
      <Separator />
      <button class="shell-run" aria-label={`Choose a run · ${run().id}`} title={`Choose a run · ${run().id}`} aria-haspopup="dialog" onClick={p.find}>
        <span>#{p.mobile ? compactID(run().id) : run().id}</span><ChevronDown />
      </button>
      <CopyButton what="run ID" value={run().id} />
      {p.phase}
    </>}</Show>
  </nav>
}

function Shortcuts(p: { close: () => void }) {
  return <div class="shell-finder">
    <div class="finder-head">
      <h2 id="finder-title">Keyboard shortcuts</h2>
      <button class="icon" aria-label="Close" onClick={p.close}><X /></button>
    </div>
    <dl class="shell-keys">
      <dt>Search workspace</dt><dd><kbd>{modifier} K</kbd> or <kbd>/</kbd></dd>
      <dt>Toggle navigation</dt><dd><kbd>{modifier} B</kbd></dd>
      <dt>Next or previous step in a run</dt><dd><kbd>J</kbd> or <kbd>K</kbd></dd>
      <dt>Search visible logs</dt><dd><kbd>/</kbd></dd>
      <dt>Keyboard shortcuts</dt><dd><kbd>?</kbd></dd>
      <dt>Close dialog</dt><dd><kbd>Esc</kbd></dd>
    </dl>
  </div>
}

export function Navigation(p: Props) {
  const slots = createHeaderSlots()
  const media = matchMedia("(max-width: 760px)")
  const [mobile, setMobile] = createSignal(media.matches)
  const [collapsed, setCollapsed] = createSignal(preference("sidebar") === "compact")
  const [panel, show] = createSignal<Panel>()
  const close = () => show(undefined)
  const search = () => show("search")
  const isSettings = (page?: Destination) => page?.group === "Administration" || page?.group === "Account"
  const settings = createMemo(() => isSettings(p.page))
  const [back, setBack] = createSignal("")
  const home = () => p.pages.find(item => !isSettings(item))?.path || "@runs"
  const project = createMemo(() => p.project && p.projects.includes(p.project) ? p.project : undefined)
  let content!: HTMLSpanElement

  function toggle() {
    if (mobile()) return show(panel() === "drawer" ? undefined : "drawer")
    remember("sidebar", collapsed() ? "open" : "compact")
    setCollapsed(!collapsed())
  }

  function shortcuts(e: KeyboardEvent) {
    if (e.defaultPrevented || e.isComposing || e.repeat || e.altKey) return
    const cmd = e.metaKey || e.ctrlKey
    const key = e.key.toLowerCase()
    if (cmd ? e.shiftKey || (key !== "b" && key !== "k") : key !== "/" && key !== "?") return
    if (panel() === "drawer") {
      if (e.target instanceof Element && e.target.closest("input,[popover]")) return
    } else if (panel() || ownsKeyboard(e)) return
    e.preventDefault()
    if (key === "b") toggle()
    else if (key === "?") show("shortcuts")
    else search()
  }
  createEffect(() => p.hash, close)
  createEffect(() => p.feed.ready && p.page && !settings() ? p.hash : undefined, hash => {
    if (hash !== undefined) setBack("#" + (hash || home()))
  })
  onSettled(() => {
    const resize = () => {
      if (panel() === "drawer") close()
      setMobile(media.matches)
    }
    media.addEventListener("change", resize)
    window.addEventListener("keydown", shortcuts)
    return () => {
      media.removeEventListener("change", resize)
      window.removeEventListener("keydown", shortcuts)
    }
  })
  const sidebar = () => <Sidebar pages={p.pages} page={p.page} hash={p.hash} me={p.me}
    context={p.feed.database || (p.feed.coordinator ? "Coordinator" : "Local history")}
    compact={!mobile() && collapsed()}
    projects={p.projects} project={project()} mobile={mobile()} settings={settings()} back={back() || "#" + home()}
    toggle={toggle} close={close} search={search} shortcuts={() => show("shortcuts")} />
  return <>
    <button class="shell-skip" onClick={() => content.focus()}>Skip to content</button>
    <Show when={!mobile()}>{sidebar()}</Show>
    <main>
      <header class="shell-header">
        <Show when={mobile()}>
          <button class="icon" aria-label="Open navigation" title={`Toggle navigation (${modifier} B)`}
            aria-haspopup="dialog" onClick={toggle}>
            <Menu />
          </button>
        </Show>
        <span class="shell-target" tabindex={-1} ref={content}>Main content</span>
        <Breadcrumbs {...p} picker={slots.project} phase={slots.phase} mobile={mobile()} project={project()} find={() => show("runs")} />
        <Show when={p.feed.failed}>
          <span class="shell-connection" role="status" title="Connecting…">
            <Circle fill="currentColor" /><span>Connecting…</span>
          </span>
        </Show>
        <Show when={mobile() || settings()}>
          <button class="icon shell-search" title={`Search (${modifier} K)`} aria-label="Search"
            aria-keyshortcuts="Control+k Meta+k /" aria-haspopup="dialog" onClick={search}><Search /></button>
        </Show>
        {slots.actions}
      </header>
      <HeaderSlots value={slots}>{p.children}</HeaderSlots>
    </main>
    <Show when={panel()} keyed>{kind =>
      <ShellDialog drawer={kind === "drawer"} labelledBy={kind === "drawer" ? undefined : "finder-title"} close={close}>
        {kind === "drawer" ? sidebar() : kind === "shortcuts" ? <Shortcuts close={close} /> :
          <Finder runs={kind === "runs"} feed={p.feed} current={p.current?.id} pages={p.pages} projects={p.projects}
            admin={p.admin} catalog={p.catalog} now={p.now} close={close} />}
      </ShellDialog>
    }</Show>
  </>
}
