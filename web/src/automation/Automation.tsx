import type { JSX } from "@solidjs/web"
import { createEffect, createMemo, createSignal, For, Match, onSettled, Show, Switch } from "solid-js"
import { Plus } from "@lucide/solid"
import { href, key, type Catalog, type Pipeline } from "../catalog"
import { Inspector } from "../cluster/Inspector"
import { ownsKeyboard } from "../keyboard"
import { label, runHref, type Run } from "../model"
import { hook, type Source, type Trigger } from "../trigger"
import { Activity, DeliveryDetail, EventDetail } from "./Activity"
import { SourceDetail, SourceEvents, TriggerDetail } from "./Details"
import { Editor } from "./Editor"
import { Inventory } from "./Inventory"
import { definitions } from "./live"
import { route } from "./routes"
import { TestEvent } from "./TestEvent"
import type { View } from "./types"
import { Upcoming } from "./Upcoming"
import "../inspector.css"
import "../cluster.css"
import "./automation.css"

const tabs = ["triggers", "sources", "upcoming", "activity"] as const

export default function Automation(p: {
  catalog: Catalog; hash: string; pipe?: Pipeline; runs: Run[]; children?: JSX.Element
}) {
  const triggers = definitions<Trigger>("/api/triggers")
  const sources = definitions<Source>("/api/sources")
  const current = createMemo(() => route(p.hash, p.pipe && href(p.pipe).slice(1) + "/triggers"))
  const page = createMemo(() => current().page)
  const query = () => current().query
  const selected = createMemo(() => query().get("inspect") || "")
  const id = () => selected().split(":")[1]
  const trigger = createMemo(() => triggers.items.find(t => t.id === id() && (!p.pipe || key(t) === key(p.pipe))))
  const source = createMemo(() => sources.items.find(s => query().has("detail") ? s.id === query().get("detail")
    : s.project === query().get("project") && s.name === query().get("name")))
  const targets = createMemo(() => new Map(p.catalog.pipelines.map(pipe => [key(pipe), pipe.state])))
  const [now, setNow] = createSignal(Date.now() * 1000)
  const [revision, changed] = createSignal(0)
  const error = () => triggers.error() || sources.error()
  async function refresh() {
    changed(n => n + 1)
    await Promise.all([triggers.refresh(), sources.refresh()])
  }
  const view: View = {
    get catalog() { return p.catalog },
    get pipe() { return p.pipe },
    get runs() { return p.runs },
    get triggers() { return triggers.items },
    get sources() { return sources.items },
    get now() { return now() },
    get revision() { return revision() },
    get page() { return page() },
    get query() { return query() },
    href: (change, target) => current().href(change, target),
    inspect: (kind, id) => {
      if (kind === "pipeline") return "#@pipelines/" + id
      if (kind === "run") return runHref(id)
      if (kind === "source") return view.href({ detail: id, inspect: "" }, "sources")
      return view.href({ inspect: `${kind}:${id}` })
    },
    test: (item, load) => view.href({
      source: "pipeline" in item ? "" : item.id, trigger: "pipeline" in item ? item.id : "",
      load: load || "", inspect: "",
    }, "test"),
    issue: item => {
      if ("pipeline" in item && item.error) return item.error
      if ((!("pipeline" in item) || hook(item.kind)) && !item.secretReady)
        return `Set ${item.secretEnv} on the coordinator to receive events.`
      if (!("pipeline" in item)) return ""
      const state = targets().get(key(item))
      return state === "active" ? "" : `Target pipeline is ${state || "unavailable"}.`
    },
    refresh,
    saved: async item => {
      const path = location.hash
      await refresh()
      if (location.hash === path) location.replace(view.href({
        inspect: "trigger:" + item.id, project: "", triggerSearch: "", triggerKind: "", triggerState: "", triggerOwner: "",
      }, "triggers"))
    },
  }
  const close = () => location.replace(view.href({ inspect: "" }))
  // Opening an inspector, filtering, or receiving a refresh must not reset a draft.
  const context = createMemo(() => [page(), p.pipe && key(p.pipe),
    ...["trigger", "source", "detail", "events", "load", "activityPage", "eventPage"].map(k => query().get(k))].join(":"))
  let scroll!: HTMLDivElement
  createEffect(context, () => { scroll.scrollTop = 0 })
  onSettled(() => {
    const escape = (e: KeyboardEvent) => {
      if (e.key === "Escape" && selected() && !e.defaultPrevented && !ownsKeyboard(e)) close()
    }
    const tick = () => { if (!document.hidden) setNow(Date.now() * 1000) }
    const timer = setInterval(tick, 15_000)
    document.addEventListener("visibilitychange", tick)
    window.addEventListener("keydown", escape)
    return () => {
      clearInterval(timer)
      document.removeEventListener("visibilitychange", tick)
      window.removeEventListener("keydown", escape)
    }
  })
  return <div class="cx-main automation">
    <div class={`catalog scroll${p.pipe ? " pipelines" : ""}`} ref={scroll}><div class="catalog-body">
      {p.children}
      <For each={p.catalog.diagnostics}>{message => <div class="error">{message}</div>}</For>
      <Show when={error()}><div role="alert" class="error">{error()} <button class="link" onClick={refresh}>Retry</button></div></Show>
      <Switch>
        <Match when={!triggers.data() || !sources.data()}><Show when={!error()}><p role="status">Loading automation…</p></Show></Match>
        <Match when={page() === "edit"}><Show when={context()} keyed>{_ => <Editor {...view} />}</Show></Match>
        <Match when={page() === "test"}><Show when={context()} keyed>{_ => <TestEvent {...view} />}</Show></Match>
        <Match when={page() === "sources" && (query().has("detail") || query().has("name"))}>
          <Show when={source()} keyed fallback={<p>Source unavailable. <a class="link" href="#@sources">All sources</a></p>}>
            {item => <SourceDetail {...view} item={item} />}
          </Show>
        </Match>
        <Match when={page() === "sources" && query().get("events") === "day"}><SourceEvents {...view} /></Match>
        <Match when={true}>
          <div class="catalog-title">
            <Show when={p.pipe} fallback={<h1>{label(page())}</h1>}><h2>Triggers</h2></Show>
            <Show when={p.pipe}><a class="link" href="#@triggers">All triggers</a></Show>
            <Show when={(page() === "triggers" || page() === "upcoming") && p.catalog.pipelines.length}>
              <a class="primary" href={view.href({ trigger: "", inspect: "" }, "edit")}><Plus /> New trigger</a>
            </Show>
          </div>
          <Show when={!p.pipe}>
            <nav class="subnav au-tabs" aria-label="Automation views">
              <For each={tabs}>{id =>
                <a href={view.href({ inspect: "", detail: "" }, id)} aria-current={page() === id ? "page" : undefined}>{label(id)}</a>
              }</For>
            </nav>
          </Show>
          <Switch>
            <Match when={page() === "triggers"}><Inventory {...view} /></Match>
            <Match when={page() === "sources"}><Inventory {...view} /></Match>
            <Match when={page() === "activity"}><Activity {...view} /></Match>
            <Match when={page() === "upcoming"}><Upcoming {...view} /></Match>
          </Switch>
        </Match>
      </Switch>
    </div></div>
    <Inspector open={selected()} agent={false} title={selected().startsWith("trigger:") ? trigger()?.name || "Trigger" : selected().startsWith("event:") ? "Event" : "Delivery"}
      widthKey="nebula.automationInspectorWidth" close={close}>
      <Switch fallback={<p>Selection unavailable.</p>}>
        <Match when={selected().startsWith("trigger:") && trigger()} keyed>{item => <TriggerDetail {...view} item={item} />}</Match>
        <Match when={selected().startsWith("event:") && id()} keyed>{id => <EventDetail {...view} id={id} />}</Match>
        <Match when={selected().startsWith("delivery:") && id()} keyed>{id => <DeliveryDetail {...view} id={id} />}</Match>
      </Switch>
    </Inspector>
  </div>
}
