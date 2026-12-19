import { createEffect, createMemo, createSignal, For, lazy, Match, Show, Switch, untrack } from "solid-js"
import { api, canRun, href, key, post, type Catalog, type Pipeline, type Revision } from "./catalog"
import { label, request, type Run } from "./model"
import { ExecutionDefaults, LaunchForm } from "./Launch"
import { PipelineConfiguration } from "./LaunchConfiguration"
import { PipelineCatalog } from "./PipelineCatalog"
import { PipelineHeader, PipelineHistory } from "./PipelineDetails"
import { PipelineRevisions } from "./PipelineRevisions"
import { Insights } from "./insightRoutes"
import { createQuery } from "./query"
import "./pipelineForms.css"

const Automation = lazy(() => import("./automation/Automation"))

type Props = {
  catalog: Catalog; runs: Run[]; hasMore: boolean; admin: boolean; managed?: boolean; hash: string; now: number; refresh: () => void
}
type Selected = Props & { pipe: Pipeline }

function Settings(p: Selected) {
  // Save the version the user actually edited, even if a publication
  // arrives through SSE while the form is open.
  const original = untrack(() => p.pipe)
  const [message, setMessage] = createSignal("")
  const [busy, setBusy] = createSignal(false)
  async function save(e: SubmitEvent & {currentTarget: HTMLFormElement}) {
    e.preventDefault()
    if (busy()) return
    const form = new FormData(e.currentTarget)
    setBusy(true)
    try {
      await post(api(p.pipe) + "/settings", {
        version: original.version, current: original.current, state: form.get("state"),
        queue: form.get("queue"), priority: form.get("priority"), allowRun: p.admin ? form.has("allowRun") : undefined,
      })
      p.refresh()
      location.hash = href(p.pipe)
    } catch (e) { setMessage((e as Error).message); setBusy(false) }
  }
  return <form class="sheet form-shell" onSubmit={save}>
    <h3>Execution defaults</h3>
    <ExecutionDefaults entry={original} queues={p.catalog.queues} priority={original.priority} queue={original.queue} />
    <label>Pipeline state
      <select name="state">
        <For each={["active", "disabled", "archived"]}>{state => <option value={state} defaultSelected={original.state === state}>{label(state)}</option>}</For>
      </select>
    </label>
    <p>Disabling stops new launches. Archiving also hides this pipeline from the default list. Existing runs continue.</p>
    <Show when={p.admin}>
      <label class="inline"><input type="checkbox" name="allowRun" defaultChecked={original.allowRun} /> Allow runner credentials to launch the current revision</label>
    </Show>
    <Show when={message()}><div role="alert" class="error">{message()}</div></Show>
    <div class="form-end"><a href={href(p.pipe)}>Cancel</a><button type="submit" class="primary" disabled={busy()}>Save settings</button></div>
  </form>
}

function Header(p: Selected & { page: string }) {
  const maintain = () => p.admin || p.catalog.permissions?.[key(p.pipe)]?.includes("maintain")
  const tabs = createMemo(() => ["overview", "runs", ...(p.admin ? ["insights"] : []), "revisions",
    ...(p.admin ? ["triggers"] : []), ...(maintain() ? ["settings"] : [])])
  return <PipelineHeader {...p} tabs={tabs()} />
}

function Details(p: Selected) {
  const page = createMemo(() => p.hash.split("?")[0].split("/")[3] || "overview")
  const revisionClock = createMemo(() => Math.floor(p.now / 1e6) * 1e6)
  const maintain = () => p.admin || p.catalog.permissions?.[key(p.pipe)]?.includes("maintain")
  // Only the revision list follows publications. A launch stays pinned to
  // the revision and schema that the user started editing.
  const source = createMemo(() => {
    const route = page() === "run" ? canRun(p.pipe, p.admin) && p.hash
      : page() === "revisions" && `${key(p.pipe)}:${p.pipe.version}`
    if (route) return { route, url: api(p.pipe), current: p.pipe.current }
  }, { equals: (a, b) => a?.route === b?.route })
  const entries = createQuery(source, async ({ url, route, current }) =>
    ({ route, current, list: await request<Revision[]>(url) }))
  return <>
    <Show when={page() !== "run"}>
      <Header {...p} page={page()} />
    </Show>
    <Switch fallback={<PipelineHistory pipe={p.pipe} overview now={p.now} />}>
      <Match when={page() === "runs"}><PipelineHistory pipe={p.pipe} overview={false} now={p.now} /></Match>
      <Match when={page() === "insights"}>
        <p>Insights require administrator access.</p>
      </Match>
      <Match when={page() === "settings" && maintain()}>
        <Show when={p.admin}><PipelineConfiguration pipe={p.pipe} /></Show>
        <Settings {...p} />
      </Match>
      <Match when={page() === "run" && !canRun(p.pipe, p.admin)}>
        <p>Launching is unavailable for this pipeline. <a class="link" href={href(p.pipe)}>Back to pipeline</a></p>
      </Match>
      <Match when={source() && entries.error}>{error =>
        <p class="error" role="alert">{error().message} <button class="link" onClick={entries.refetch}>Retry</button></p>
      }</Match>
      <Match when={page() === "run"}>
        <Show when={!entries.loading && entries.data?.route === p.hash && entries.data} keyed
          fallback={<p class="form-shell" role="status">Loading revisions…</p>}>{entry =>
          <LaunchForm pipe={p.pipe} admin={p.admin} catalog={p.catalog} revisions={entry.list} now={revisionClock()}
            current={entry.current} query={new URLSearchParams(entry.route.split("?")[1])} />
        }</Show>
      </Match>
      <Match when={page() === "revisions"}>
        <Show when={entries.data} fallback={<p role="status">Loading revisions…</p>}>{list =>
          <PipelineRevisions {...p} entries={list().list} now={revisionClock()}
            revision={new URLSearchParams(p.hash.split("?")[1]).get("revision") || undefined} />
        }</Show>
      </Match>
    </Switch>
  </>
}

export default function Pipelines(p: Props) {
  const route = createMemo(() => p.hash.split("?")[0])
  const selection = createMemo(() => {
    const [,project,pipe] = route().split("/")
    return route().startsWith("@pipelines/") && pipe ? `${project}/${pipe}` : ""
  })
  const pipe = createMemo(() => p.catalog.pipelines.find(item => key(item) === selection()))
  let scroll!: HTMLDivElement
  createEffect(route, () => { if (scroll) scroll.scrollTop = 0 })
  const automation = createMemo(() => p.admin && (["@triggers", "@sources"].includes(route().split("/")[0]) ||
    route().split("/")[3] === "triggers" && !!pipe()))
  return <Switch fallback={
    <div ref={scroll} class={route().startsWith("@pipelines") ? "catalog scroll pipelines" : "catalog scroll"}>
      <div class="catalog-body">
        <For each={p.catalog.diagnostics}>{message => <div class="error">{message}</div>}</For>
        <Switch fallback={<PipelineCatalog {...p} />}>
          <Match when={selection()}>
            <Show when={pipe() && selection()} keyed fallback={<p>Pipeline not found. <a href="#@pipelines">Browse pipelines</a></p>}>{_id =>
              <Details {...p} pipe={pipe()!} />
            }</Show>
          </Match>
        </Switch>
      </div>
    </div>
  }>
    <Match when={automation()}>
      <Automation catalog={p.catalog} hash={p.hash} runs={p.runs} pipe={pipe()}>
        <Show when={pipe()}>{item => <Header {...p} pipe={item()} page="triggers" />}</Show>
      </Automation>
    </Match>
    <Match when={p.admin && route().split("/")[3] === "insights" && pipe()}>{entry =>
      <Insights hash={p.hash} runs={p.runs} pipe={entry()} coordinator>
        <Header {...p} pipe={entry()} page="insights" />
      </Insights>
    }</Match>
  </Switch>
}
