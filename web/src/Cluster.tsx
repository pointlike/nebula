import { createEffect, createMemo, createSignal, onSettled, Show } from "solid-js"
import { X } from "@lucide/solid"
import { post } from "./catalog"
import { ownsKeyboard } from "./keyboard"
import { runHref } from "./model"
import "./cluster.css"
import { Agents } from "./cluster/Agents"
import { Queues, WorkInspector } from "./cluster/Queues"
import { Inspector } from "./cluster/Inspector"
import { createPoll } from "./cluster/poll"
import { createManagement } from "./cluster/ResourceControls"
import { Dialog } from "./cluster/ui"
import {
  clusterRoute, executing, pageSize, queueHref, selectedWork, snapshot, workHref,
  type Queue, type Response, type Snapshot, type View,
} from "./cluster/types"

type Question = { title: string; message: string; action: string; apply: () => void }
type Props = { hash: string; now: number; memory: Map<string, unknown>; backlog: (queues: Queue[]) => void }

export default function Cluster(p: Props) {
  const route = createMemo(() => clusterRoute(p.hash))
  const [answer, setAnswer] = createSignal<{ url: string; list: string; data: Snapshot; received: number }>()
  const [busy, setBusy] = createSignal(false)
  const [actionError, report] = createSignal("")
  const [question, ask] = createSignal<Question>()
  const lifetime = new AbortController()
  const { watch, refresh, cancel, error, stale } = createPoll<Response>(() => route().url, busy, raw => {
    const { url, list, name, tab, offset, selected } = route()
    const result = snapshot(raw)
    setAnswer({ url, list, data: result, received: Date.now() * 1000 })
    p.backlog(result.queues)
    // Pagination follows a shrinking backlog without stranding the last page.
    if (!selected && offset && offset >= result.total) {
      location.replace(queueHref(name, tab, Math.floor(Math.max(0, result.total - 1) / pageSize) * pageSize))
    }
  }, () => p.backlog([]))
  const current = () => answer()?.url === route().url
  const queues = createManagement("queues", () => route().queues, name => {
    if (name !== route().name) location.hash = queueHref(name)
    else void refresh()
  })
  // Keep the list and its focus mounted while opening or closing a step.
  const data = createMemo(() => answer()?.list === route().list ? answer()?.data : undefined)
  // Use the coordinator's clock for wait times. Do not advance stale readings.
  const now = createMemo(() => {
    const a = answer()
    if (!a) return p.now
    return a.data.at + (stale() ? 0 : Math.max(0, Math.floor((p.now - a.received) / 1e6)) * 1e6)
  })
  const work = createMemo(() => selectedWork(data(), route()))
  const close = () => location.replace(route().base)
  createEffect(() => route().url, () => {
    if (!data()) setAnswer(undefined)
    report("")
    return watch(route().queues ? 1500 : 4000)
  })
  createEffect(() => p.hash, () => ask())
  // Follow the same physical attempt through dispatch and execution. A retry
  // has a different identity and must not silently inherit its controls.
  createEffect(work, w => {
    if (w && executing(w) && route().tab === "queued") location.replace(workHref(w))
  })

  async function control(action: string, id: string, value?: string) {
    if (busy() || stale() || !current()) return
    cancel()
    setBusy(true)
    report("")
    try {
      await post("/api/control", { action, id, value }, lifetime.signal)
    } catch (e) {
      if (!lifetime.signal.aborted) report((e as Error).message)
    } finally {
      await refresh()
      setBusy(false)
    }
  }
  const view: View = {
    get data() { return data()! },
    get now() { return now() },
    get stale() { return stale() || !current() },
    get busy() { return busy() },
    confirm: (title, message, action, apply) => ask({ title, message, action, apply }),
    control, refresh,
  }
  let container!: HTMLDivElement
  const scroll = () => container.querySelector<HTMLElement>(".catalog")
  onSettled(() => {
    const remember = (e: Event) => {
      if (e.target instanceof HTMLElement && e.target.classList.contains("catalog")) {
        p.memory.set("scroll:" + route().base, e.target.scrollTop)
      }
    }
    const escape = (e: KeyboardEvent) => {
      if (e.key === "Escape" && route().selected && !e.defaultPrevented && !ownsKeyboard(e)) close()
    }
    container.addEventListener("scroll", remember, true)
    window.addEventListener("keydown", escape)
    return () => {
      lifetime.abort()
      window.removeEventListener("keydown", escape)
      container.removeEventListener("scroll", remember, true)
      p.backlog([])
    }
  })
  createEffect(() => data() && route().base, base => {
    const el = scroll()
    if (base && el) el.scrollTop = Number(p.memory.get("scroll:" + base)) || 0
  })
  const message = () => error() ? `${data() ? "Cluster data may be stale." : "Cluster unavailable. Retrying…"} ${error()}` : actionError()
  const warning = () => <Show when={message()}>{text => <div class="cx-error error" role="alert">{text()}</div>}</Show>
  return <>
    {warning()}
    <div class="cx-main" ref={container}>
      <Show when={data()} fallback={<Show when={!error()}><div role="status" class="blank">Loading cluster…</div></Show>}>
        <Show when={route().queues} fallback={
          <Agents {...view} memory={p.memory} tab={route().tab} selected={route().selected} detail={route().detail} close={close} />
        }>
          <div class="catalog scroll"><div class="catalog-body cluster">
            <Queues {...view} admin={queues} memory={p.memory} name={route().name} tab={route().tab} selected={route().selected} offset={route().offset} />
          </div></div>
          <Inspector open={route().selected} title={work()?.step || "Step details"} agent={false} close={close}>
            {warning()}
            <Show when={work()} fallback={
              <Show when={current()} fallback={<p role="status">Loading step…</p>}>
                <p role="status">This attempt is no longer queued or running.</p>
                <Show when={route().selection}>{s => <a class="link" href={runHref(s().run, s().invocation)}>View step in run</a>}</Show>
              </Show>
            }>{w => <WorkInspector {...view} work={w()} />}</Show>
          </Inspector>
        </Show>
      </Show>
    </div>
    <Show when={question()} keyed>{q =>
      <Dialog label={q.title} class="cx-modal" close={() => ask()}>
        <section>
          <div class="finder-head"><h2>{q.title}</h2><button class="icon" aria-label="Close" onClick={() => ask()}><X /></button></div>
          <p>{q.message}</p>
          <footer class="run-actions">
            <button onClick={() => ask()}>Cancel</button>
            <button class="primary" disabled={view.busy || view.stale} onClick={() => { ask(); q.apply() }}>{q.action}</button>
          </footer>
        </section>
      </Dialog>
    }</Show>
  </>
}
