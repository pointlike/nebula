import { createSignal, For, Match, onCleanup, Show, Switch } from "solid-js"
import {
  Ban, Check, Circle, CircleCheck, CircleDashed, CircleHelp, CirclePause, CircleX, Clock3, ClockAlert,
  Copy, CopyCheck, Folder, GitFork, GitMerge, Package, Radio, SquareFunction, Terminal, UserRound, Workflow, Zap,
} from "@lucide/solid"
import { checkSession } from "./session"
import type { Prediction, WorkProgress } from "./forecast"
import type { Rerun } from "./rerun"
import { age, duration } from "./timing"
export { age, duration, elapsed, queuedSince } from "./timing"

export type Times = { startedAt?: number; endedAt?: number; status: string }
export type RunState = {
  status: string; phase?: "queued" | "running" | "waiting"; reason?: string; phaseSince?: number
  executing?: number; queued?: number; wakeAt?: number
}
// Phase is for display. Lifecycle checks (including cancellation and recovery) use status.
export const runPhase = (run: RunState) => run.phase ?? run.status

const sources = { manual: UserRound, schedule: Clock3, pipeline: Workflow, submission: Terminal, trigger: Zap, child: GitFork }

export function RunSource(p: { source?: Run["source"] }) {
  return <Show when={p.source} keyed fallback="—">{source => {
    const Icon = sources[source]
    return <><Icon /><span>{label(source)}</span></>
  }}</Show>
}

export type Run = Times & RunState & {
  project?: string; pipeline?: string; revision?: string; source?: keyof typeof sources; diagnostic?: boolean
  id: string; name: string; heartbeat?: number; canceling?: boolean
  version: number; logCursor: number
}
type Failure = { kind: string; exitCode?: number }
type Attempt = Times & { number: number; queuedAt?: number; error?: string; failure?: Failure; retryAt?: number; agent?: string; usage?: Usage }
export type Usage = {
  cpuUs?: number; peakMemoryBytes?: number; memoryBytes?: number; readBytes?: number; writtenBytes?: number; throttledUs?: number
  cpuSource?: string; peakMemorySource?: string; memorySource?: string; ioSource?: string; throttledSource?: string
  setupUs?: number; processUs?: number; cleanupUs?: number; artifactUs?: number
}
export type Resources = { cpuMillis: number; memory: number; disk: number }
type Network = "none" | "bridge"
type Environment = {
  name: string; image: string; network: Network
  pin: { version: number; executor: "container" | "host"; image?: string; os: string; arch: string; network?: Network }
}
export type Step = Times & {
  id: number; name: string; kind: string; handler?: string; parent?: number
  agent?: string; authorizedAt?: number; preemptions?: number
  recovery?: "stop" | "repeat"; recoveries?: number
  options?: { resources?: Resources; preferredCPUMillis?: number; concurrency?: { group?: string }; environment?: Environment; timeoutMs?: number; queueTimeoutMs?: number }
  data?: number[]; control?: number[]; queuedAt?: number; attempts?: number
  queueUs?: number; durationUs?: number; error?: string
  usage?: Usage; progress?: WorkProgress
  failure?: Failure; deadline?: number; history?: Attempt[]; retry?: { attempts: number }
  signalKey?: string; signalStatus?: "received" | "timeout"
  childId?: string; reusedFrom?: number
  cache?: { status: string; key?: string; reason?: string }
}
export type Values = { inputHash: string; outputHash?: string; input?: unknown; output?: unknown; size?: number }
export type Detail = Times & RunState & {
  rerun?: Rerun
  queueUs?: number; executionUs?: number; timingAt?: number
  forecast?: Prediction; progress?: WorkProgress
  actor?: string; origin?: string; runAs?: string
  canCancel?: boolean; canResume?: boolean; canReadLogs?: boolean; canReadPreviews?: boolean; canReadArtifacts?: boolean
  invocations: Step[] | null; error?: string; values?: Record<number, Values>
  totals?: {
    count: number; steps: number; passed: number; cached: number; waiting: number; recoveries: number
    unknown: number; canResume: boolean; issue?: number; active?: number
  }
}
export type Log = { id: number; attempt?: number; at: number; stream: string; text: string }
export type Artifact = { kind: "tree"; digest: string; size: number }
export type Selection = { run: Detail; nodes: Step[]; selected?: number; select: (id: number) => void; now: number }

export const runHref = (id: string, invocation?: number) =>
  `#${encodeURIComponent(id)}` + (invocation ? `?invocation=${invocation}` : "")

export async function request<T>(url: string, options?: RequestInit): Promise<T> {
  const res = await fetch(url, options)
  if (res.status === 401 && (url.startsWith("/api/") || url === "/auth/password")) checkSession()
  if (!res.ok) throw new Error(`HTTP ${res.status}: ${(await res.text()).trim() || res.statusText}`)
  if (res.status === 204) return undefined as T
  return res.json()
}

export function createAction() {
  const [busy, setBusy] = createSignal(false)
  const [error, fail] = createSignal("")
  async function run(task: () => Promise<void>) {
    if (busy()) return
    setBusy(true)
    fail("")
    try { await task() }
    catch (e) { fail((e as Error).message) }
    finally { setBusy(false) }
  }
  return { busy, error, run, clearError: () => fail("") }
}

export function size(bytes?: number) {
  if (bytes == null) return "—"
  const units = ["B", "KiB", "MiB", "GiB", "TiB"]
  const index = Math.min(units.length - 1, Math.floor(Math.log2(Math.max(1, bytes)) / 10))
  return `${+(bytes / 1024 ** index).toFixed(1)} ${units[index]}`
}

// Zero counters are omitted on the wire, but their measurement source is present.
export const measured = (n?: number, source?: string) => n ?? (source ? 0 : undefined)

export function UsageDetails(p: { usage: Usage }) {
  const entries = () => {
    const u = p.usage
    const rows: [string, string, string?][] = []
    function add(name: string, value: number | undefined, format: (n: number) => string, source?: string) {
      const n = measured(value, source)
      if (n != null) rows.push([name, format(n), source])
    }
    add("CPU time", u.cpuUs, duration, u.cpuSource)
    add("Memory", u.memoryBytes, size, u.memorySource)
    add("Peak memory", u.peakMemoryBytes, size, u.peakMemorySource)
    add("Throttled", u.throttledUs, duration, u.throttledSource)
    add("Read", u.readBytes, size, u.ioSource)
    add("Written", u.writtenBytes, size, u.ioSource)
    add("Setup", u.setupUs, duration)
    add("Process", u.processUs, duration)
    add("Cleanup", u.cleanupUs, duration)
    add("Artifacts", u.artifactUs, duration)
    return rows
  }
  return <dl class="usage-details">
    <For each={entries()}>{([name,value,source]) =>
      <div title={source}><dt>{name}</dt><dd>{value}</dd></div>
    }</For>
  </dl>
}

export function UsageDisclosure(p: { usage: Usage; summary: string; open?: boolean }) {
  const [expanded, setExpanded] = createSignal(() => p.open)
  return <details open={p.open} onToggle={e => setExpanded(e.currentTarget.open)}>
    <summary>{p.summary}</summary>
    <Show when={expanded()}><UsageDetails usage={p.usage} /></Show>
  </details>
}

export const dateTime = (us: number) => new Date(us / 1000).toLocaleString()
export const time = (us: number) => new Date(us / 1000).toLocaleTimeString("en-GB")

export function RunStart(p: { at?: number; now: number }) {
  return <time datetime={p.at ? new Date(p.at / 1000).toISOString() : undefined}
    title={p.at ? dateTime(p.at) : undefined}>{p.at ? `${age(p.now - p.at)} ago` : "—"}</time>
}

// A child-only wait has no clock deadline. Its wake time can be a sentinel.
const noDeadline = Date.UTC(9999, 0, 1) * 1000
export const deadline = (us?: number) => us != null && us > 0 && us < noDeadline ? us : undefined

export function label(status: string) {
  if (!status) return "Unknown"
  if (status === "ready" || status === "dispatched") return "Queued"
  if (status === "unknown") return "Outcome unknown"
  if (status === "timeout") return "Timed out"
  if (status === "queue-timeout") return "Queue timed out"
  return status[0].toUpperCase() + status.slice(1)
}

// A stale heartbeat leaves authorized work uncertain. Ready work is still queued.
export function stepStatus(node: Step, run: Times) {
  if (node.status === "passed" && node.reusedFrom) return "reused"
  if (node.status === "dispatched" && run.status === "interrupted" && !run.endedAt && !node.endedAt && !node.failure) return "unknown"
  return node.signalStatus ?? node.status
}

// All three paths use retryAt. The cause belongs to the preceding attempt.
export function scheduleKind(attempt: Attempt | Step) {
  if (attempt.failure?.kind === "interrupted" || attempt.status === "interrupted") return "Recovery"
  if (attempt.failure?.kind === "preempted" || attempt.status === "preempted") return "Restart"
  return "Retry"
}

export const recoveryCount = (n: number) => `${n} ${n === 1 ? "recovery" : "recoveries"}`

export function stepNote(node: Step, run: Times) {
  if (node.reusedFrom) return `Reused from #${node.reusedFrom}`
  if (node.kind === "child") return `Child · ${label(node.status)}`
  if (node.kind === "signal") return `Signal · ${label(stepStatus(node, run))}`
  if (stepStatus(node, run) === "unknown" || node.failure?.kind === "indeterminate") return label("unknown")
  if (node.recoveries) return recoveryCount(node.recoveries)
}

export function stepTitle(node: Step, run: Times) {
  if (node.kind === "child") return `${node.name} · Child run · ${label(node.status)}` + (node.childId ? `\n${node.childId}` : "")
  const note = stepNote(node, run)
  if (node.reusedFrom) return `${node.name} · ${note}`
  if (node.kind !== "signal") {
    const status = label(stepStatus(node, run))
    return `${node.name} · ${status}` + (note && note !== status ? ` · ${note}` : "")
  }
  const at = deadline(node.deadline)
  return `${node.name} · ${note}\nKey: ${node.signalKey ?? "—"}` + (at ? `\nDeadline: ${dateTime(at)}` : "")
}

export function Status(p: { value: string; badge?: boolean }) {
  const queued = () => p.value === "queued" || p.value === "dispatched" || p.value === "ready"
  return <span class={`state ${queued() ? "queued" : p.value} ${p.badge ? "badge" : ""}`} title={label(p.value)}
    role={p.badge ? undefined : "img"} aria-label={p.badge ? undefined : label(p.value)}>
    <Switch fallback={<Circle />}>
      <Match when={p.value === "passed" || p.value === "received"}><CircleCheck /></Match>
      <Match when={p.value === "cached"}><Zap /></Match>
      <Match when={p.value === "reused"}><CopyCheck /></Match>
      <Match when={p.value === "unknown"}><CircleHelp /></Match>
      <Match when={p.value === "timeout"}><ClockAlert /></Match>
      <Match when={p.value === "failed"}><CircleX /></Match>
      <Match when={queued()}><Clock3 /></Match>
      <Match when={p.value === "running"}><CircleDashed /></Match>
      <Match when={["blocked", "canceled", "interrupted"].includes(p.value)}><Ban /></Match>
      <Match when={p.value === "waiting"}><CirclePause /></Match>
    </Switch>
    <Show when={p.badge}>{label(p.value)}</Show>
  </span>
}

export function stepType(node: Step) {
  if (node.kind === "signal" || node.kind === "child") return node.kind
  if (node.handler === "workspace.exec") return "exec"
  if (node.handler === "workspace.snapshot") return "snapshot"
  return node.handler || node.name
}

export function StepIcon(p: { node: Step }) {
  const target = () => stepType(p.node)
  return <span class="step-icon" data-type={target()}>
    <Switch fallback={<SquareFunction />}>
      <Match when={p.node.kind === "child"}><GitFork /></Match>
      <Match when={p.node.kind === "signal"}><Radio /></Match>
      <Match when={p.node.kind === "timer"}><Clock3 /></Match>
      <Match when={p.node.kind === "join"}><GitMerge /></Match>
      <Match when={p.node.kind === "pipeline"}><Workflow /></Match>
      <Match when={target() === "snapshot" || target() === "readText"}><Folder /></Match>
      <Match when={target() === "exec"}><Terminal /></Match>
      <Match when={target() === "sha256"}><Package /></Match>
    </Switch>
  </span>
}

export function CopyButton(p: { value: string; what: string }) {
  const [copied, setCopied] = createSignal(false)
  let reset: number
  onCleanup(() => clearTimeout(reset))
  async function copy() {
    try {
      await navigator.clipboard.writeText(p.value)
      setCopied(true)
      clearTimeout(reset)
      reset = window.setTimeout(() => setCopied(false), 1500)
    } catch {
      window.prompt(`Copy ${p.what}`, p.value)
    }
  }
  const name = () => copied() ? "Copied" : `Copy ${p.what}`
  return <button type="button" class="icon" title={name()} aria-label={name()} onClick={copy}>
    <Show when={copied()} fallback={<Copy />}><Check /></Show>
  </button>
}
