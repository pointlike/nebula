import { createMemo, For, Show } from "solid-js"
import {
  ChartSpline, Check, ChevronRight, CornerLeftUp, GitCommitHorizontal, History, Minus,
  ShieldCheck, SlidersHorizontal, SquareTerminal, UserRound, Zap,
} from "@lucide/solid"
import { href, short, type Pipeline } from "./catalog"
import { analysisHref } from "./insightRoutes"
import { RunConfiguration } from "./LaunchConfiguration"
import {
  CopyButton, duration, elapsed, label, recoveryCount, runHref, runPhase, RunSource, Status, stepStatus,
  type Detail, type Run, type Step,
} from "./model"
import type { Destination } from "./Navigation"
import { projectColor } from "./ProjectIcon"
import { Context, Fact, Fold, Identity, Timestamp } from "./PropertyFields"
import { RunAttempts } from "./RunAttempts"
import { ForecastBasis, ForecastLine } from "./RunEstimate"
import { passedResult } from "./runOutput"
import { RunActivity } from "./RunPhase"

export type RunPropertiesProps = {
  run: Run; detail: Detail; now: number; live: boolean; pages: Destination[]; coordinator?: boolean; admin: boolean
  pipeline?: Pipeline; parent?: { id: string; name?: string; invocation?: number }
  recovery?: Step; issue?: number; failed?: Step; activeStep?: Step; canSignal: boolean
  inspect: (id: number, failed: boolean) => void; logs: () => void
}

// Only the server sees every invocation on paged runs. In particular, an
// issue identifies one step, not the number of failed or blocked steps.
function breakdown(detail: Detail) {
  const t = detail.totals, nodes = detail.invocations
  if (!t) return
  if (t.steps === t.passed || nodes?.length !== t.count) {
    return `${t.passed} passed` + (t.unknown ? ` · ${t.unknown} unknown` : "")
  }

  const counts = new Map<string, number>()
  if (t.passed) counts.set("passed", t.passed)
  for (const node of nodes) {
    if (node.kind !== "step" || node.status === "passed") continue
    const status = stepStatus(node, detail)
    const name = status === "unknown" ? status : label(status).toLowerCase()
    counts.set(name, (counts.get(name) ?? 0) + 1)
  }
  return [...counts].map(([name, count]) => `${count} ${name}`).join(" · ")
}

function keyStep(p: RunPropertiesProps) {
  const totals = p.detail.totals
  const active = p.live && totals?.active
  const id = active || p.issue
  if (!id) {
    // Only the last window can establish which handler was final.
    const nodes = p.detail.invocations
    if (p.detail.status !== "passed" || !totals?.steps || nodes?.at(-1)?.id !== totals.count) return
    const last = passedResult(nodes)
    if (last?.kind !== "step") return
    return { id: last.id, name: last.name, status: stepStatus(last, p.detail), caption: "Final step" }
  }

  const node = active ? p.activeStep : p.failed
  const fallback = active ? runPhase(p.detail) : totals?.unknown ? "unknown" : "failed"
  const value = node ? stepStatus(node, p.detail) : fallback
  const status = value === "ready" || value === "dispatched" ? "queued" : value
  const failure = status === "failed" ? node?.failure ?? node?.history?.at(-1)?.failure : undefined
  const caption = failure?.exitCode != null ? `Exit ${failure.exitCode}`
    : failure ? label(failure.kind)
    : status === "unknown" ? label(status) : `${label(status)} step`
  return { id, status, caption, name: node?.name || `Step #${id}` }
}

function RunSummary(p: RunPropertiesProps) {
  const totals = () => p.detail.totals
  const counts = createMemo(() => breakdown(p.detail))
  const focus = createMemo(() => keyStep(p))
  return <div class="prop-section prop-run-steps">
    <Show when={totals()}>{t =>
      <div class="prop-heading">
        <h3>{t().steps} {t().steps === 1 ? "step" : "steps"}</h3>
        <span>{counts()}</span>
      </div>
    }</Show>
    <Show when={focus()}>{item =>
      <button type="button" class="prop-key-step" data-tone={item().status}
        title={`${item().name} · ${item().caption}`} onClick={() => p.inspect(item().id, item().status === "failed")}>
        <Status value={item().status} />
        <strong>{item().name}</strong>
        <span>{item().caption}</span>
        <ChevronRight />
      </button>
    }</Show>
    <Show when={p.detail.error}>{message =>
      <Context tone="failed" title="Run error" message={message()} copy />
    }</Show>
    <div class="run-reason">
      <Show when={p.detail.reason || p.detail.executing || p.detail.queued || p.detail.wakeAt}>
        <RunActivity run={p.detail} pages={p.pages} signals={totals()?.waiting} now={p.now} />
      </Show>
      <Show when={p.issue && p.issue !== focus()?.id}>
        <button class="link" onClick={() => p.inspect(p.issue!, false)}>Inspect #{p.issue}</button>
      </Show>
      <Show when={p.live && (!p.coordinator || p.detail.canReadLogs)}>
        <button class="link" onClick={p.logs}><SquareTerminal />View logs</button>
      </Show>
      <Show when={totals()?.cached}>{n => <span><Zap />{n()} cached</span>}</Show>
      <Show when={totals()?.recoveries}>{n =>
        <Show when={p.recovery} fallback={<span><History />{recoveryCount(n())} scheduled</span>}>{step =>
          <button class="link" onClick={() => p.inspect(step().id, false)}><History />{recoveryCount(n())} scheduled</button>
        }</Show>
      }</Show>
      <Show when={p.run.version}>
        <RunAttempts run={p.run} rerun={p.detail.rerun} />
      </Show>
    </div>
  </div>
}

function Timing(p: RunPropertiesProps) {
  const executing = () => (p.detail.executing ?? 0) > 0
  // These are wall times: concurrent queued work stops ticking during execution.
  function counter(us: number, ticking: boolean) {
    const at = p.detail.timingAt
    return duration(us + (ticking && at != null ? Math.max(0, p.now - at) : 0), ticking)
  }
  return <div class="prop-section prop-run-timing">
    <h3>Timing</h3>
    <dl>
      <Show when={p.detail.startedAt ?? p.run.startedAt}>{at =>
        <Fact name="Started"><Timestamp at={at()} date /></Fact>
      }</Show>
      <Show when={p.detail.endedAt ?? p.run.endedAt}>{at =>
        <Fact name="Finished"><Timestamp at={at()} date /></Fact>
      }</Show>
      <Show when={p.detail.queueUs != null}>
        <Fact name="Queued"><span title="Time with attempts queued and none executing">
          {counter(p.detail.queueUs!, !executing() && !!p.detail.queued)}
        </span></Fact>
      </Show>
      <Show when={p.detail.executionUs != null}>
        <Fact name="Executing"><span title="Time with at least one attempt executing">
          {counter(p.detail.executionUs!, executing())}
        </span></Fact>
      </Show>
    </dl>
    <Show when={p.live}>
      <ForecastLine run={p.detail} now={p.now} />
      <Show when={p.detail.forecast}>{f => <ForecastBasis estimate={f()} reason={f().reason} />}</Show>
    </Show>
  </div>
}

function Source(p: RunPropertiesProps) {
  const access = () => p.coordinator && p.detail.status ? p.detail : undefined
  const origin = () => access()?.origin
  return <Show when={p.run.source || p.run.revision || p.parent || origin() || access()?.actor || access()?.runAs}>
    <div class="prop-section">
      <h3>Source</h3>
      <dl>
        <Show when={p.run.source}><Fact name="Type"><RunSource source={p.run.source} /></Fact></Show>
        <Show when={origin() !== p.run.source && origin()}>{value =>
          <Fact name="Origin">
            <Show when={value().startsWith("trigger:") && p.pages.some(page => page.path === "@triggers")} fallback={value()}>
              <a class="link" href={"#@triggers/activity?inspect=delivery:" + encodeURIComponent(value().slice(8))}>
                Delivery {value().slice(8)}
              </a>
            </Show>
          </Fact>
        }</Show>
        <Show when={p.run.revision}>{revision =>
          <Fact name="Revision">
            <GitCommitHorizontal />
            <Show when={p.pipeline} fallback={<code title={revision()}>{short(revision())}</code>}>{pipe =>
              <a href={href(pipe()) + "/revisions"} title={revision()}><code>{short(revision())}</code></a>
            }</Show>
            <CopyButton what="revision" value={revision()} />
          </Fact>
        }</Show>
        <Show when={access()?.actor}>{name => <Fact name="Actor"><UserRound />{name()}</Fact>}</Show>
        <Show when={access()?.runAs}>{name => <Fact name="Run as">{name()}</Fact>}</Show>
        <Show when={p.parent}>{parent =>
          <Fact name="Parent run">
            <CornerLeftUp /><a class="link" href={runHref(parent().id, parent().invocation)} title={parent().id}>
              {parent().name || parent().id}
            </a>
          </Fact>
        }</Show>
      </dl>
    </div>
  </Show>
}

function Permissions(p: RunPropertiesProps) {
  const grants = createMemo(() => [
    { name: "View run", allowed: true },
    { name: "Read logs", allowed: p.detail.canReadLogs },
    { name: "Read previews", allowed: p.detail.canReadPreviews },
    { name: "Read artifacts", allowed: p.detail.canReadArtifacts },
    { name: "Cancel run", allowed: p.detail.canCancel },
    { name: "Resume run", allowed: p.detail.canResume },
    { name: "Send signals", allowed: p.canSignal },
  ])
  return <Fold name="Permissions" icon={<ShieldCheck />} hint={`${grants().filter(g => g.allowed).length} granted`}>
    <dl><For each={grants()}>{grant =>
      <Fact name={grant.name}>
        <Show when={grant.allowed} fallback={<><Minus />Not granted</>}><Check />Granted</Show>
      </Fact>
    }</For></dl>
    <p class="prop-note"><a class="link" href="#@access">View access</a></p>
  </Fold>
}

export function RunProperties(p: RunPropertiesProps) {
  const state = () => p.detail.status ? p.detail : p.run
  return <div class="properties" data-scope="run">
    <div class="prop-body">
      <Identity id={p.run.id} status={runPhase(state())} runtime={elapsed(state(), state().endedAt || p.now)}
        title={<>
          <Show when={p.run.project}>{project =>
            <><i class="sb-mark" style={{ "--mark": projectColor(project()) }} />{project()}<span> / </span></>
          }</Show>
          {p.run.pipeline || p.run.name}
        </>}
        actions={<>
          <Show when={!p.coordinator || p.admin}>
            <a class="icon" title="Run analysis" aria-label="Run analysis" href={analysisHref(p.run.id)}><ChartSpline /></a>
          </Show>
          <CopyButton what="run link" value={new URL(runHref(p.run.id), location.href).href} />
        </>} />
      <div class="prop-grid">
        <Show when={p.detail.status}><RunSummary {...p} /></Show>
        <Show when={p.detail.status || p.run.startedAt || p.run.endedAt}><Timing {...p} /></Show>
        <Source {...p} />
        <Show when={p.coordinator && p.detail.status}>
          <Permissions {...p} />
          <Show when={p.admin}>
            <Fold name="Configuration" icon={<SlidersHorizontal />}><RunConfiguration id={p.run.id} /></Fold>
          </Show>
        </Show>
      </div>
    </div>
  </div>
}
