import { createMemo, createSignal, For, Show } from "solid-js"
import { ArrowRight, ChevronDown, ChevronLeft, ChevronRight, ChevronUp, Clock3, Download, GitFork, LocateFixed, PanelRight, RotateCw, X } from "@lucide/solid"
import { Tabs } from "./Tabs"
import { post } from "./catalog"
import {
  CopyButton, createAction, dateTime, deadline, duration, elapsed, label, Resources, runHref, scheduleKind, Selection, size, Status,
  queuedSince, Step, stepStatus, stepType, time, UsageDetails, UsageDisclosure, Values,
} from "./model"
import { artifacts, Artifacts, RunArtifacts } from "./Artifacts"
import { LogViewer, type Logs } from "../logs/LogViewer"
import { inspectStep } from "./InspectorLayout"
import { ForecastLine } from "./RunEstimate"
import "./inspector.css"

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

function ImageReference(p: { image: string; requested?: boolean }) {
  return <div class="image-ref">
    <dt>{p.requested ? "Requested image" : "Image"}</dt>
    <dd><code>{p.image}</code><CopyButton what={p.requested ? "requested image" : "image"} value={p.image} /></dd>
  </div>
}

function EnvironmentDetails(p: { node: Step }) {
  const handler = () => p.node.handler || p.node.name
  const env = () => p.node.options?.environment
  const pin = () => env()?.pin
  const container = () => pin()?.executor === "container"
  const image = () => container() && (pin()?.image || env()?.image)
  const network = () => container() ? pin()?.network ?? env()?.network : "host"

  // Options arrive with the first attempt. Before then, an absent pin doesn't imply host execution.
  return <Show when={p.node.kind === "step" && (handler() === "exec" || handler().startsWith("workspace.")) && (env() || p.node.attempts)}>
    <dl class="environment" aria-label="Execution environment">
      <Show when={env()?.name}>{name => <div><dt>Environment</dt><dd>{name()}</dd></div>}</Show>
      <div><dt>Executor</dt><dd>{label(pin()?.executor ?? "host")}
        <Show when={pin()?.executor === "host"}><small>Operator override</small></Show>
      </dd></div>
      <Show when={pin()}>{target => <div><dt>Platform</dt><dd>{target().os}/{target().arch}</dd></div>}</Show>
      <div><dt>Network</dt><dd>{network()}
        <Show when={env()?.network && env()?.network !== network()}> (requested: {env()?.network})</Show>
      </dd></div>
      <div><dt>Isolation</dt><dd>{container()
        ? "Read-only root · Private workspace · Dropped capabilities"
        : "Trusted host · Not isolated"}</dd></div>
      <Show when={image()}>{ref => <ImageReference image={ref()} />}</Show>
      <Show when={env()?.image !== image() && env()?.image}>{ref => <ImageReference image={ref()} requested />}</Show>
    </dl>
  </Show>
}

function resourceRequest(r: Resources, preferred?: number) {
  return [
    `${r.cpuMillis / 1000} CPU${preferred && preferred > r.cpuMillis ? ` (${preferred / 1000} preferred)` : ""}`,
    r.memory && `${size(r.memory)} memory`,
    r.disk && `${size(r.disk)} disk`,
  ].filter(Boolean).join(" · ")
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

function AttemptHistory(p: { node: Step; canReadPreviews: boolean }) {
  return <ol class="attempts" aria-label="Attempt history">
    <For each={p.node.history}>{attempt => {
      const kind = () => scheduleKind(attempt)
      return <li>
        <Status value={kind() === "Recovery" ? "interrupted" : attempt.status} />
        <strong>Attempt {attempt.number} · {attempt.agent || "local"}</strong>
        <span>{attempt.startedAt && attempt.endedAt
          ? `${time(attempt.startedAt)} · ${duration(attempt.endedAt - attempt.startedAt)}` : "Timing unavailable"}</span>
        <Show when={kind() === "Recovery"} fallback={<>
          <Show when={attempt.failure}>{f => <span>{label(f().kind)}{f().exitCode != null && ` · Exit ${f().exitCode}`}</span>}</Show>
          <Show when={p.canReadPreviews && attempt.error}><span>{attempt.error}</span></Show>
        </>}>
          <span>Interrupted · outcome unknown</span>
        </Show>
        <Show when={attempt.retryAt}>{at =>
          <span>{kind() === "Recovery" ? "Recovery repeat" : kind()} scheduled for {dateTime(at())} · Attempt {attempt.number + 1}</span>
        }</Show>
        <Show when={attempt.usage}>{usage =>
          <UsageDisclosure usage={usage()} summary="Resources & timing" open={attempt.number === p.node.attempts} />
        }</Show>
      </li>
    }}</For>
  </ol>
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

export function stepName(nodes: Step[], id: number) {
  return nodes[id - (nodes[0]?.id ?? 1)]?.name ?? `#${id}`
}

type InspectorProps = Selection & {
  node: Step; values?: Values; logs?: Logs; canReadPreviews: boolean; signalRun?: string; close: () => void
  tab: string; change: (tab: string) => void; previous?: number; next?: number
  runID: string; canReadArtifacts: boolean; live: boolean; rerun?: () => void; inline?: boolean
}

type Navigation = Pick<InspectorProps, "runID" | "node" | "previous" | "next" | "select">

function StepButtons(p: Navigation & { horizontal?: boolean }) {
  return <>
    <CopyButton what="step link" value={new URL(runHref(p.runID, p.node.id), location.href).href} />
    <button class="icon" title="Previous step" aria-label="Previous step" disabled={!p.previous} onClick={() => p.select(p.previous!)}>
      {p.horizontal ? <ChevronLeft /> : <ChevronUp />}
    </button>
    <button class="icon" title="Next step" aria-label="Next step" disabled={!p.next} onClick={() => p.select(p.next!)}>
      {p.horizontal ? <ChevronRight /> : <ChevronDown />}
    </button>
  </>
}

export function DeveloperHeader(p: Navigation & Pick<Selection, "run" | "now"> & {
  details: boolean; expanded: boolean; toggle: () => void; follow: boolean; toggleFollow?: () => void
}) {
  return <header class="developer-selected">
    <h2 aria-live="polite" title={p.node.name}>{p.node.name}</h2>
    <span title={`Invocation ${p.node.id} of ${p.run.totals?.count}`}>#{p.node.id}</span>
    <Status value={stepStatus(p.node, p.run)} badge />
    <Show when={p.node.startedAt}><time>{elapsed(p.node, p.now, p.run.endedAt)}</time></Show>
    <div class="developer-actions">
      <Show when={p.toggleFollow}>
        <button class="icon" aria-label="Follow active step" aria-pressed={p.follow ? "true" : "false"}
          title={p.follow ? "Pin this step" : "Follow active step"} onClick={p.toggleFollow}><LocateFixed /></button>
      </Show>
      <StepButtons {...p} horizontal />
      <Show when={p.details}>
        <button class="developer-toggle" aria-expanded={p.expanded ? "true" : "false"} onClick={p.toggle}>
          <PanelRight />Details
        </button>
      </Show>
    </div>
  </header>
}

function Facts(p: Selection & { node: Step }) {
  const wait = () => p.node.kind === "child" || p.node.kind === "signal"
  const queueTime = () => {
    if (p.node.startedAt || p.node.failure?.kind === "queue-timeout") return duration(p.node.queueUs ?? 0)
    const queued = queuedSince(p.node, p.run)
    return queued ? duration(p.now - queued, true) : "—"
  }
  const dependencies = createMemo(() => [...new Set([...(p.node.data || []), ...(p.node.control || [])])])
  const dependents = createMemo(() => p.nodes.filter(n => n.data?.includes(p.node.id) || n.control?.includes(p.node.id)))
  return <dl class="step-facts">
    <Show when={p.node.agent}><div><dt>Agent</dt><dd>{p.node.agent}</dd></div></Show>
    <Show when={!p.node.reusedFrom}>
      <div><dt>Started</dt><dd title={p.node.startedAt ? dateTime(p.node.startedAt) : undefined}>{p.node.startedAt ? time(p.node.startedAt) : "—"}</dd></div>
      <Show when={p.node.endedAt}>{at => <div><dt>Finished</dt><dd title={dateTime(at())}>{time(at())}</dd></div>}</Show>
      <Show when={p.node.kind === "step"}>
        <div><dt>Queue time</dt><dd>{queueTime()}</dd></div>
        <Show when={p.node.options?.queueTimeoutMs}>{ms => <div><dt>Queue timeout</dt><dd>{duration(ms() * 1000)}</dd></div>}</Show>
        <Show when={p.node.options?.timeoutMs}>{ms => <div><dt>Attempt timeout</dt><dd>{duration(ms() * 1000)}</dd></div>}</Show>
      </Show>
      <div><dt>{wait() ? "Elapsed" : "Execution"}</dt><dd>{p.node.durationUs != null ? duration(p.node.durationUs) : elapsed(p.node, p.node.endedAt || p.now, wait() ? p.run.endedAt : undefined)}</dd></div>
    </Show>
    <div><dt>Depends on</dt><dd>
      <For each={dependencies()} fallback="None">{id =>
        <button class="link" title={`Inspect step #${id}`} onClick={() => inspectStep(id, p.select)}><GitFork />{stepName(p.nodes, id)}</button>
      }</For>
    </dd></div>
    <Show when={dependents().length}>
      <div><dt>{p.nodes.length === p.run.totals?.count ? "Next" : "Next on page"}</dt><dd>
        <For each={dependents()}>{node =>
          <button class="link" title={`Inspect step #${node.id}`} onClick={() => inspectStep(node.id, p.select)}>{node.name}</button>
        }</For>
      </dd></div>
    </Show>
    <Show when={p.node.failure?.exitCode != null}>
      <div><dt>Exit code</dt><dd>{p.node.failure?.exitCode}</dd></div>
    </Show>
    <Show when={!wait()}>
      <div><dt>Handler</dt><dd>{p.node.handler || (p.node.kind === "step" ? p.node.name : p.node.kind)}</dd></div>
      <Show when={p.node.kind === "step" && !p.node.reusedFrom}>
        <div><dt>Attempts</dt><dd>{p.node.attempts || 0}</dd></div>
        <Show when={p.node.retry}>{retry => <div><dt>Retry limit</dt><dd>{retry().attempts - 1}</dd></div>}</Show>
        <Show when={p.node.recovery === "repeat"}>
          <div><dt>Recovery policy</dt><dd>{recoveryPolicy(p.node)}</dd></div>
        </Show>
        <Show when={p.node.preemptions}><div><dt>Preemptions</dt><dd>{p.node.preemptions}</dd></div></Show>
        <Show when={p.node.options?.resources}>{r =>
          <div><dt>Reserved</dt><dd>{resourceRequest(r(), p.node.options?.preferredCPUMillis)}</dd></div>
        }</Show>
        <Show when={p.node.options?.concurrency?.group}>{key => <div><dt>Permit</dt><dd>{key()}</dd></div>}</Show>
      </Show>
      <Show when={!p.node.reusedFrom}><div><dt>Cache</dt><dd>{p.node.cache ? label(p.node.cache.status) : "Off"} {p.node.cache?.reason && `· ${p.node.cache.reason}`}
        <Show when={p.node.cache?.key}>{key => <CopyButton what="cache key" value={key()} />}</Show>
      </dd></div></Show>
    </Show>
  </dl>
}

function WaitInfo(p: { node: Step; signalRun?: string }) {
  const child = () => p.node.kind === "child"
  return <>
    <dl class="step-facts">
      <div><dt>{child() ? "Child run" : "Signal name"}</dt><dd>{p.node.name}</dd></div>
      <Show when={child()} fallback={<>
        <div><dt>Signal key</dt><dd><Show when={p.node.signalKey} fallback="—">{key =>
          <><code>{key()}</code><CopyButton what="signal key" value={key()} /></>
        }</Show></dd></div>
        <div><dt>Deadline</dt><dd><Show when={deadline(p.node.deadline)} fallback="—">{at => dateTime(at())}</Show></dd></div>
      </>}>
        <div class="child-id"><dt>Child run ID</dt><dd><Show when={p.node.childId} fallback="Unavailable">{id => <>
          <a class="link" href={runHref(id())} title="Open child run"><code>{id()}</code></a>
          <CopyButton what="child run ID" value={id()} />
        </>}</Show></dd></div>
      </Show>
    </dl>
    <Show when={!child() && p.node.status === "waiting" && !p.node.signalStatus && p.node.signalKey && p.signalRun}>{id =>
      <SendSignal run={id()} node={p.node} />
    }</Show>
  </>
}

function StepMessage(p: { node: Step; status: string; command?: string; canReadPreviews: boolean }) {
  const last = () => p.status === "failed" ? p.node.history?.at(-1) : undefined
  const failure = () => p.node.failure || last()?.failure
  const error = () => p.canReadPreviews && (p.node.error || last()?.error)
  return <>
    <Show when={failure() || error()}>
      <div class="step-error">
        <div>
          <Show when={failure()}>{f => <strong>{label(f().kind)}{f().exitCode != null && ` · Exit ${f().exitCode}`}</strong>}</Show>
          {failure() && error() && " · "}{error()}
        </div>
        <Show when={error()}>{message => <CopyButton what="error" value={message()} />}</Show>
      </div>
    </Show>
    <Show when={p.command}>{argv =>
      <details class="step-command">
        <summary>Command</summary>
        <div><code>{argv()}</code><CopyButton what="command" value={argv()} /></div>
      </details>
    }</Show>
  </>
}

export function Inspector(p: InspectorProps) {
  const status = () => stepStatus(p.node, p.run)
  const uncertain = () => status() === "unknown" || p.node.failure?.kind === "indeterminate"
  const wait = () => p.node.kind === "child" || p.node.kind === "signal"
  const issue = () => p.run.totals?.issue || p.nodes.find(n => n.status === "failed")?.id
  const values = () => p.canReadPreviews ? p.values : undefined
  const command = createMemo(() => {
    const argv = (values()?.input as { argv?: string[] } | undefined)?.argv
    if (stepType(p.node) !== "exec" || !Array.isArray(argv)) return
    return argv.map(arg => /^[\w./:=+-]+$/.test(arg) ? arg : JSON.stringify(arg)).join(" ")
  })
  // Only coordinator responses carry a run-level artifact grant. Standalone
  // inspection can show recorded trees, but has no export endpoint.
  const exports = () => p.canReadArtifacts && p.run.canReadArtifacts
  const previews = createMemo(() => p.canReadArtifacts && p.canReadPreviews ? artifacts([p.node], p.run) : [])
  const hasLogs = () => !!p.logs && !p.node.reusedFrom && (!wait() || !!p.logs.lines().some(l => l.id === p.node.id))
  const tabs = createMemo(() => [
    "Overview", ...(hasLogs() ? ["Logs"] : []),
    ...(p.canReadPreviews && (!wait() || values()) ? ["Input", "Output"] : []),
    ...(exports() || previews().length ? ["Artifacts"] : []),
  ])
  const tab = () => tabs().includes(p.tab) ? p.tab : "Overview"
  const filename = () => `${p.runID}-step-${p.node.id}`
  return <section class="inspector" aria-label="Step inspector" tabindex={-1}>
    <Tabs.Root class="inspector-body" value={tab()} onValueChange={e => p.change(e.value)}>
      <Show when={!p.inline}>
        <div class="inspect-top">
          <span>Invocation #{p.node.id} of {p.run.totals?.count}</span>
          <StepButtons {...p} />
          <button class="icon" title="Close inspector" aria-label="Close inspector" onClick={p.close}><X /></button>
        </div>
        <div class="step-title">
          <strong aria-live="polite" title={`#${p.node.id} · ${p.node.name}`}>{p.node.name}</strong>
          <Status value={status()} badge />
        </div>
      </Show>
      <Show when={p.rerun || p.node.reusedFrom && p.run.rerun}>
        <div class="step-rerun">
          <Show when={!!p.node.reusedFrom && p.run.rerun}>{r =>
            <a class="link" href={runHref(r().source, p.node.reusedFrom)}>Reused from #{p.node.reusedFrom} · {r().source}</a>
          }</Show>
          <Show when={p.rerun}><button class="link" onClick={p.rerun}><RotateCw />Rerun from here</button></Show>
        </div>
      </Show>
      <Tabs.List aria-label="Step information">
        <For each={tabs()}>{name => <Tabs.Trigger value={name}>{name}</Tabs.Trigger>}</For>
      </Tabs.List>
      <Show when={hasLogs()}>
        <Tabs.Content value="Logs" class="step-logs" unmountOnExit>
          <LogViewer logs={p.logs!} scope={p.node.id} inspector />
        </Tabs.Content>
      </Show>
      <Tabs.Content value="Overview" class="scroll step-details">
        <Show when={uncertain()}><RecoveryDetails node={p.node} pending={status() === "unknown"} /></Show>
        <Show when={p.live}><ForecastLine run={p.run} node={p.node} now={p.now} /></Show>
        <Show when={status() === "blocked"}>
          <div class="step-blocked">
            This step was blocked when the run failed.
            <Show when={issue() && issue() !== p.node.id}>
              <button class="link" onClick={() => inspectStep(issue()!, p.select)}>Inspect {stepName(p.nodes, issue()!)}</button>
            </Show>
          </div>
        </Show>
        <StepMessage node={p.node} status={status()} command={command()} canReadPreviews={p.canReadPreviews} />
        <Show when={hasLogs() && status() === "failed"}>
          <button class="link step-output-link" onClick={() => p.change("Logs")}>View step logs <ArrowRight /></button>
        </Show>
        <Show when={wait()} fallback={
          <Show when={deadline(p.node.deadline)}>{at =>
            <div class="deadline"><Clock3 />
              {p.node.kind === "timer" ? "Deadline" : `${scheduleKind(p.node.history?.at(-1) ?? p.node)} · Attempt ${1 + (p.node.attempts || 0)} due`} · {dateTime(at())}
            </div>
          }</Show>
        }>
          <WaitInfo node={p.node} signalRun={p.signalRun} />
        </Show>
        <Facts node={p.node} nodes={p.nodes} run={p.run} now={p.now} select={p.select} />
        <Show when={!p.node.reusedFrom}><EnvironmentDetails node={p.node} /></Show>
        <Show when={p.node.history?.length}>
          <h3>Attempts</h3>
          <AttemptHistory node={p.node} canReadPreviews={p.canReadPreviews} />
        </Show>
        <Show when={p.node.usage}>{usage => <><h3>Resources &amp; timing</h3><UsageDetails usage={usage()} /></>}</Show>
      </Tabs.Content>
      <Show when={tabs().includes("Input")}>
        <Tabs.Content value="Input" class="scroll">
          <Payload value={values()?.input} digest={values()?.inputHash} filename={`${filename()}-input.json`}
            fallback={values()?.inputHash ? "Only the input digest was recorded." : "No handler input."} />
        </Tabs.Content>
        <Tabs.Content value="Output" class="scroll">
          <Payload value={values()?.output} digest={values()?.outputHash} filename={`${filename()}-output.json`}
            fallback={values()?.size ? `Output preview unavailable (${size(values()?.size)}).` : "No output recorded."} />
        </Tabs.Content>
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
  </section>
}
