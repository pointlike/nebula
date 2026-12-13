import { createQuery } from "./query"
import { createEffect, createMemo, createSignal, For, Show } from "solid-js"
import { Tabs } from "./Tabs"
import { ChevronDown, ChevronUp, Clock3, Download, FileBox, Search, X } from "@lucide/solid"
import { post } from "./catalog"
import {
  Artifact, CopyButton, createAction, dateTime, deadline, Detail, duration, elapsed, label, Log, request, Resources, runHref, scheduleKind, Selection, size, Status,
  Step, StepIcon, stepNote, stepStatus, stepTitle, stepType, time, UsageDetails, UsageDisclosure, Values,
} from "./model"

export function Timeline(p: Selection) {
  const start = () => p.run.startedAt || 0
  const live = () => p.run.status === "running" || p.run.status === "waiting"
  const length = () => Math.max(1, (p.run.endedAt || p.now) - start())
  const offset = (at?: number) => `${100 * ((at || start()) - start()) / length()}%`
  return <div class="scroll timeline">
    <Show when={start() && p.nodes.length} fallback={<div class="blank">No step timings were recorded.</div>}>
      <div class="time-grid">
        <div class="axis"><span>Step</span>
          <div><For each={[0, .25, .5, .75, 1]}>{part => <span>{duration(Math.round(part * length()))}</span>}</For></div>
          <span>Duration</span>
        </div>
        <For each={p.nodes}>{node => {
          const wait = () => node.kind === "signal" || node.kind === "child"
          const end = () => node.endedAt || p.run.endedAt || (live() ? p.now : undefined)
          const queueEnd = () => node.startedAt || (live() && (node.status === "dispatched" || node.status === "ready") ? p.now : undefined)
          return <button aria-pressed={p.selected === node.id ? "true" : "false"} onClick={() => p.select(node.id)} title={stepTitle(node, p.run)}>
            <span><Status value={stepStatus(node, p.run)} /><strong>{node.name}
              <Show when={stepNote(node, p.run)}>{note => <span>{note()}</span>}</Show>
            </strong></span>
            <div class="track">
              <For each={!wait() && node.history?.filter(a => a.startedAt && a.endedAt && a.number < (node.attempts || 0))}>{attempt =>
                <i class={`bar ${attempt.status}`} title={`Attempt ${attempt.number} · ${elapsed(attempt, p.now)}`} style={{
                  left: offset(attempt.startedAt), right: `calc(100% - ${offset(attempt.endedAt)})`,
                }} />
              }</For>
              <Show when={!wait() && node.queuedAt && queueEnd()}>{until =>
                <i class="queue" title={`Queued ${duration(node.queueUs ?? (until() - node.queuedAt!))}`} style={{
                  left: offset(node.queuedAt), right: `calc(100% - ${offset(until())})`,
                }} />
              }</Show>
              <Show when={node.startedAt && end()}>
                <i class={`bar ${wait() ? node.kind : node.status}`} title={wait() ? undefined : `${node.name} · ${elapsed(node, p.now)}`} style={{
                  left: offset(node.startedAt), right: `calc(100% - ${offset(end())})`,
                }} />
              </Show>
            </div>
            <span>{elapsed(node, p.now, wait() ? p.run.endedAt : undefined)}</span>
          </button>
        }}</For>
        <div class="key"><i class="queue" />Queued<i class="bar" />Execution
          <Show when={p.nodes.some(node => node.kind === "signal")}><i class="bar signal" />Signal wait</Show>
          <Show when={p.nodes.some(node => node.kind === "child")}><i class="bar child" />Child run wait</Show>
        </div>
      </div>
    </Show>
  </div>
}

function stepName(nodes: Step[] | undefined, id: number) {
  return nodes?.[id - (nodes[0]?.id ?? 1)]?.name ?? `#${id}`
}

export function Logs(p: { logs: Log[]; nodes?: Step[]; names?: string[] }) {
  const name = (id: number) => p.names?.[id - 1] ?? stepName(p.nodes, id)
  const [search, setSearch] = createSignal("")
  const [stream, setStream] = createSignal("")
  const [step, setStep] = createSignal("")
  const [attempt, setAttempt] = createSignal("")
  const plain = (text: string) => text.replace(/\x1b\[[\d;]*m/g, "").replace(/\r?\n$/, "")
  const options = createMemo(() => {
    const streams = new Set<string>(), steps = new Set<number>(), attempts = new Set<number>()
    for (const log of p.logs) {
      streams.add(log.stream)
      steps.add(log.id)
      if (log.attempt) attempts.add(log.attempt)
    }
    return { streams: [...streams], steps: [...steps], attempts: [...attempts].sort((a,b) => a - b) }
  })
  const filtering = () => search().trim() || stream() || step() || attempt()
  const entries = createMemo(() => {
    if (!filtering()) return p.logs
    const q = search().trim().toLowerCase(), source = stream(), id = Number(step()), n = Number(attempt())
    return p.logs.filter(log => (!source || log.stream === source) && (!id || log.id === id) &&
      (!n || log.attempt === n) && (!q || `${name(log.id)} ${plain(log.text)}`.toLowerCase().includes(q)))
  })
  function clear() { setSearch(""); setStream(""); setStep(""); setAttempt("") }
  let box!: HTMLDivElement
  let follow = true
  createEffect(() => entries().length, count => {
    if (count && follow) queueMicrotask(() => { box.scrollTop = box.scrollHeight })
  })
  return <div class="logs">
    <Show when={p.nodes || p.logs.length}>
      <div class="tools">
        <label class="search"><Search /><input type="search" placeholder={p.nodes ? "Search logs or steps" : "Search logs"} aria-label="Search logs"
          value={search()} onInput={e => setSearch(e.currentTarget.value)} /></label>
        <Show when={p.nodes}>
          <select aria-label="Filter log step" value={step()} onChange={e => setStep(e.currentTarget.value)}>
            <option value="">All steps</option>
            <For each={options().steps}>{id => <option value={id}>#{id} {name(id)}</option>}</For>
          </select>
        </Show>
        <select aria-label="Filter log stream" value={stream()} onChange={e => setStream(e.currentTarget.value)}>
          <option value="">All streams</option>
          <For each={options().streams}>{name => <option>{name}</option>}</For>
        </select>
        <Show when={options().attempts.length > 1}>
          <select aria-label="Filter log attempt" value={attempt()} onChange={e => setAttempt(e.currentTarget.value)}>
            <option value="">All attempts</option>
            <For each={options().attempts}>{n => <option value={n}>Attempt {n}</option>}</For>
          </select>
        </Show>
        <Show when={filtering()}>
          <button class="link" onClick={clear} title="Clear log filters">{entries().length} {entries().length === 1 ? "match" : "matches"} <X /></button>
        </Show>
        <CopyButton what="logs" value={entries().map(l => l.text).join("")} />
      </div>
    </Show>
    <div class="scroll console" ref={box} onScroll={() => { follow = box.scrollHeight - box.clientHeight - box.scrollTop < 28 }}>
      <For each={entries()} fallback={<div class="blank">{p.logs.length ? "No matching logs" : "No logs recorded"}</div>}>
        {log => <div class="line">
          <time>{time(log.at)}.{String(Math.floor(log.at / 1000) % 1000).padStart(3, "0")}</time>
          <Show when={p.nodes}><b>{name(log.id)}</b></Show>
          <Show when={log.attempt}><span class="attempt">#{log.attempt}</span></Show>
          <span class={log.stream}>{log.stream}</span>
          <code>{plain(log.text)}</code>
        </div>}
      </For>
    </div>
  </div>
}

export function artifacts(nodes: Step[], run: Detail) {
  return nodes.flatMap(node => {
    const ref = run.values?.[node.id]?.output as Artifact | undefined
    return node.kind === "step" && ref?.kind === "tree" && typeof ref.digest === "string" && typeof ref.size === "number" ? [{ node, ref }] : []
  })
}

function ArtifactRow(p: { item: Artifact; name?: string; runID?: string }) {
  return <article>
    <span class="step-icon"><FileBox /></span>
    <div><strong>{p.name || "Artifact"}</strong><small>Tree · {size(p.item.size)}</small><code>{p.item.digest}</code></div>
    <CopyButton what="digest" value={p.item.digest} />
    <Show when={p.runID}>{id =>
      <a class="link" download="" href={`/api/run-artifact?${new URLSearchParams({ id: id(), digest: p.item.digest })}`}>
        <Download />Download tar
      </a>
    }</Show>
  </article>
}

export function Artifacts(p: { items: ReturnType<typeof artifacts> }) {
  return <div class="scroll artifacts">
    <For each={p.items} fallback={<div class="blank">No artifact previews. Use --previews when recording a build.</div>}>
      {({ node, ref }) => <ArtifactRow name={node.name} item={ref} />}
    </For>
  </div>
}

// Mount only on tab selection. Previews may label an output, but only the
// run-scoped artifact index determines which trees can be downloaded.
export function RunArtifacts(p: { id: string; previews: ReturnType<typeof artifacts> }) {
  const [cursors, setCursors] = createSignal<string[]>([])
  const names = createMemo(() => new Map(p.previews.map(({ node, ref }) => [ref.digest, node.name])))
  const items = createQuery(cursors, stack => {
    const query = new URLSearchParams({ id: p.id })
    if (stack.length) query.set("after", stack.at(-1)!)
    return request<Artifact[]>(`/api/run-artifact?${query}`)
  })
  return <div class="scroll artifacts">
    <div class="history-pager">
      <button disabled={items.loading || !cursors().length} onClick={() => setCursors(stack => stack.slice(0, -1))}>Previous</button>
      <button disabled={items.loading} onClick={() => items.refetch()}>Refresh</button>
      <button disabled={items.loading || !!items.error || items.data?.length !== 100}
        onClick={() => setCursors(stack => [...stack, items.data!.at(-1)!.digest])}>Next</button>
    </div>
    <Show when={items.error}><div class="error" role="alert">{items.error?.message}</div></Show>
    <Show when={!items.error && !items.loading} fallback={items.loading && <p class="missing">Loading artifacts…</p>}>
      <For each={items.data} fallback={<p class="missing">{cursors().length ? "No more artifacts." : "No artifacts available."}</p>}>
        {item => <ArtifactRow item={item} name={names().get(item.digest)} runID={p.id} />}
      </For>
    </Show>
  </div>
}

function Payload(p: { value: unknown; fallback: string }) {
  const json = () => JSON.stringify(p.value, null, 2)
  return <Show when={p.value !== undefined} fallback={<p class="missing">{p.fallback}</p>}>
    <div class="payload"><pre>{json()}</pre><CopyButton what="JSON" value={json()} /></div>
  </Show>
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

function AttemptHistory(p: { node: Step }) {
  return <ol class="attempts" aria-label="Attempt history">
    <For each={p.node.history}>{attempt => {
      const kind = () => scheduleKind(attempt)
      return <li>
        <Status value={kind() === "Recovery" ? "interrupted" : attempt.status} />
        <strong>Attempt {attempt.number} · {attempt.agent || "local"}</strong>
        <span>{attempt.startedAt && attempt.endedAt
          ? `${time(attempt.startedAt)} · ${duration(attempt.endedAt - attempt.startedAt)}` : "Timing unavailable"}</span>
        <Show when={kind() === "Recovery"} fallback={
          <Show when={attempt.error}><span>{attempt.failure?.kind} {attempt.failure?.exitCode} · {attempt.error}</span></Show>
        }>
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

export function Inspector(p: Selection & {
  node: Step; values?: Values; logs?: Log[]; canReadPreviews: boolean; signalRun?: string; close: () => void
}) {
  const [expanded, setExpanded] = createSignal(false)
  const status = () => stepStatus(p.node, p.run)
  const uncertain = () => status() === "unknown" || p.node.failure?.kind === "indeterminate"
  const actions = <div class="actions">
    <button class="icon" title={expanded() ? "Collapse inspector" : "Expand inspector"} onClick={() => setExpanded(!expanded())}>
      <Show when={expanded()} fallback={<ChevronUp />}><ChevronDown /></Show>
    </button>
    <button class="icon" title="Close inspector" onClick={p.close}><X /></button>
  </div>
  const dependencies = <div><dt>Dependencies</dt><dd>
    <For each={[...(p.node.data || []), ...(p.node.control || [])]} fallback="None">{id =>
      <button class="link" onClick={() => p.select(id)}>{stepName(p.nodes, id)}</button>
    }</For>
  </dd></div>

  const child = () => p.node.kind === "child"
  const waitPanel = () => <section class={expanded() ? "inspector run-wait expanded" : "inspector run-wait"}>
    <div class="inspector-head">
      <div class="step-title"><StepIcon node={p.node} /><strong>{child() ? "Child run" : "Signal wait"}</strong><Status value={status()} badge /></div>
      {actions}
    </div>
    <div class="scroll">
      <Show when={p.node.error}><div class="error">{p.node.error}</div></Show>
      <dl>
        <div><dt>{child() ? `Invocation #${p.node.id}` : "Signal name"}</dt><dd>{p.node.name}</dd></div>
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
        <div><dt>Started</dt><dd>{p.node.startedAt ? dateTime(p.node.startedAt) : "—"}</dd></div>
        <div><dt>Elapsed</dt><dd>{elapsed(p.node, p.now, p.run.endedAt)}</dd></div>
        {dependencies}
      </dl>
      <Show when={!child() && status() === "waiting" && p.node.signalKey && p.signalRun}>{id =>
        <SendSignal run={id()} node={p.node} />
      }</Show>
    </div>
  </section>

  const logs = createMemo(() => p.logs?.filter(log => log.id === p.node.id) || [])
  const tabs = createMemo(() => ["Overview", ...(p.logs ? ["Logs"] : []), ...(p.canReadPreviews ? ["Input", "Output"] : [])])
  const [tab, setTab] = createSignal("Overview")
  const command = createMemo(() => {
    const argv = (p.values?.input as { argv?: string[] } | undefined)?.argv
    if (stepType(p.node) !== "exec" || !Array.isArray(argv)) return
    return argv.map(arg => /^[\w./:=+-]+$/.test(arg) ? arg : JSON.stringify(arg)).join(" ")
  })
  return <Show when={!child() && p.node.kind !== "signal"} fallback={waitPanel()}>
    <Tabs.Root class={expanded() ? "inspector expanded" : "inspector"}
      value={tabs().includes(tab()) ? tab() : "Overview"} onValueChange={e => setTab(e.value)}>
      <div class="inspector-head">
        <div class="step-title"><StepIcon node={p.node} /><strong title={p.node.name}>{p.node.name}</strong>
          <Status value={status()} badge />
          <span class="elapsed">{elapsed(p.node, p.now)}</span>
        </div>
        <Tabs.List>
          <For each={tabs()}>{tab => <Tabs.Trigger value={tab}>
            {tab}<Show when={tab === "Logs" && logs().length}><small>{logs().length}</small></Show>
          </Tabs.Trigger>}</For>
        </Tabs.List>
        {actions}
      </div>
      <Tabs.Content value="Overview" class="scroll">
        <Show when={uncertain()}><RecoveryDetails node={p.node} pending={status() === "unknown"} /></Show>
        <Show when={deadline(p.node.deadline)}>{at =>
          <div class="deadline"><Clock3 />
            {p.node.kind === "timer" ? "Deadline" : `${scheduleKind(p.node.history?.at(-1) ?? p.node)} · Attempt ${1 + (p.node.attempts || 0)} due`} · {dateTime(at())}
          </div>
        }</Show>
        <Show when={p.node.history?.length}><AttemptHistory node={p.node} /></Show>
        <Show when={p.node.error && !p.node.history?.length}>
          <div class="error">{p.node.failure && <strong>{label(p.node.failure!.kind)} {p.node.failure?.exitCode} · </strong>}{p.node.error}</div>
        </Show>
        <Show when={command()}>{argv =>
          <div class="command"><code>{argv()}</code><CopyButton what="command" value={argv()} /></div>
        }</Show>
        <EnvironmentDetails node={p.node} />
        <Show when={p.node.usage && !p.node.history?.some(a => a.usage && a.number === p.node.attempts)}>
          <UsageDetails usage={p.node.usage!} />
        </Show>
        <dl>
          <div><dt>Handler</dt><dd>{p.node.handler || (p.node.kind === "step" ? p.node.name : p.node.kind)}</dd></div>
          <div><dt>Started</dt><dd>{p.node.startedAt ? time(p.node.startedAt) : "—"}</dd></div>
          <Show when={p.node.kind === "step"}>
            <Show when={p.node.agent}><div><dt>Agent</dt><dd>{p.node.agent}</dd></div></Show>
            <Show when={p.node.options?.resources}>{r =>
              <div><dt>Reserved</dt><dd>{resourceRequest(r(), p.node.options?.preferredCPUMillis)}</dd></div>
            }</Show>
            <Show when={p.node.options?.concurrency?.group}>{key => <div><dt>Permit</dt><dd>{key()}</dd></div>}</Show>
            <div><dt>Queue time</dt><dd>{p.node.startedAt ? duration(p.node.queueUs || 0) : "—"}</dd></div>
            <div><dt>Attempts</dt><dd>{p.node.attempts || 0}</dd></div>
            <Show when={p.node.retry}>{retry => <div><dt>Retry limit</dt><dd>{retry().attempts - 1}</dd></div>}</Show>
            <Show when={!uncertain() && p.node.recovery === "repeat"}>
              <div><dt>Recovery policy</dt><dd>{recoveryPolicy(p.node)}</dd></div>
            </Show>
            <Show when={p.node.preemptions}><div><dt>Preemptions</dt><dd>{p.node.preemptions}</dd></div></Show>
          </Show>
          {dependencies}
          <div><dt>Cache</dt><dd>{p.node.cache ? label(p.node.cache.status) : "Off"} {p.node.cache?.reason && `· ${p.node.cache.reason}`}
            <Show when={p.node.cache?.key}>{key => <CopyButton what="cache key" value={key()} />}</Show>
          </dd></div>
        </dl>
      </Tabs.Content>
      <Show when={p.logs}><Tabs.Content value="Logs"><Logs logs={logs()} /></Tabs.Content></Show>
      <Show when={p.canReadPreviews}>
        <Tabs.Content value="Input" class="scroll">
          <Payload value={p.values?.input} fallback={p.values ? `Only the input digest was recorded: sha256:${p.values.inputHash}` : "No handler input."} />
        </Tabs.Content>
        <Tabs.Content value="Output" class="scroll">
          <Payload value={p.values?.output} fallback={p.values?.size ? `Output preview unavailable (${size(p.values.size)}).` : "No output recorded."} />
        </Tabs.Content>
      </Show>
    </Tabs.Root>
  </Show>
}
