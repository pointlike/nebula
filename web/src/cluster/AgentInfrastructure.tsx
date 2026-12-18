import type { JSX } from "@solidjs/web"
import { createMemo, createSignal, For, Show } from "solid-js"
import { dateTime, duration, size } from "../model"
import { queueHref, type Infrastructure, type Snapshot } from "./types"

function Records(p: { title: string; count: number; children: JSX.Element }) {
  const [open, setOpen] = createSignal(false)
  return <details onToggle={e => setOpen(e.currentTarget.open)}>
    <summary>{p.title} <small>{p.count}</small></summary>
    <Show when={open()}><ul>{p.children}</ul></Show>
  </details>
}

export function AgentInfrastructure(p: { data: Snapshot }) {
  const draining = createMemo(() => p.data.agents.filter(a => a.draining).length)
  const queued = createMemo(() => p.data.queues.reduce((sum, q) => sum + q.waiting, 0))
  return <section class="sheet ag-infra" aria-label="Infrastructure">
    <dl>
      <div>
        <dt>Registered agents</dt>
        <dd><strong class={draining() === p.data.agents.length ? "problem" : ""}>{p.data.agents.length}</strong>
          <Show when={p.data.infrastructure?.recovering}>{n => <small class="epoch">{n()} recovering</small>}</Show>
        </dd>
        <dd>{p.data.agents.length - draining()} accepting · {draining()} draining</dd>
        <dd><a class="link" href={queueHref()}>{p.data.queues.length} queues · {queued()} queued</a></dd>
      </div>
      <Show when={p.data.infrastructure?.database && p.data.infrastructure}>{data => <Fields data={data()} />}</Show>
    </dl>
    <Show when={p.data.infrastructure}>{data => <History data={data()} />}</Show>
  </section>
}

function Fields(p: { data: Infrastructure }) {
  const traffic = () => p.data.storage !== "none" && p.data.transfers
  return <>
    <div>
      <dt>Leader</dt>
      <dd aria-live="polite">
        <strong class={!p.data.leader ? "problem" : ""}>{p.data.leader || (p.data.epoch ? "No leader" : "Unavailable")}</strong>
        <Show when={p.data.epoch}><small class="epoch">Epoch {p.data.epoch}</small></Show>
      </dd>
      <Show when={p.data.expires}>{at => <dd>Lease expiry {dateTime(at())}</dd>}</Show>
    </div>
    <div>
      <dt>Database</dt>
      <dd><strong>{p.data.database === "postgres" ? "PostgreSQL" : "SQLite"}</strong></dd>
      <Show when={p.data.database === "postgres"}>
        <dd>Renewal latency {duration(p.data.databaseMicros)}</dd>
      </Show>
    </div>
    <div>
      <dt>Archive{traffic() && (p.data.database === "postgres" ? " · since leadership" : " · since startup")}</dt>
      <dd>
        <strong>{{ s3: "S3", local: "Local", none: "Not configured" }[p.data.storage]}</strong>
        <Show when={traffic()}>{t =>
          <small role="status" class={t().failures ? "problem" : "healthy"}>
            {t().failures} transfer {t().failures === 1 ? "failure" : "failures"}
          </small>
        }</Show>
      </dd>
      <Show when={traffic()}>{t =>
        <dd><span>{size(t().uploaded)} uploaded</span><span>{size(t().downloaded)} downloaded</span></dd>
      }</Show>
    </div>
  </>
}

function History(p: { data: Infrastructure }) {
  return <Show when={p.data.database === "postgres" || p.data.replicas?.length || p.data.history?.length}>
    <div class="infra-records">
      <Records title="Replicas" count={p.data.replicas?.length ?? 0}>
        <For each={p.data.replicas} keyed={r => r.id} fallback={<li>No replicas reported</li>}>{r => <li>
          <strong>{r().id} <Show when={r().id === p.data.leader}><small class="epoch">Leader</small></Show></strong>
          <span>Last seen {r().lastSeen ? dateTime(r().lastSeen) : "—"}</span>
        </li>}</For>
      </Records>
      <Records title="Failover history" count={p.data.history?.length ?? 0}>
        <For keyed={false} each={p.data.history} fallback={<li>No leadership history reported</li>}>{entry => <li>
          <strong>Epoch {entry().epoch} · {entry().leader}</strong>
          <span>{entry().at ? dateTime(entry().at) : "—"}</span>
        </li>}</For>
      </Records>
    </div>
  </Show>
}
