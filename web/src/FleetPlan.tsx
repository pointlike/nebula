import { createSignal, For, onCleanup, Show } from "solid-js"
import { post } from "./catalog"
import { active, type Agent, type FleetAPI, labels, type Plan, type PlanRequest } from "./fleet"
import { createAction, dateTime, duration } from "./model"
import type { Metrics } from "./simulation"
import { FleetPager, pageSize } from "./FleetPager"

function Issues(p: { blockers?: string[]; warnings?: string[] }) {
  return <>
    <Show when={p.blockers?.length}>
      <p class="fleet-notes fleet-issue"><strong>Blockers</strong>{"\n"}{p.blockers!.join("\n")}</p>
    </Show>
    <Show when={p.warnings?.length}>
      <p class="fleet-notes"><strong>Warnings</strong>{"\n"}{p.warnings!.join("\n")}</p>
    </Show>
  </>
}

export function RolloutProgress(p: { api: FleetAPI }) {
  return <Show when={p.api.view()?.rollout}>{r => {
    const batch = () => r().plan.batches[r().index]
    const ready = () => r().phase === "ready"
    const canAdvance = () => (ready() || r().phase === "maintenance") && !r().blockers?.length
    function command(action: "advance" | "abort") {
      const revision = r().revision
      if (action === "abort" && !confirm("Abort this rollout? Maintenance holds stay in place until you exit them manually.")) return
      void p.api.rollout({ action, revision })
    }
    return <section class="fleet-rollout fleet-pad" aria-label="Upgrade rollout" tabindex="-1">
      <div role="status">
        <div class="fleet-bar">
          <strong>Upgrade from {r().plan.current.version} to {r().plan.target?.version}</strong>
          <small class="fleet-state">{r().phase}</small>
          <span>Batch {r().index + 1} of {r().plan.batches.length}</span>
        </div>
        <p>Started {dateTime(r().started)} · Revision {r().revision} · Minimum available {r().plan.minAvailable}</p>
        <Show when={active(r())}>
          <p><strong>{ready() ? "Next" : "Current"} batch:</strong> {batch()?.ids.join(", ")}</p>
          <Show when={r().phase === "entering"}><p>Wait for the batch to finish entering maintenance before installing.</p></Show>
          <Show when={r().phase === "maintenance"}>
            <p>{r().blockers?.length
              ? `Install ${r().plan.target?.version} outside Nebula. Reconnect these agents and wait for verification.`
              : "Target verified. Advance to release this batch and continue."}</p>
          </Show>
          <Show when={ready()}><p>The previous batch was released. Advance when capacity is available to enter the next batch.</p></Show>
          <Issues blockers={r().blockers} />
        </Show>
        <Show when={r().phase === "aborted"}>
          <p>Abort retains maintenance holds. Review the last batch before exiting maintenance: {batch()?.ids.join(", ")}.</p>
        </Show>
      </div>
      <Show when={active(r())}>
        <div class="fleet-bar">
          <button class="primary" disabled={p.api.disabled() || !canAdvance()} onClick={() => command("advance")}>Advance</button>
          <button class="cluster-danger" disabled={p.api.disabled()} onClick={() => command("abort")}>Abort rollout</button>
        </div>
      </Show>
    </section>
  }}</Show>
}

function planRequest(data: FormData, selected: Set<string>, agents: Agent[]): PlanRequest {
  const text = (name: string) => String(data.get(name) || "").trim()
  const kind = text("kind") === "upgrade" ? "upgrade" : "maintenance"
  const pool = text("pool") || undefined, tags = labels(text("labels"))
  // Freeze the entire cohort, including peers already at the target version.
  // They still count towards minAvailable even though they have no batch.
  const ids = selected.size ? [...selected] : agents.filter(a => a.id !== "local" && (!pool || pool === a.pool)
    && tags.every(tag => a.labels?.includes(tag))).map(a => a.id)
  if (!ids.length) throw new Error("No matching remote agents. Check the filters or select agents in Inventory.")
  const req: PlanRequest = {
    kind, ids, pool, labels: tags.length ? tags : undefined, batchSize: Number(text("batchSize")),
    canary: Number(text("canary")), minAvailable: Number(text("minAvailable")), since: text("since") || undefined,
  }
  if (kind === "upgrade") {
    if (text("target")) {
      const target = JSON.parse(text("target"))
      if (!target?.version) throw new Error("Paste the target build’s nebula version --json output.")
      req.target = target
    }
    req.version = text("version") || req.target?.version
  }
  return req
}

function Impact(p: { metrics: Metrics }) {
  const m = p.metrics
  return <p>{+m.throughput.toFixed(2)} runs/h · P95 {duration(m.p95Us)} · Queue wait {duration(m.queueUs)} · {m.backlog} queued
    {" · "}{m.unfinished} unfinished · {m.blocked} unplaceable</p>
}

function manifest(m: Plan["current"]) {
  return m.minProtocol ? `${m.version} · Protocol ${m.minProtocol}–${m.maxProtocol} · Storage ${m.storage} · History ${m.history}`
    : `${m.version} · Unverified`
}

function Preview(p: { plan: Plan; req: PlanRequest; api: FleetAPI; reset: () => void }) {
  const [offset, setOffset] = createSignal(0)
  const { plan, req } = p
  const batches = plan.batches || []
  const count = batches.reduce((n, batch) => n + batch.ids.length, 0)
  const verified = plan.target && (req.target || plan.current.version === plan.target.version)
  const eligible = verified && plan.compatible && !plan.blockers?.length && count > 0 && !!req.ids?.length
  async function start() {
    if (!eligible || !confirm(`Start an upgrade to ${plan.target!.version} for ${count} agents in ${batches.length} batches? The first batch will enter maintenance.`)) return
    await p.api.rollout({ ...req, action: "start", target: plan.target })
    if (!p.api.change.error()) {
      p.reset()
      document.querySelector<HTMLElement>(".fleet-rollout")?.focus()
    }
  }
  return <div class="fleet-preview">
    <div class="fleet-bar" role="status">
      <strong>{count} agents · {batches.length} batches · Minimum available {plan.minAvailable}</strong>
      <Show when={plan.kind === "upgrade"}>
        <small class={plan.compatible ? "fleet-good" : "fleet-bad"}>{plan.compatible ? "Compatible" : "Incompatible"}</small>
        <small>Rollback {plan.rollback ? "compatible" : "unverified"}</small>
      </Show>
    </div>
    <p>Coordinator: {manifest(plan.current)}</p>
    <Show when={plan.target}>{target => <p>Target: {manifest(target())}</p>}</Show>
    <Issues blockers={plan.blockers} warnings={plan.warnings} />
    <Show when={plan.baseline}>{baseline => <div class="fleet-baseline">
      <strong>Baseline</strong><Impact metrics={baseline()} />
    </div>}</Show>
    <Show when={batches.length}>
      <div class="fleet-bar">
        <strong>{plan.baseline ? "Projected impact" : "Batches"}</strong>
        <FleetPager count={batches.length} start={offset()} move={setOffset} />
      </div>
      <For each={batches.slice(offset(), offset() + pageSize)}>{(batch, i) => <div class="fleet-batch">
        <strong>{i() + offset() + 1}. {batch.ids.join(", ")}</strong> · {batch.available} available
        <Show when={batch.projected}>{m => <Impact metrics={m()} />}</Show>
        <Show when={batch.stalled?.length}><p class="fleet-issue">Stalled pipelines: {batch.stalled!.join(", ")}</p></Show>
      </div>}</For>
    </Show>
    <Show when={plan.kind === "upgrade"} fallback={<p>Enter and exit maintenance from the inventory, one batch at a time.</p>}>
      <div class="fleet-bar">
        <button class="primary" disabled={!eligible || p.api.disabled() || active(p.api.view()?.rollout)} onClick={start}>Start rollout</button>
        <Show when={active(p.api.view()?.rollout)}><p>An upgrade is in progress.</p></Show>
      </div>
    </Show>
  </div>
}

export function Planner(p: { api: FleetAPI; pools: string[]; selected: Set<string>; clear: () => void }) {
  const [upgrade, setUpgrade] = createSignal(false)
  const [preview, setPreview] = createSignal<{ req: PlanRequest; plan: Plan; selection: Set<string> }>()
  const study = createAction()
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  function submit(e: SubmitEvent & { currentTarget: HTMLFormElement }) {
    e.preventDefault()
    const data = new FormData(e.currentTarget)
    void study.run(async () => {
      setPreview(undefined)
      const selection = p.selected
      const req = planRequest(data, selection, p.api.view()?.agents || [])
      const plan = await post<Plan>("/api/fleet/plan", req, controller.signal)
      setPreview({ req, plan, selection })
    })
  }
  return <div class="fleet-pad">
    <form onSubmit={submit} onInput={() => setPreview(undefined)}>
      <p>Preview maintenance or an upgrade in batches. A preview makes no changes to agents.</p>
      <Show when={p.selected.size}>
        <div class="fleet-bar">
          <details><summary>{p.selected.size} selected {p.selected.size === 1 ? "agent" : "agents"}</summary><p>{[...p.selected].join(", ")}</p></details>
          <button type="button" disabled={study.busy() || p.api.change.busy()} onClick={p.clear}>Clear selection</button>
        </div>
      </Show>
      <fieldset disabled={study.busy() || p.api.change.busy()}>
        <label>Plan type
          <select name="kind" onChange={e => setUpgrade(e.currentTarget.value === "upgrade")}>
            <option value="maintenance">Maintenance</option><option value="upgrade">Upgrade</option>
          </select>
        </label>
        <Show when={!p.selected.size}>
          <label>Pool<select name="pool">
            <option value="">All remote agents</option><For each={p.pools}>{name => <option>{name}</option>}</For>
          </select></label>
          <label>Required labels<input name="labels" placeholder="Comma-separated" /></label>
        </Show>
        <label>Batch size<input name="batchSize" type="number" min="1" value="1" required /></label>
        <Show when={upgrade()}><label>Canary size<input name="canary" type="number" min="0" placeholder="1" /></label></Show>
        <label>Minimum available<input name="minAvailable" type="number" min="0" placeholder="Automatic" /></label>
        <label>Forecast window<input name="since" placeholder={upgrade() ? "Optional, e.g. 24h" : "24h"} /></label>
        <Show when={upgrade()}>
          <label>Target version<input name="version" placeholder={p.api.view()?.current.version} /></label>
          <label class="fleet-target">Release manifest (JSON)
            <textarea name="target" rows={3} spellcheck={false} placeholder="Paste the target build’s nebula version --json output" />
          </label>
          <p>Upgrades require external installation. A version alone can preview a new build. To start, supply its
            {" "}<code>nebula version --json</code> manifest or use the coordinator build ({p.api.view()?.current.version}).</p>
        </Show>
      </fieldset>
      <div class="fleet-bar">
        <button class="primary" disabled={p.api.disabled() || study.busy()}>{study.busy() ? "Planning…" : "Preview plan"}</button>
        <Show when={!p.selected.size}><p>Choose specific agents in Inventory, or plan for matching remote agents.</p></Show>
      </div>
    </form>
    <Show when={study.error()}><div role="alert" class="error">{study.error()}</div></Show>
    <Show when={preview()?.selection === p.selected && preview()} keyed>{result =>
      <Preview plan={result.plan} req={result.req} api={p.api} reset={() => setPreview(undefined)} />
    }</Show>
  </div>
}
