import { createMemo, createSignal, For, onSettled, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import {
  ArrowRight, ChevronDown, ChevronRight, ChevronUp, Clock3, Cpu, Download, History, RotateCw, Server,
  SlidersHorizontal, SquareTerminal,
} from "@lucide/solid"
import { Tabs } from "./Tabs"
import { post } from "./catalog"
import {
  CopyButton, createAction, dateTime, deadline, duration, elapsed, label, measured, Resources, runHref, scheduleKind,
  Selection, size, Status, queuedSince, Step, stepStatus, stepType, time, UsageDetails, UsageDisclosure, Values,
} from "./model"
import { artifacts, Artifacts, RunArtifacts } from "./Artifacts"
import { LogViewer, type Logs } from "../logs/LogViewer"
import { inspectStep } from "./InspectorLayout"
import { ForecastLine } from "./RunEstimate"
import { Context, Fact, Fold, Identity, Timestamp } from "./PropertyFields"
import { commandText, dependencies, implicitHost, outputSummary, relatedStep, stepAt } from "./stepInfo"
import "./inspector.css"

export function stepName(nodes: Step[], id: number) {
  return stepAt(nodes, id)?.name ?? `#${id}`
}

export type StepContext = Selection & {
  node: Step; values?: Values; canReadPreviews: boolean; signalRun?: string
  previous?: number; next?: number; runID: string; canReadArtifacts: boolean; live: boolean; rerun?: () => void
  canReadOptions: boolean; dependents: number[]
}

type InspectorProps = StepContext & {
  logs?: Logs; tab: string; change: (tab: string) => void
}

function Properties(p: { children: JSX.Element }) {
  return <div class="properties" data-scope="step"><div class="prop-body">{p.children}</div></div>
}

function wait(node: Step) {
  return node.kind === "child" || node.kind === "signal"
}

function StepIdentity(p: StepContext) {
  // Keep the same arrow focused across the keyed step change when possible.
  function move(button: HTMLButtonElement, id?: number) {
    if (!id) return
    const area = button.closest<HTMLElement>(".property-body")
    const name = button.getAttribute("aria-label")
    p.select(id)
    onSettled(() => {
      if (!area?.isConnected) return
      // At the first or last step the browser blurs the disabled arrow.
      const arrow = area.querySelector<HTMLElement>(`[aria-label="${name}"]:enabled`)
      const target = arrow ?? area
      target.focus({ preventScroll: true })
    })
  }
  function runtime() {
    const n = p.node
    if (n.reusedFrom) return
    if (n.durationUs != null) return duration(n.durationUs)
    if (n.startedAt) return elapsed(n, n.endedAt || p.run.endedAt || p.now, wait(n) ? p.run.endedAt : undefined)
  }
  return <Identity title={p.node.name} id={String(p.node.id)} status={stepStatus(p.node, p.run)} runtime={runtime()}
    actions={<>
      <Show when={p.rerun}>
        <button type="button" class="icon" title="Rerun from here" aria-label="Rerun from here" onClick={() => p.rerun?.()}>
          <RotateCw />
        </button>
      </Show>
      <Show when={p.node.id} keyed>{id =>
        <CopyButton what="step link" value={new URL(runHref(p.runID, id), location.href).href} />
      }</Show>
      <button type="button" class="icon" title="Previous step" aria-label="Previous step" disabled={!p.previous}
        onClick={e => move(e.currentTarget, p.previous)}><ChevronUp /></button>
      <button type="button" class="icon" title="Next step" aria-label="Next step" disabled={!p.next}
        onClick={e => move(e.currentTarget, p.next)}><ChevronDown /></button>
    </>} />
}

function Payload(p: { value: unknown; digest?: string; filename: string; fallback: string }) {
  const json = createMemo(() => JSON.stringify(p.value, null, 2))
  return <>
    <Show when={p.digest}>{hash => <div class="payload-hash">
      <code>sha256:{hash()}</code><CopyButton what="digest" value={`sha256:${hash()}`} />
    </div>}</Show>
    <Show when={p.value !== undefined} fallback={<p class="missing">{p.fallback}</p>}>
      <div class="payload">
        <pre>{json()}</pre>
        <div>
          <CopyButton what="JSON" value={json()} />
          <a class="icon" title="Download JSON" href={`data:application/json;charset=utf-8,${encodeURIComponent(json())}`} download={p.filename}><Download /></a>
        </div>
      </div>
    </Show>
  </>
}

export function StepValue(p: Pick<StepContext, "values" | "node" | "runID"> & { output: boolean }) {
  const filename = () => `${p.runID}-step-${p.node.id}`
  return <Show when={p.output} fallback={
    <Payload value={p.values?.input} digest={p.values?.inputHash} filename={`${filename()}-input.json`}
      fallback={p.values?.inputHash ? "Only the input digest was recorded." : "No handler input."} />
  }>
    <Payload value={p.values?.output} digest={p.values?.outputHash} filename={`${filename()}-output.json`}
      fallback={p.values?.size ? `Output preview unavailable (${size(p.values.size)}).` : "No output recorded."} />
  </Show>
}

function recoveryPolicy(node: Step) {
  return node.recovery === "repeat" ? `Repeat · ${node.recoveries ?? 0} of 1 used` : "Stop · no repeats allowed"
}

function RecoveryDetails(p: { node: Step; pending: boolean }) {
  function decision() {
    if (p.node.recovery !== "repeat") return "Without a verified result, recovery stops. This step was not marked safe to repeat."
    if (p.node.recoveries) return "Without a verified result, recovery stops. The one allowed repeat has already been used."
    return "If the result is lost, this step may run once more."
  }
  return <section class="recovery" aria-label="Step recovery">
    <div>
      <strong>Attempt {p.node.attempts ?? "—"}</strong>
      <span>Prior agent: {p.node.agent || "local"}</span>
      <span>Recovery policy: {recoveryPolicy(p.node)}</span>
      <Show when={p.node.authorizedAt}>{at => <span>Authorized: {dateTime(at())}</span>}</Show>
    </div>
    <Show when={p.pending} fallback={
      <p>Outcome unknown. This attempt may have taken effect. An indeterminate failure does not schedule a recovery repeat.</p>
    }>
      <p>This attempt may have taken effect. {p.node.agent && p.node.agent !== "local" && "The coordinator checks for a receipt on restart. "}{decision()}</p>
    </Show>
  </section>
}

function SendSignal(p: { run: string; node: Step }) {
  const action = createAction()
  const [receipt, setReceipt] = createSignal("")
  function submit(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const form = new FormData(e.currentTarget)
    void action.run(async () => {
      const result = await post<{ id: string; status: string }>("/api/signal", {
        run: p.run, name: p.node.name, key: p.node.signalKey, id: String(form.get("id")).trim(),
        data: JSON.parse(String(form.get("data"))),
      })
      setReceipt(`${result.id} · ${result.status}`)
    })
  }
  return <div class="catalog signal-form">
    <Show when={!receipt()} fallback={<p role="status">{receipt()}</p>}>
      <form onSubmit={submit}>
        <label>Message ID<input name="id" required placeholder="review-1" /></label>
        <label>Signal data (JSON)<input name="data" required spellcheck={false} value="null" /></label>
        <button class="primary" type="submit" disabled={action.busy()}>Send signal</button>
      </form>
      <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    </Show>
  </div>
}

function WaitInfo(p: { node: Step; signalRun?: string }) {
  const child = () => p.node.kind === "child"
  return <>
    <dl>
      <Fact name={child() ? "Child run" : "Signal name"}>{p.node.name}</Fact>
      <Show when={child()} fallback={<>
        <Fact name="Signal key"><Show when={p.node.signalKey} fallback="—">{key =>
          <><code>{key()}</code><CopyButton what="signal key" value={key()} /></>
        }</Show></Fact>
        <Fact name="Deadline"><Show when={deadline(p.node.deadline)} fallback="—">{at => dateTime(at())}</Show></Fact>
      </>}>
        <Fact name="Child run ID"><Show when={p.node.childId} fallback="Unavailable">{id => <>
          <a class="link" href={runHref(id())} title="Open child run"><code>{id()}</code></a>
          <CopyButton what="child run ID" value={id()} />
        </>}</Show></Fact>
      </Show>
    </dl>
    <Show when={!child() && p.node.status === "waiting" && !p.node.signalStatus && p.node.signalKey && p.signalRun} keyed>{id =>
      <SendSignal run={id} node={p.node} />
    }</Show>
  </>
}

type SummaryProps = StepContext & {
  viewLogs?: () => void; viewOutput?: () => void; viewArtifacts?: () => void; treeSize?: number
}

function Notice(p: SummaryProps & { foldCommand?: boolean }) {
  const status = () => stepStatus(p.node, p.run)
  const last = () => status() === "failed" ? p.node.history?.at(-1) : undefined
  const failure = () => p.node.failure ?? last()?.failure
  const error = () => p.canReadPreviews ? p.node.error || last()?.error : undefined
  const command = createMemo(() => p.canReadPreviews && p.node.kind === "step" && stepType(p.node) === "exec" && commandText(p.values?.input))
  const related = createMemo(() => relatedStep(p.node, p.nodes, p.run.totals?.issue))
  const result = createMemo(() => {
    if (!p.canReadPreviews || p.node.status !== "passed") return
    if (p.treeSize != null) return `Output tree · ${size(p.treeSize)}`
    return outputSummary(p.values?.output)
  })
  return <div class="prop-section prop-summary">
    <Show when={status() === "unknown" || failure()?.kind === "indeterminate"}>
      <RecoveryDetails node={p.node} pending={status() === "unknown"} />
    </Show>
    <Show when={failure() || error()}>
      <Context tone="failed" title={failure()?.exitCode != null ? `Exit code ${failure()?.exitCode}` : label(failure()?.kind ?? status())}
        message={error()} copy />
    </Show>
    <Show when={p.viewLogs && status() === "failed"}>
      <button class="link step-output-link" onClick={() => p.viewLogs?.()}>View step logs <ArrowRight /></button>
    </Show>
    <Show when={related()} fallback={
      <Show when={status() === "blocked"}><Context tone="blocked" title="This step was blocked when the run failed." /></Show>
    }>{target =>
      <Context tone={status()} title={target().title} message={stepName(p.nodes, target().id)}
        inspect={() => p.select(target().id)} />
    }</Show>
    <Show when={result()}>{text =>
      <Context tone={status()} title="Result" message={text()} inspect={p.treeSize != null ? p.viewArtifacts : p.viewOutput} />
    }</Show>
    <Show when={command()}>{argv => {
      const line = () => <div><SquareTerminal /><code>{argv()}</code><CopyButton what="command" value={argv()} /></div>
      return <Show when={p.foldCommand} fallback={<div class="prop-command"><h3>Command</h3>{line()}</div>}>
        <details class="prop-command"><summary>Command</summary>{line()}</details>
      </Show>
    }}</Show>
    <Show when={!wait(p.node) && deadline(p.node.deadline)}>{at =>
      <div class="deadline"><Clock3 />
        {p.node.kind === "timer" ? "Deadline" : `${scheduleKind(p.node.history?.at(-1) ?? p.node)} · Attempt ${1 + (p.node.attempts || 0)} due`} · {dateTime(at())}
      </div>
    }</Show>
    <Show when={p.live}><ForecastLine run={p.run} node={p.node} now={p.now} /></Show>
  </div>
}

// The Developer console's Overview can also be the only surface for a wait.
export function StepSummary(p: StepContext) {
  return <Properties>
    <Notice {...p} foldCommand select={id => inspectStep(id, p.select)} />
    <Show when={wait(p.node)}><WaitInfo node={p.node} signalRun={p.signalRun} /></Show>
  </Properties>
}

function StepTiming(p: StepContext) {
  const queued = () => queuedSince(p.node, p.run)
  // The trace omits zero counters. For a started attempt or a queue
  // timeout, the queue interval has already been measured.
  const measuredQueue = () => p.node.queueUs ?? (p.node.kind === "step" &&
    (p.node.startedAt || p.node.failure?.kind === "queue-timeout") ? 0 : undefined)
  return <Show when={!p.node.reusedFrom && (p.node.startedAt || p.node.endedAt || queued() || measuredQueue() != null)}>
    <div class="prop-section prop-step-time">
      <div class="prop-heading"><h3>Timing</h3></div>
      <dl>
        <Show when={p.node.startedAt}>{at => <Fact name="Started"><Timestamp at={at()} /></Fact>}</Show>
        <Show when={p.node.endedAt}>{at => <Fact name="Finished"><Timestamp at={at()} /></Fact>}</Show>
        <Show when={queued() || measuredQueue() != null}>
          <Fact name="Queue time">{queued() ? duration(p.now - queued()!, true) : duration(measuredQueue())}</Fact>
        </Show>
      </dl>
    </div>
  </Show>
}

function Execution(p: Pick<StepContext, "node" | "run" | "signalRun">) {
  return <div class="prop-section">
    <h3>Execution</h3>
    <Show when={!wait(p.node)} fallback={
      <Show when={p.node} keyed>{node => <WaitInfo node={node} signalRun={p.signalRun} />}</Show>
    }>
      <dl>
        <Show when={p.node.agent}><Fact name="Agent"><Server />{p.node.agent}</Fact></Show>
        <Fact name="Handler"><code>{p.node.handler || (p.node.kind === "step" ? p.node.name : p.node.kind)}</code></Fact>
        <Show when={p.node.kind === "step" && !p.node.reusedFrom}><Fact name="Attempts">{p.node.attempts ?? 0}</Fact></Show>
        <Show when={p.node.reusedFrom}>{from =>
          <Fact name="Reused from"><Show when={p.run.rerun} fallback={`Step #${from()}`}>{r =>
            <a class="link" href={runHref(r().source, from())}>#{from()} · {r().source}</a>
          }</Show></Fact>
        }</Show>
      </dl>
    </Show>
  </div>
}

function Dependencies(p: StepContext) {
  const inputs = createMemo(() => dependencies(p.node))
  const complete = () => p.nodes.length === p.run.totals?.count
  const links = (name: string, ids: number[]) => <Show when={ids.length}>
    <div class="prop-links">
      <span>{name}</span>
      <For each={ids}>{id => {
        const node = () => stepAt(p.nodes, id)
        return <button type="button" title={`Inspect step #${id}`} onClick={() => p.select(id)}>
          <Show when={node()}>{n => <Status value={stepStatus(n(), p.run)} />}</Show>
          <span>{node()?.name ?? `Step #${id}`}</span><ChevronRight />
        </button>
      }}</For>
    </div>
  </Show>
  return <div class="prop-section">
    <h3>Dependencies</h3>
    {links("Depends on", inputs())}
    {links(complete() ? "Required by" : "Required by (this page)", p.dependents)}
    <Show when={!inputs().length && !p.dependents.length}>
      <p class="prop-note">{complete() ? "No connected steps." : "No connected steps on this page."}</p>
    </Show>
  </div>
}

function ImageReference(p: { image: string; requested?: boolean }) {
  return <Fact name={p.requested ? "Requested image" : "Image"}>
    <code>{p.image}</code><CopyButton what={p.requested ? "requested image" : "image"} value={p.image} />
  </Fact>
}

function EnvironmentDetails(p: StepContext) {
  const env = () => p.node.options?.environment
  const pin = () => env()?.pin
  const container = () => pin()?.executor === "container"
  const image = () => container() && (pin()?.image || env()?.image)
  const network = () => container() ? pin()?.network ?? env()?.network : "host"
  const host = () => implicitHost(p.node, p.canReadOptions)
  return <Show when={env() || host()}>
    <Fold name="Environment" icon={<Server />} hint={env()?.name || "Host"}>
      <dl aria-label="Execution environment">
        <Show when={env()?.name}>{name => <Fact name="Name">{name()}</Fact>}</Show>
        <Show when={pin() || host()}>
          <Fact name="Executor">{label(pin()?.executor ?? "host")}
            <Show when={pin()?.executor === "host"}><small>Operator override</small></Show>
          </Fact>
          <Show when={pin()}>{target => <Fact name="Platform">{target().os}/{target().arch}</Fact>}</Show>
          <Fact name="Network">{network()}
            <Show when={env()?.network && env()?.network !== network()}> (requested: {env()?.network})</Show>
          </Fact>
          <Fact name="Isolation">{container()
            ? "Read-only root · Private workspace · Dropped capabilities"
            : "Trusted host · Not isolated"}</Fact>
        </Show>
        <Show when={env() && !pin()}><Fact name="Requested network">{env()?.network}</Fact></Show>
        <Show when={image()}>{ref => <ImageReference image={ref()} />}</Show>
        <Show when={env()?.image !== image() && env()?.image}>{ref => <ImageReference image={ref()} requested />}</Show>
      </dl>
    </Fold>
  </Show>
}

function Reserved(p: { request: Resources; preferred?: number }) {
  return <>
    <p class="prop-note">Reserved</p>
    <dl>
      <Fact name="CPU">{p.request.cpuMillis / 1000} {p.request.cpuMillis === 1000 ? "core" : "cores"}
        <Show when={p.preferred && p.preferred > p.request.cpuMillis}> ({p.preferred! / 1000} preferred)</Show>
      </Fact>
      <Show when={p.request.memory}>{n => <Fact name="Memory">{size(n())}</Fact>}</Show>
      <Show when={p.request.disk}>{n => <Fact name="Disk">{size(n())}</Fact>}</Show>
    </dl>
  </>
}

function AttemptHistory(p: { node: Step; canReadPreviews: boolean }) {
  return <Fold name="Attempt history" icon={<History />} hint={String(p.node.history?.length)}>
    <For each={p.node.history}>{attempt => {
      const kind = () => scheduleKind(attempt)
      return <div class="prop-attempt">
        <div class="prop-heading"><strong>Attempt {attempt.number}</strong>
          <Status value={kind() === "Recovery" ? "interrupted" : attempt.status} badge />
        </div>
        <p>{attempt.agent || "local"} · {attempt.startedAt && attempt.endedAt
          ? `${time(attempt.startedAt)} · ${duration(attempt.endedAt - attempt.startedAt)}` : "Timing unavailable"}</p>
        <Show when={kind() === "Recovery"} fallback={<>
          <Show when={attempt.failure}>{f => <p>{label(f().kind)}{f().exitCode != null && ` · Exit ${f().exitCode}`}</p>}</Show>
          <Show when={p.canReadPreviews && attempt.error}><p>{attempt.error}</p></Show>
        </>}>
          <p>Interrupted · outcome unknown</p>
        </Show>
        <Show when={attempt.retryAt}>{at =>
          <p>{kind() === "Recovery" ? "Recovery repeat" : kind()} scheduled for {dateTime(at())} · Attempt {attempt.number + 1}</p>
        }</Show>
        <Show when={attempt.usage}>{usage =>
          <UsageDisclosure usage={usage()} summary="Resources & timing" open={attempt.number === p.node.attempts} />
        }</Show>
      </div>
    }}</For>
  </Fold>
}

function StepOptions(p: StepContext) {
  const options = () => p.node.options
  const peak = () => measured(p.node.usage?.peakMemoryBytes, p.node.usage?.peakMemorySource)
  const cache = () => p.node.cache
  const step = () => p.node.kind === "step" && !p.node.reusedFrom
  return <>
    <Show when={p.node.usage || step() && options()?.resources}>
      <Fold name="Resources" icon={<Cpu />} hint={peak() != null ? `${size(peak())} peak` : undefined}>
        <Show when={p.node.usage}>{usage => <UsageDetails usage={usage()} />}</Show>
        <Show when={step() && options()?.resources}>{r =>
          <Reserved request={r()} preferred={options()?.preferredCPUMillis} />
        }</Show>
      </Fold>
    </Show>
    <Show when={step()}><EnvironmentDetails {...p} /></Show>
    <Show when={step() || !p.node.reusedFrom && cache()}>
      <Fold name="Execution policy" icon={<SlidersHorizontal />} hint={cache() ? label(cache()!.status) : "Cache off"}>
        <dl>
          <Fact name="Cache">{cache() ? label(cache()!.status) : "Off"}
            <Show when={cache()?.key}>{key => <CopyButton what="cache key" value={key()} />}</Show>
          </Fact>
          <Show when={cache()?.reason}>{reason => <Fact name="Reason">{reason()}</Fact>}</Show>
          <Show when={p.node.retry || p.node.attempts}><Fact name="Retry limit">{(p.node.retry?.attempts ?? 1) - 1}</Fact></Show>
          <Show when={p.node.recovery || p.node.attempts}><Fact name="Recovery">{recoveryPolicy(p.node)}</Fact></Show>
          <Show when={p.node.preemptions}>{n => <Fact name="Preemptions">{n()}</Fact>}</Show>
          <Show when={options()?.queueTimeoutMs}>{ms => <Fact name="Queue timeout">{duration(ms() * 1000)}</Fact>}</Show>
          <Show when={options()?.timeoutMs}>{ms => <Fact name="Attempt timeout">{duration(ms() * 1000)}</Fact>}</Show>
          <Show when={options()?.concurrency?.group}>{key => <Fact name="Permit">{key()}</Fact>}</Show>
        </dl>
      </Fold>
    </Show>
    <Show when={p.node.history?.length}>
      <AttemptHistory node={p.node} canReadPreviews={p.canReadPreviews} />
    </Show>
  </>
}

function StepOverview(p: SummaryProps & { summary?: boolean }) {
  return <div class="prop-grid">
    <Show when={p.summary !== false && p.node} keyed>{node => <Notice {...p} node={node} />}</Show>
    <StepTiming {...p} />
    <Execution node={p.node} run={p.run} signalRun={p.signalRun} />
    <Dependencies {...p} />
    <Show when={p.node} keyed>{node => <StepOptions {...p} node={node} />}</Show>
  </div>
}

function stepPreviews(p: StepContext) {
  return p.canReadArtifacts && p.canReadPreviews ? artifacts([p.node], p.run) : []
}

// A modal sheet covers the console, so include its notice there too.
// Keep any signal form and in-flight submission in the console's Overview.
export function StepDetails(p: StepContext & { overview: boolean; compact: boolean }) {
  const treeSize = createMemo(() => stepPreviews(p)[0]?.ref.size, { lazy: true })
  return <Properties>
    <StepIdentity {...p} />
    <StepOverview {...p} treeSize={treeSize()} summary={p.compact || !p.overview}
      signalRun={p.overview ? undefined : p.signalRun} />
  </Properties>
}

export function Inspector(p: InspectorProps) {
  // A coordinator grant enables run exports. Standalone inspection only
  // exposes trees present in this invocation's recorded previews.
  const exports = () => p.canReadArtifacts && p.run.canReadArtifacts
  const previews = createMemo(() => stepPreviews(p))
  const logs = createMemo(() => {
    if (!p.logs || p.node.reusedFrom) return
    if (!wait(p.node) || p.logs.lines().some(l => l.id === p.node.id)) return p.logs
  })
  const tabs = createMemo(() => [
    "Overview", ...(logs() ? ["Logs"] : []),
    ...(p.canReadPreviews && (!wait(p.node) || p.values) ? ["Input", "Output"] : []),
    ...(exports() || previews().length ? ["Artifacts"] : []),
  ])
  const tab = () => tabs().includes(p.tab) ? p.tab : "Overview"
  return <Tabs.Root class="inspector-body" value={tab()} onValueChange={e => p.change(e.value)}>
    <Properties><StepIdentity {...p} /></Properties>
    <Tabs.List aria-label="Step information">
      <For each={tabs()}>{name => <Tabs.Trigger value={name}>{name}</Tabs.Trigger>}</For>
    </Tabs.List>
    <Tabs.Content value="Overview" class="scroll">
      <Properties>
        <StepOverview {...p} treeSize={previews()[0]?.ref.size} viewLogs={logs() ? () => p.change("Logs") : undefined}
          viewOutput={() => p.change("Output")} viewArtifacts={() => p.change("Artifacts")} />
      </Properties>
    </Tabs.Content>
    <Show when={logs()} keyed>{source =>
      <Tabs.Content value="Logs" class="step-logs" unmountOnExit>
        <LogViewer logs={source} scope={p.node.id} inspector />
      </Tabs.Content>
    }</Show>
    <Show when={tabs().includes("Input")}>
      <Tabs.Content value="Input" class="scroll" unmountOnExit><StepValue {...p} output={false} /></Tabs.Content>
      <Tabs.Content value="Output" class="scroll" unmountOnExit><StepValue {...p} output /></Tabs.Content>
    </Show>
    <Show when={tabs().includes("Artifacts")}>
      <Tabs.Content value="Artifacts" unmountOnExit>
        <Show when={exports()} fallback={<Artifacts items={previews()} selected={p.node.id} />}>
          <RunArtifacts id={p.runID} selected={p.node.id} inspect={p.select}
            previews={p.canReadPreviews ? artifacts(p.nodes, p.run) : []} />
        </Show>
      </Tabs.Content>
    </Show>
  </Tabs.Root>
}
