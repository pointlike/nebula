import { createSignal, For, Show } from "solid-js"
import { RotateCcw } from "@lucide/solid"
import { post, short } from "./catalog"
import { createAction, dateTime } from "./model"
import { endpoint, liveList, scheduled, type Delivery, type TestResult, type Trigger } from "./trigger"
import { Badge, RunLink, TestForm } from "./TriggerUI"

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
    <p>{p.result.error || explanations[p.result.status]}</p>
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
      <Show when={result.input !== undefined}><pre>{JSON.stringify(result.input, null, 2)}</pre></Show>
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
    <button onClick={replay} disabled={p.trigger.paused || action.busy()}><RotateCcw /> {action.busy() ? "Replaying…" : "Replay"}</button>
    <Show when={action.error()}><div role="alert" class="error">{action.error()}</div></Show>
    <Show when={replayed()}><p role="status">Replay requested: <code>{replayed()}</code></p></Show>
  </div>
}

export function Deliveries(p: { trigger: Trigger }) {
  const list = liveList<Delivery>(() => endpoint(p.trigger, "deliveries"))
  return <div class="trigger-history">
    <div class="trigger-line">
      <p>Last 100 deliveries. <Show when={!scheduled(p.trigger.kind)}>
        Only events with stored payloads can be replayed.
      </Show></p>
      <button onClick={list.refresh}>Refresh</button>
    </div>
    <Show when={p.trigger.paused}><p>Resume this trigger to replay deliveries.</p></Show>
    <Show when={list.error()}><div role="alert" class="error">{list.error()}</div></Show>
    <For each={list.items} fallback={<Show when={!list.error()}><p>{list.loaded() ? "No deliveries yet." : "Loading deliveries…"}</p></Show>}>
      {d => <article>
        <div>
          <time>{dateTime(d.receivedAt)}</time>
          <Show when={d.scheduledAt}>{at => <p>Scheduled for {dateTime(at())}</p>}</Show>
          <details>
            <summary>Delivery details</summary>
            <p>ID: <code>{d.id}</code> · Trigger v{d.version}</p>
            <Show when={d.key}><p>Key: <code>{d.key}</code></p></Show>
            <Show when={d.revision}><p>Revision: <code title={d.revision}>{short(d.revision)}</code></p></Show>
          </details>
          <Show when={d.duplicates}><small>{d.duplicates} duplicate{d.duplicates === 1 ? "" : "s"}</small></Show>
        </div>
        <Outcome result={d} />
        <div>
          <RunLink run={d.run} />
          <Show when={d.replayable}><Replay trigger={p.trigger} delivery={d} refresh={list.refresh} /></Show>
        </div>
      </article>}
    </For>
  </div>
}
