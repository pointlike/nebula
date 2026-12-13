import { createEffect, createMemo, createSignal, For, onSettled, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import {
  Box, ChartSpline, ChevronDown, ChevronRight, Command, Database, FlaskConical, HardDrive, History,
  LayoutDashboard, Menu, Moon, PanelLeft, Radio, Search, Server, ShieldCheck, Sun, Workflow, X, Zap,
} from "@lucide/solid"
import { href, key, type Catalog } from "./catalog"
import { CopyButton, dateTime, label, runHref, Status, type Run } from "./model"
import type { Feed } from "./history"
import type { Me } from "./session"
import { Finder } from "./Finder"

const workspace = [
  { path: "@overview", name: "Overview", icon: LayoutDashboard, needs: "coordinator" },
  { path: "@pipelines", name: "Pipelines", icon: Workflow, needs: "coordinator" },
  { path: "@runs", name: "Runs", icon: History, needs: "history" },
  { path: "@insights", name: "Insights", icon: ChartSpline, needs: "reports" },
  { path: "@simulations", name: "Simulations", icon: FlaskConical, needs: "simulate" },
  { path: "@triggers", name: "Triggers", icon: Zap, needs: "admin" },
  { path: "@sources", name: "Sources", icon: Radio, needs: "admin" },
  { path: "@cluster", name: "Cluster", icon: Server, needs: "admin" },
  { path: "@storage", name: "Storage", icon: HardDrive, needs: "reports" },
  { path: "@access", name: "Access", icon: ShieldCheck, needs: "account" },
] as const
export type Destination = typeof workspace[number]

// Route guards, workspace links and palette commands use the same grants.
export function destinations(feed: Feed, admin: boolean, account: boolean) {
  const reports = feed.ready && !feed.runner
  const allowed = {
    history: true, coordinator: feed.coordinator, reports,
    simulate: reports && (!feed.coordinator || admin), admin, account,
  }
  return workspace.filter(item => allowed[item.needs])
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
}
type Panel = "drawer" | "runs" | "commands"
const clock = new Intl.DateTimeFormat("en-GB", { hour: "2-digit", minute: "2-digit" })
const shortcut = /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘ K" : "Ctrl K"

function Sidebar(p: Props & { compact: boolean; mobile: boolean; toggle: () => void; find: () => void; close: () => void }) {
  const toggleLabel = () => p.mobile ? "Close navigation" : p.compact ? "Expand sidebar" : "Collapse sidebar"
  const context = () => p.feed.database || (p.feed.coordinator ? "Coordinator" : "Local history")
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
    <h2>Workspace</h2>
    <nav aria-label="Workspace">
      <For each={p.pages}>{item =>
        <a href={"#" + item.path} title={item.path === "@runs" ? "Runs · Follow newest" : item.name}
          aria-label={item.name} aria-current={p.page === item ? "page" : undefined} onClick={p.close}>
          <item.icon /><span>{item.name}</span>
        </a>
      }</For>
    </nav>
    <Show when={!p.compact}>
      <nav class="shell-recent" aria-label="Recent runs">
        <h2>Recent runs</h2>
        <For each={p.feed.runs.slice(0, 6)} fallback={<p>{p.feed.ready ? "No runs yet" : "Loading runs…"}</p>}>{run =>
          <a href={runHref(run.id)} aria-current={p.current?.id === run.id ? "page" : undefined}
            title={[run.name, run.id, label(run.status), run.startedAt && dateTime(run.startedAt)].filter(Boolean).join(" · ")}
            aria-label={`${run.name} #${run.id}, ${label(run.status)}`} onClick={p.close}>
            <Status value={run.status} /><span>#{run.id}</span>
            <time>{run.startedAt ? clock.format(run.startedAt / 1000) : ""}</time>
          </a>
        }</For>
        <button aria-haspopup="dialog" onClick={p.find}>All runs <ChevronRight /></button>
      </nav>
    </Show>
    <div class="shell-profile" title={p.me ? `${p.me.name} · ${context()}` : context()}>
      <span class="shell-avatar"><Show when={p.me} fallback={<Database />}>{p.me?.name[0]?.toUpperCase()}</Show></span>
      <div><strong>{p.me?.name || (p.feed.coordinator ? "Coordinator" : "Local history")}</strong>
        <Show when={p.me || p.feed.database}><span>{context()}</span></Show>
      </div>
    </div>
  </aside>
}

function Breadcrumbs(p: Props & { find: () => void }) {
  const pipeline = createMemo(() => {
    const run = p.current
    const path = run?.project ? key(run) : p.page?.path === "@pipelines" ? p.hash.split("/").slice(1, 3).join("/") : ""
    if (path) return p.catalog?.pipelines.find(pipe => key(pipe) === path)
  })
  return <nav class="shell-crumbs" aria-label="Breadcrumb">
    <Show when={pipeline()} fallback={<>
      <a class="shell-parent" href={p.feed.coordinator ? "#@overview" : "#@runs"}><Box />{p.feed.coordinator ? "Workspace" : "Local history"}</a>
      <ChevronRight />
      <a href={"#" + (p.page?.path || "@runs")}>{p.page?.name || "Runs"}</a>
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
  const [mobile, setMobile] = createSignal(media.matches)
  const [compact, setCompact] = createSignal(preference("sidebar") === "compact")
  const [dark, setDark] = createSignal(preference("theme") === "dark")
  const [panel, show] = createSignal<Panel>()
  const close = () => show(undefined)
  const find = () => show("runs")
  const theme = () => dark() ? "Light theme" : "Dark theme"
  let content!: HTMLSpanElement

  function toggle() {
    if (mobile()) return close()
    remember("sidebar", compact() ? "open" : "compact")
    setCompact(!compact())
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
    if (e.target instanceof Element && e.target.closest("input,textarea,select,form,[contenteditable],dialog,[popover],[role=dialog],[role=menu],[role=listbox],[role=combobox],[role=textbox]")) return
    if (document.querySelector("dialog[open],[aria-modal=true]:not([hidden]),[role=menu]:not([hidden]),[role=dialog]:not([hidden]),:is(:popover-open)")) return
    e.preventDefault()
    show(commands ? "commands" : "runs")
  }
  createEffect(() => p.hash, () => { close() })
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
          <span>{p.feed.connected ? "Live" : "Connecting…"}</span>
        </span>
        <button class="shell-find" aria-label="Command palette" title={`Command palette (${shortcut})`}
          aria-keyshortcuts="Control+k Meta+k" aria-haspopup="dialog" onClick={() => show("commands")}>
          <Command /><span>Commands</span><kbd>{shortcut}</kbd>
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
