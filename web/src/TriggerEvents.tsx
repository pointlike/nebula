import { createSignal, Show } from "solid-js"
import { RotateCcw } from "@lucide/solid"
import { post, short } from "./catalog"
import { createAction, dateTime } from "./model"
import { endpoint, scheduled, type Delivery, type TestResult, type Trigger } from "./trigger"
import { Badge, EventHistory, Received, RunLink, TestForm } from "./TriggerUI"

const explanations = {
  matched: "This event would launch a run.",
  filtered: "The event did not match the trigger filters.",
  invalid: "The event or resulting pipeline input was invalid.",
  pending: "Awaiting submission.",
  submitted: "Submitted to the coordinator.",
}

function Outcome(p: { result: TestResult | Delivery }) {
  return <div class="trigger-outcome">
    <Badge status={p.result.status} />
    <p class={p.result.error ? "error" : undefined}>{p.result.error || explanations[p.result.status]}</p>
  </div>
}

function example(t: Trigger) {
  if (t.kind === "subscription") return { type: t.event, data: {} }
  if (t.kind === "completion") {
    return { run: { id: "example", project: t.project, pipeline: t.source, revision: "a".repeat(64), status: "passed" } }
  }
  if (t.kind === "github" || t.kind === "gitlab") {
    const sha = "a".repeat(40)
    const request = t.event === "pull_request"
    return {
      event: t.event, repository: t.repository || "org/repository",
      branch: t.event === "tag" ? "" : (t.branches?.[0] || "main").replaceAll("*", "main"),
      tag: t.event === "tag" ? (t.tags?.[0] || "v1.0").replaceAll("*", "1.0") : "",
      commit: { sha: request ? "" : sha }, head: { sha: request ? sha : "" }, action: request ? "opened" : "", body: {},
    }
  }
  return {}
}

export function DryRun(p: { trigger: Trigger }) {
  return <TestForm<TestResult> url={endpoint(p.trigger, "test")} example={example(p.trigger)}
    hint="Check the saved trigger and preview its input without launching a run."
    jsonLabel={scheduled(p.trigger.kind) ? undefined : p.trigger.kind === "webhook" ? "Webhook request body" : "Normalized event"}>
    {result => <>
      <Outcome result={result} />
      <Show when={result.input !== undefined}><div><strong>Pipeline input</strong><pre>{JSON.stringify(result.input, null, 2)}</pre></div></Show>
    </>}
  </TestForm>
}

function Replay(p: { trigger: Trigger; delivery: Delivery; refresh: () => Promise<void> }) {
  const action = createAction()
  const [replayed, setReplayed] = createSignal("")
  function replay() {
    if (!confirm(`Replay delivery ${p.delivery.id} using ${p.trigger.name} v${p.delivery.version} and its original pipeline revision? This can start another run.`)) return
    void action.run(async () => {
      setReplayed("")
      const result = await post<{ deliveryId: string }>(endpoint(p.trigger, "replay"), { delivery: p.delivery.id })
      setReplayed(result.deliveryId)
      await p.refresh()
    })
  }
  return <div class="trigger-replay">
    <button class="trigger-action" onClick={replay} disabled={p.trigger.paused || action.busy()}><RotateCcw /> {action.busy() ? "Replaying…" : "Replay"}</button>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <Show when={replayed()}><p role="status">Replay requested: <code>{replayed()}</code></p></Show>
  </div>
}

export function Deliveries(p: { trigger: Trigger }) {
  return <EventHistory<Delivery> url={endpoint(p.trigger, "deliveries")} name="deliveries"
    statuses={["submitted", "pending", "filtered", "invalid"]}
    searchText={d => [d.id, d.key, d.run, d.revision, d.error].join(" ")}
    hint={<Show when={p.trigger.paused} fallback={
      <Show when={!scheduled(p.trigger.kind)}><p>Only events with stored payloads can be replayed.</p></Show>
    }><p>Resume this trigger to replay deliveries.</p></Show>}>
    {(d, refresh) => <article>
      <div>
        <Received at={d.receivedAt} duplicates={d.duplicates} />
        <Show when={d.scheduledAt}>{at => <p>Scheduled for {dateTime(at())}</p>}</Show>
        <details>
          <summary>Delivery details</summary>
          <p>ID: <code>{d.id}</code> · Trigger v{d.version}</p>
          <Show when={d.key}><p>Key: <code>{d.key}</code></p></Show>
          <Show when={d.revision}><p>Revision: <code title={d.revision}>{short(d.revision)}</code></p></Show>
        </details>
      </div>
      <Outcome result={d} />
      <div class="delivery-actions">
        <RunLink run={d.run} />
        <Show when={d.replayable}><Replay trigger={p.trigger} delivery={d} refresh={refresh} /></Show>
      </div>
    </article>}
  </EventHistory>
}
