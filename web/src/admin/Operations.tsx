import { createSignal, For, Match, onCleanup, Show, Switch } from "solid-js"
import { ArrowLeft, ArrowRight, Check, Clock3, FlaskConical, HardDrive, Lock, RefreshCw, RotateCcw, SlidersHorizontal, Workflow, Zap } from "@lucide/solid"
import { Choice, fields, type Submission } from "../AdminUI"
import { post, priorities, type Catalog } from "../catalog"
import { createAction, duration, label, request, size } from "../model"
import { createQuery } from "../query"
import { AccountDialog } from "./AccountDialog"
import { AccountSection } from "./AccountSection"
import { Projects, Restrictions } from "./ProjectPolicies"
import { settingsHref, settingsViews, type SettingsView } from "./routes"
import { activeNames, projectID, projectPolicy, resourceKey, update, type AdminState, type Settings } from "./settings"
import { estimate, rules, type Plan } from "./storage"
import "./operations.css"

type Props = { view: SettingsView; project: string; catalog?: Catalog }

export default function Operations(p: Props) {
  const admin = createQuery(() => true, () => request<AdminState>("/api/admin", { cache: "no-store" }))
  return <Switch fallback={<p role="status">Loading settings…</p>}>
    <Match when={admin.error}>{error =>
      <div role="alert" class="error">{error().message} <button class="link" onClick={admin.refetch}>Retry</button></div>
    }</Match>
    <Match when={!admin.loading && admin.data} keyed>{state =>
      <Show when={p.view === "projects" && !projectID.test(p.project)} fallback={
        <Editor initial={state} view={p.view} project={p.view === "projects" ? p.project : ""} catalog={p.catalog} reload={admin.refetch} />
      }>
        <Projects state={state} catalog={p.catalog} project={p.project} />
      </Show>
    }</Match>
  </Switch>
}

function Count(p: { name: string; label: string; value?: number; placeholder?: string; max?: number; optional?: boolean }) {
  return <label>{p.label}
    <input type="number" inputmode="numeric" name={p.name} required={!p.optional} min={p.optional ? 0 : 1}
      max={p.max ?? 2_147_483_647} value={p.value ?? ""} placeholder={p.placeholder} />
  </label>
}

function Execution(p: { state: AdminState; project: string; timeoutMs?: number }) {
  const { config } = p.state
  const system = config.settings || {}
  const project = projectPolicy(config, p.project)
  const defaults = p.project ? project : system
  const limits = p.project ? project?.limits : system
  const [queue, setQueue] = createSignal(defaults?.defaultQueue || "")
  const queues = activeNames(config.queues)
  const inherit = (value: string | number) => `Inherit (${value})`
  return <>
    <AccountSection title="Run defaults" icon={Workflow} hint={
      p.project ? <>Leave a field blank to inherit <a class="link" href={settingsHref("execution")}>coordinator settings</a>.
        Pipeline and launch options can override defaults. The stricter limit always applies.</>
      : <>Defaults apply to new runs. Projects, pipelines and individual launches can override them.
        Set exceptions in <a class="link" href={settingsHref("projects")}>Project policies</a>.</>
    }>
      <div class="op-grid">
        <Choice label="Default queue" name="defaultQueue" optional value={queue()} change={setQueue} options={queues}
          placeholder={p.project ? inherit(system.defaultQueue || "default") : "Built-in (default)"} />
        <label>Default priority
          <select name="defaultPriority">
            <option value="">{p.project ? inherit(label(system.defaultPriority || "normal")) : "Built-in (Normal)"}</option>
            <For each={priorities}>{level =>
              <option value={level} defaultSelected={level === defaults?.defaultPriority}>{label(level)}</option>
            }</For>
          </select>
        </label>
      </div>
    </AccountSection>
    <AccountSection title="Run limits" icon={Clock3} hint={<>
      Parallelism caps simultaneous steps per run. Timeouts include queue time on each execution turn.
      Use durations like <code>30s</code> or <code>10m</code>.
      <Show when={p.project && system.defaultTimeout}>{timeout => <> The default is <strong>{timeout()}</strong>.</>}</Show>
      <Show when={p.timeoutMs}>{ms => <> The server limit is <strong>{duration(ms() * 1000)}</strong>.</>}</Show>
    </>}>
      <div class="op-grid">
        <Count name="maxParallelism" label="Maximum parallel steps" value={limits?.maxParallelism} max={1_000_000} optional
          placeholder={p.project ? inherit(system.maxParallelism || "no extra limit") : "No extra limit"} />
        <label>Maximum timeout
          <input name="maxTimeout" value={limits?.maxTimeout || ""} spellcheck={false}
            placeholder={p.project ? inherit(system.maxTimeout || "server limit") : "Server limit"} />
        </label>
        <Show when={!p.project}>
          <label>Default timeout
            <input name="defaultTimeout" value={system.defaultTimeout || ""} placeholder="Server default" spellcheck={false} />
          </label>
        </Show>
      </div>
    </AccountSection>
    <Show when={p.project} fallback={<Scheduling settings={system} />}>
      <Restrictions state={p.state} project={p.project} queue={queue()} />
    </Show>
  </>
}

function Scheduling(p: { settings: Settings }) {
  return <AccountSection title="Live scheduling" icon={SlidersHorizontal} hint={
    "Limits apply to new admissions immediately. Lowering a limit leaves running work in place. Concurrent runs include those waiting for a concurrency group."
  }>
    <div class="op-grid">
      <Count name="maxRuns" label="Maximum concurrent runs" value={p.settings.maxRuns} />
      <Count name="maxReady" label="Maximum ready attempts" value={p.settings.maxReady} />
      <label>Preemption for critical work
        <select name="preemptForCritical" aria-describedby="op-preemption">
          <option value="true" defaultSelected={p.settings.preemptForCritical === true}>Enabled</option>
          <option value="false" defaultSelected={!p.settings.preemptForCritical}>Disabled</option>
        </select>
      </label>
    </div>
    <p class="hint" id="op-preemption">When enabled, critical work can interrupt an eligible step marked for restart to free capacity.</p>
  </AccountSection>
}

function Automation(p: { settings: Settings }) {
  return <>
    <AccountSection title="Event retention" icon={Clock3} hint={
      "Use 1–3,650 days. Changes apply at the next hourly sweep. Delivery retention sets how long duplicate events are ignored. After expiry the same key can create a new run."
    }>
      <div class="op-grid">
        <Count name="auditRetentionDays" label="Audit retention (days)" value={p.settings.auditRetentionDays} max={3650} />
        <Count name="deliveryRetentionDays" label="Delivery retention (days)" value={p.settings.deliveryRetentionDays} max={3650} />
      </div>
    </AccountSection>
    <AccountSection title="Source capacity" icon={Zap} hint={
      "Limits apply immediately to new events, per source. Accepted events remain pending until processed. One event delivered to several triggers counts once."
    }>
      <div class="op-grid">
        <Count name="maxPendingEvents" label="Maximum pending events" value={p.settings.maxPendingEvents} />
        <Count name="maxPendingBytes" label="Maximum pending bytes" value={p.settings.maxPendingBytes} max={Number.MAX_SAFE_INTEGER} />
      </div>
    </AccountSection>
  </>
}

function Retention(p: { state: AdminState }) {
  const policy = p.state.config.retention || {}
  const labels = Object.fromEntries(rules)
  function age(key: typeof rules[number][0]) {
    return <label>{labels[key]}<input name={key} value={policy[key] || ""} placeholder="Off" spellcheck={false} /></label>
  }
  return <>
    <AccountSection title="Run history" icon={Clock3} hint={<>
      Cleanup runs at startup and hourly. The next cleanup can permanently remove data.
      Enter whole days (<code>30d</code>) or a duration of at least 1s (<code>36h</code>, <code>15m</code>).
      Leave an age blank to turn its rule off.
    </>}>
      <div class="op-grid">
        {age("runs")}
        <Count name="keepLast" label="Keep last per pipeline" value={policy.keepLast} placeholder="0" optional />
        {age("logs")}
        {age("previews")}
      </div>
      <p class="hint">Keep last protects recent completed runs, but their logs and previews can still expire. Pins protect the entire run tree.</p>
    </AccountSection>
    <AccountSection title="Stored files" icon={HardDrive} hint={
      <a class="link ac-jump" href="#@storage">View storage usage <ArrowRight /></a>
    }>
      <div class="op-grid">{age("revisions")}{age("unusedArtifacts")}</div>
    </AccountSection>
  </>
}

function Preview(p: { plan: ReturnType<typeof estimate> }) {
  const { payload, store, pins, summary, notes } = p.plan
  return <section class="op-preview">
    <strong role="status">Cleanup preview · No changes made</strong>
    <p>{summary.runs.toLocaleString()} runs, {summary.logs.toLocaleString()} log batches, {summary.previews.toLocaleString()} previews,{" "}
      {summary.revisions.toLocaleString()} revisions and {summary.bundles.toLocaleString()} bundles eligible for removal.
      {" "}{pins.toLocaleString()} pinned runs protected.</p>
    <p>Estimated reclaimable: <strong>{size(payload.reclaimable)}</strong> in database payload
      {store.rows.length ? <> and <strong>{size(store.reclaimable)}</strong> in store files</> : " · Store files not measured"}.</p>
    <For each={notes}>{note => <p class="hint">{note}</p>}</For>
  </section>
}

function Editor(p: Props & { initial: AdminState; reload: () => void }) {
  const [state, replace] = createSignal(p.initial)
  const [dirty, setDirty] = createSignal(false)
  const [notice, notify] = createSignal("")
  const [plan, setPlan] = createSignal<ReturnType<typeof estimate>>()
  const [removing, remove] = createSignal(false)
  const [intent, setIntent] = createSignal("")
  const action = createAction()
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  const retention = p.view === "retention"
  const key = resourceKey(p.view, p.project)
  const owner = () => state().owners?.[key]
  const title = p.project ? `Project policy · ${p.project}` : settingsViews.find(tab => tab.id === p.view)!.name
  function edit(changed: boolean) {
    setDirty(changed)
    setIntent("")
    notify("")
    setPlan(undefined)
  }
  function run(op: "save" | "remove" | "preview", data: Record<string, string>) {
    if (action.busy() || (owner() && op !== "preview")) return
    remove(false)
    setIntent(op)
    notify("")
    void action.run(async () => {
      if (op === "preview") {
        setPlan(undefined)
        const policy = owner() ? state().config.retention : update(state(), "retention", data).config.retention
        if (!rules.some(([key]) => policy?.[key])) throw new Error("Enter at least one retention age to preview cleanup.")
        const result = await post<Plan>("/api/storage/plan", policy, controller.signal)
        if (!controller.signal.aborted) setPlan(estimate(result))
        return
      }
      const body = op === "remove" ? { version: state().version, config: {}, remove: [key] }
        : update(state(), p.view, data, p.project)
      const result = await post<AdminState>("/api/admin", body, controller.signal)
      if (controller.signal.aborted) return
      replace(result)
      edit(false)
      notify(op === "remove" ? "Project policy removed." : `Saved · Version ${result.version}`)
    })
  }
  function submit(e: Submission) {
    run(e.submitter?.getAttribute("value") === "preview" ? "preview" : "save", fields(e))
  }
  function reload() {
    if (!dirty() || confirm("Discard unsaved edits and reload settings?")) p.reload()
  }
  return <form class="op-editor" onSubmit={submit} autocomplete="off" onInput={e => {
    if (!(e.target instanceof HTMLInputElement && e.target.type === "search")) edit(true)
  }}>
    <div class="op-heading">
      <Show when={p.project}>
        <a class="link" href={settingsHref("projects")}><ArrowLeft />All projects</a>
        <h2>{p.project}</h2>
      </Show>
      <span class="hint">Version {state().version}</span>
      <button type="button" class="link" disabled={action.busy()} onClick={reload}><RefreshCw />Reload</button>
    </div>
    <Show when={owner()}>{source =>
      <div class="op-owner"><Lock /><span>Read-only · Managed by <strong>{source()}</strong>. Edit the manifest to change this policy.</span></div>
    }</Show>
    <fieldset class="op-fields" disabled={!!owner() || action.busy()} aria-label={title}>
      <Show when={state()} keyed>{current =>
        <Switch fallback={<Execution state={current} project={p.project} timeoutMs={p.catalog?.timeoutMs} />}>
          <Match when={retention}><Retention state={current} /></Match>
          <Match when={p.view === "automation"}><Automation settings={current.config.settings || {}} /></Match>
        </Switch>
      }</Show>
    </fieldset>
    <Show when={plan()} keyed>{plan => <Preview plan={plan} />}</Show>
    <Show when={intent() && action.error()}>{error =>
      <div role="alert" class="error">{error()}<Show when={error().startsWith("HTTP 409:")}>
        {" "}<button type="button" class="link" onClick={reload}>Reload latest and review</button>
      </Show></div>
    }</Show>
    <Show when={!owner() || retention}>
      <div class="form-end">
        <Show when={notice()}><span role="status" class="op-saved"><Check />{notice()}</span></Show>
        <Show when={!owner() && p.project && projectPolicy(state().config, p.project)}>
          <button type="button" class="access-danger" disabled={action.busy()} aria-haspopup="dialog" onClick={() => remove(true)}>Remove policy</button>
        </Show>
        <Show when={dirty()}>
          <button type="button" class="link" disabled={action.busy()} onClick={() => { replace({ ...state() }); edit(false) }}>
            <RotateCcw />Reset
          </button>
        </Show>
        <Show when={retention}>
          <button type="submit" class="launch-link" value="preview" disabled={action.busy()}>
            <FlaskConical />{intent() === "preview" && action.busy() ? "Previewing…" : "Preview cleanup"}
          </button>
        </Show>
        <Show when={!owner()}>
          <button type="submit" class="primary" value="save" disabled={action.busy() || !dirty()}>
            {intent() === "save" && action.busy() ? "Saving…" : p.project ? "Save policy" : "Save settings"}
          </button>
        </Show>
      </div>
    </Show>
    <Show when={removing()}>
      <AccountDialog title="Remove project policy?" close={() => remove(false)}>
        <p><strong>{p.project}</strong> will inherit coordinator defaults and lose its project restrictions.</p>
        <footer>
          <button type="button" class="launch-link" onClick={() => remove(false)}>Cancel</button>
          <button type="button" class="access-danger" onClick={() => run("remove", {})}>Remove policy</button>
        </footer>
      </AccountDialog>
    </Show>
  </form>
}
