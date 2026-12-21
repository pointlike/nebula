import { createMemo, For, Show } from "solid-js"
import { ArrowUp, ArrowUpRight, ChevronRight, Clock3, Pause, Play, Server, Workflow } from "@lucide/solid"
import { priorities } from "../catalog"
import { dateTime, duration, label, runHref, size, time, UsageDetails } from "../model"
import { agentHref, bindingNames, cores, executing, poolHref, queueHref, type Queue, type View, type Work, type Worker } from "./types"
import { Badge } from "./ui"
import { localPage, Pager } from "./QueueList"
import { estimate } from "./capacity"

export function QueueAction(p: { view: View; queue: Queue }) {
  const action = () => p.queue.paused ? "Resume" : "Pause"
  function confirm() {
    if (p.view.busy || p.view.stale) return
    const { name, paused } = p.queue
    const message = paused
      ? "Waiting steps can start as soon as the run limit and agent capacity allow."
      : "Steps already assigned to agents can continue. New and waiting steps will stay queued until you resume this queue."
    p.view.confirm(`${action()} ${name}?`, message, `${action()} queue`,
      () => p.view.control(paused ? "unpause" : "pause", name))
  }
  return <button class={p.queue.paused ? "primary header-action" : "launch-link header-action"} onClick={confirm}
    aria-haspopup="dialog" title={`${action()} queue`}
    aria-disabled={p.view.busy || p.view.stale ? "true" : undefined} aria-label={`${action()} queue ${p.queue.name}`}>
    <Show when={p.queue.paused} fallback={<Pause />}><Play /></Show><span>{action()} queue</span>
  </button>
}

export function Priority(p: { view: View; run: string; priority: string }) {
  const priority = () => p.priority || "normal"
  const disabled = () => p.view.busy || p.view.stale
  function change(select: HTMLSelectElement) {
    const run = p.run, next = select.value
    select.value = priority()
    if (disabled() || priority() === next) return
    p.view.confirm(`Change priority for ${run}?`,
      `Change the whole run from ${label(priority())} to ${label(next)}. This affects scheduling for every waiting step. Running steps will continue.`,
      "Change priority", () => p.view.control("priority", run, next))
  }
  return <select value={priority()} aria-label={`Priority for ${p.run}`} aria-disabled={disabled() ? "true" : undefined}
    onChange={e => change(e.currentTarget)}>
    <For each={priorities}>{key => <option disabled={disabled()} value={key}>{label(key)}</option>}</For>
  </select>
}

function explanation(w: Work, queue?: Queue) {
  switch (w.reason) {
    case "queue paused": return `The ${w.queue} queue is paused. Resume it to allow new assignments.`
    case "queue run limit": return `The ${w.queue} queue has reached its concurrent run limit${
      queue?.maxConcurrentRuns ? ` (${queue.maxConcurrentRuns})` : ""}. Another run must release its last agent slot.`
    case "run parallelism limit": return "This run has reached its parallelism limit. Another step in the same run must release a slot."
    case "concurrency group limit": return "The concurrency group has reached its limit. Another step must release a permit."
    case "no matching agent": return "No matching agent. Check the handler, execution permissions and placement requirements below."
    case "matching agent draining": return "A matching agent is draining. Check the agent’s maintenance and drain status."
    case "reserved for critical work": return "Capacity is reserved for critical work. This step needs enough unreserved capacity on one agent."
    case "capacity protected for older work": return "The scheduler is keeping capacity free for an older step. This step can use another eligible agent."
    case "workspace disk reserved": return "A workspace is holding disk space on a matching agent. It will release the space when it closes."
    case "binding unavailable": return "No eligible agent provides all the requested secrets or resources. Check the bindings below."
    case "waiting for free resources": return "Waiting for free resources. The request must fit on one eligible agent."
    case "agent concurrency limit": return "A matching agent has reached its concurrency limit. This step needs an available slot."
    case "request exceeds agent capacity": return "The request exceeds agent capacity. Review the resource request or connect a larger eligible agent."
    default:
      if (w.reason?.startsWith("collecting capacity on ")) return `${label(w.reason)}. The scheduler is reserving space for this step as other work finishes.`
      return w.reason ? label(w.reason) : "Awaiting placement"
  }
}

function obstacle(w: Work, a: Worker) {
  const reason = w.blocked && Object.hasOwn(w.blocked, a.id) && w.blocked[a.id]
  if (!reason) return "No blocker reported"
  if (reason === "agent concurrency limit" && a.maxConcurrent) return `${label(reason)} (${a.running}/${a.maxConcurrent})`
  if (reason === "pool mismatch" && a.pool) return `${label(reason)} (${a.pool})`
  if (reason === "waiting for free resources" || reason === "request exceeds agent capacity") {
    const { capacity, used } = a
    const available = (key: "memory" | "disk") => capacity[key] ? size(capacity[key] - used[key]) + " free" : "unmetered"
    return `${label(reason)} · CPU ${cores(capacity.cpuMillis - used.cpuMillis)} free, memory ${available("memory")}, disk ${available("disk")}`
  }
  return label(reason)
}

function Decisions(p: { work: Work; agents: Worker[] }) {
  const page = localPage(() => p.agents)
  return <div class="q-paged">
    <For each={page.items()} keyed={a => a.id}>{agent =>
      <a class="q-placement" href={agentHref(agent().id)}>
        <strong>{agent().id}</strong><span>{obstacle(p.work, agent())}</span><ChevronRight />
      </a>
    }</For>
    <Pager subject="agents" total={p.agents.length} start={page.start()} move={page.move} />
  </div>
}

function Placement(p: { work: Work; agents: Worker[] }) {
  const pools = createMemo(() => {
    const pool = p.work.options.requires?.pool
    const same: Worker[] = [], others: Worker[] = []
    for (const a of p.agents) {
      if (pool && a.pool !== pool) others.push(a)
      else same.push(a)
    }
    return { same, others }
  })
  return <section>
    <h3>Agent placement</h3>
    <Show when={p.agents.length} fallback={<p>No registered agents.</p>}>
      <Show when={p.work.blocked} fallback={<p>No agent decisions reported.</p>}>
        <Show when={!pools().same.length}><p>No registered agents in the required pool.</p></Show>
        <Decisions work={p.work} agents={pools().same} />
        <Show when={pools().others.length}>
          <details>
            <summary>Other pools ({pools().others.length})</summary>
            <Decisions work={p.work} agents={pools().others} />
          </details>
        </Show>
      </Show>
    </Show>
  </section>
}

function Request(p: { work: Work }) {
  const options = () => p.work.options
  const req = () => options().requires
  const resources = () => options().resources
  return <section>
    <h3>Resource request</h3>
    <dl>
      <div><dt>CPU cores</dt><dd>{resources().cpuMillis / 1000}</dd></div>
      <div><dt>Memory</dt><dd>{resources().memory ? size(resources().memory) : "None"}</dd></div>
      <div><dt>Disk</dt><dd>{resources().disk ? size(resources().disk) : "None"}</dd></div>
    </dl>
    <div class="q-needs">
      <Show when={options().preferredCPUMillis}>{n => <>Preferred CPU <strong>{cores(n())}</strong></>}</Show>
      Pool <strong><Show when={req()?.pool} fallback="Any">{name => <a class="link" href={poolHref(name())}>{name()}</a>}</Show></strong>
      <Show when={req()?.os || options().environment?.pin?.os}>{os => <>OS <strong>{os()}</strong></>}</Show>
      <Show when={req()?.arch || options().environment?.pin?.arch}>{arch => <>Arch <strong>{arch()}</strong></>}</Show>
      <Show when={options().environment?.name}>{env => <>Environment <strong>{env()}</strong></>}</Show>
      <Show when={options().environment?.network}>{net => <>Network <strong>{net()}</strong></>}</Show>
      <Show when={req()?.labels?.length}>Labels <small>{req()?.labels?.join(", ")}</small></Show>
    </div>
    <Show when={bindingNames(options().bindings)}>{names => <p>Bindings: <strong>{names()}</strong></p>}</Show>
    <Show when={options().concurrency?.group}>{key =>
      <p>Permit: <strong>{key()}</strong><Show when={options().concurrency?.limit}>{n => <> · Limit {n()}</>}</Show></p>
    }</Show>
  </section>
}

export function WorkInspector(p: View & { work: Work }) {
  const w = () => p.work
  const ready = () => w().state === "queued"
  const queue = createMemo(() => p.data.queues.find(q => q.name === w().queue))
  const since = () => executing(w()) ? w().since : w().queuedAt
  return <div class="q-inspector">
    <div class="q-context">
      <Badge tone={executing(w()) ? "blue" : "amber"}>{label(w().state)}</Badge>
      <span title={dateTime(since())}>{executing(w()) ? "Assigned for" : "Waiting"} {duration(p.now - since(), true)}</span>
    </div>
    <Show when={ready()}>
      <div class="q-why" role="status">
        <h3><Clock3 />Why is this queued?</h3>
        <p>{explanation(w(), queue())}</p>
        <Show when={!p.stale && !queue()?.paused && estimate(w().startUs)}>{wait =>
          <p><strong>Estimated start in {wait()}</strong> if no new work arrives.</p>
        }</Show>
        <Show when={queue()?.paused && queue()}>{q => <QueueAction queue={q()} view={p} />}</Show>
        <Show when={w().reason === "queue run limit"}>
          <a class="link" href={queueHref(w().queue, "runs")}>View live runs<ChevronRight /></a>
        </Show>
      </div>
    </Show>
    <Show when={w().agent}>{agent =>
      <a class="q-assigned" href={agentHref(agent(), "work")}>
        <Server /><span><strong>{agent()}</strong>
          <span title={dateTime(w().since)}>Assigned at {time(w().since)} · Waited {duration(w().since - w().queuedAt)} for placement</span>
        </span><ChevronRight />
      </a>
    }</Show>
    <a class="q-origin" href={runHref(w().run, w().invocation)}>
      <Workflow /><span><strong>{w().pipeline || w().step}</strong>
        <span><code>{w().run}</code> · Step #{w().invocation} · Attempt {w().attempt}
          <Show when={w().preemptions}>{n => <> · Preemptions: {n()}</>}</Show>
        </span>
        <Show when={w().pipeline || w().step !== w().handler}>
          <span>{w().pipeline && w().step !== w().handler && `${w().step} · `}{w().handler}</span>
        </Show>
      </span><ArrowUpRight />
    </a>
    <Show when={w().sample}>{sample =>
      <section>
        <h3>Live usage</h3>
        <p>Sample at {dateTime(sample().at)}</p>
        <UsageDetails usage={sample().usage} />
      </section>
    }</Show>
    <Request work={w()} />
    <section>
      <div class="q-levels">
        <label>Run priority <Priority view={p} run={w().run} priority={w().priority} /></label>
        <Show when={ready()}>
          <div>Effective priority
            <strong><Show when={w().priority !== w().effectivePriority}><ArrowUp /></Show>{label(w().effectivePriority)}</strong>
          </div>
        </Show>
      </div>
      <Show when={ready() && ["low", "normal"].includes(w().priority)}>
        <p>Every 30 seconds in the queue raises this step’s priority by one level, up to High.</p>
      </Show>
    </section>
    <Show when={ready()}><Placement work={w()} agents={p.data.agents} /></Show>
  </div>
}
