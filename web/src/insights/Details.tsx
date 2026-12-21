import { createMemo, createSignal, For, Show } from "solid-js"
import { ArrowRight, SquareTerminal } from "@lucide/solid"
import { dateTime, duration, label, runHref, size, Status, UsageDetails, type Detail, type Log, type Step, type Values } from "../model"
import { short } from "../catalog"
import { logBuffer, logHref } from "../logOutput"
import { FleetPager, pageSize } from "../FleetPager"
import { intervalLabel } from "./Filters"
import { createRunRequest, RequestStatus } from "./runRequest"
import { reportURL } from "./report"
import { scope, type Bucket, type Overview, type Recent, type View, type Window } from "./types"

export function RunList(p: View & { rows: Recent[]; total: number; recent?: boolean }) {
  const [order, setOrder] = createSignal("new")
  const [offset, setOffset] = createSignal(0)
  const sort = createMemo(() => p.recent ? p.query.get("order") || "new" : order())
  const [failedOnly, setFailedOnly] = createSignal(false)
  const failed = createMemo(() => p.recent ? p.query.get("failed") === "1" : failedOnly())
  const rows = createMemo(() => {
    const list = failed() ? p.rows.filter(r => r.status === "failed") : p.rows
    if (sort() === "queue") return [...list].sort((a,b) => b.queueUs - a.queueUs)
    return sort() === "slow" ? [...list].sort((a,b) => b.durationUs - a.durationUs) : list
  })
  const start = () => {
    const n = p.recent ? Number(p.query.get("start")) : offset()
    return n >= 0 && n < rows().length && n % pageSize === 0 ? n : 0
  }
  const page = createMemo(() => rows().slice(start(), start() + pageSize))
  function change(order: string, start: number, only = failed()) {
    if (p.recent) location.hash = p.href({ order, start: start ? String(start) : "", failed: only ? "1" : "" })
    else { setOrder(order); setOffset(start); setFailedOnly(only) }
  }
  return <section class="ix-runs">
    <div>
      <h2>{p.recent ? "Recent runs" : "Runs"} <small>{rows().length.toLocaleString()}</small></h2>
      <label><input type="checkbox" checked={failed()} onChange={e => change(sort(), 0, e.currentTarget.checked)} />Failed only</label>
      <select aria-label="Order runs" value={sort()} onChange={e => change(e.currentTarget.value, 0)}>
        <option value="new">Newest first</option>
        <option value="slow">Longest first</option>
        <Show when={p.recent}><option value="queue">Longest queue</option></Show>
      </select>
    </div>
    <Show when={p.total > p.rows.length}><p class="hint">Showing the latest {p.rows.length} of {p.total.toLocaleString()} runs. Filters and sorting apply to these runs.</p></Show>
    <Show when={rows().length} fallback={<p class="missing">No matching runs in this interval.</p>}>
      <Show when={p.recent} fallback={
        <For each={page()}>{run =>
          <a class="cx-row" href={p.analyze(run.id)} title={`Analyze ${run.id}`}>
            <Status value={run.status} />
            <span><strong>{scope(run)}</strong><span><code>{run.id}</code> · {dateTime(run.startedAt)}</span></span>
            <strong>{duration(run.durationUs)}</strong>
          </a>
        }</For>
      }>
        <table class="ix-recent" aria-label="Recent runs" data-queue={sort() === "queue" ? "" : undefined}>
          <thead><tr>
            <th>Run</th><th>Status</th><th class="ix-revision">Revision</th>
            <th class="ix-execution">Execution</th><th class="ix-queue">Queue</th><th>Elapsed</th>
          </tr></thead>
          <tbody><For each={page()}>{run => <tr>
            <td>
              <a href={p.analyze(run.id)} title={`Analyze ${run.id} · ${scope(run)} · ${dateTime(run.startedAt)} · ${duration(run.executionUs)} execution · ${duration(run.queueUs)} queued · ${run.revision}`}>
                <strong>{scope(run)}</strong>
                <span><code>{run.id}</code><time>{dateTime(run.startedAt)}</time></span>
              </a>
            </td>
            <td><Status value={run.status} badge /></td>
            <td class="ix-revision"><code title={run.revision}>{short(run.revision) || "—"}</code></td>
            <td class="ix-execution">{duration(run.executionUs)}</td>
            <td class="ix-queue">{duration(run.queueUs)}</td>
            <td>{duration(run.durationUs)}</td>
          </tr>}</For></tbody>
        </table>
      </Show>
      <Show when={rows().length > pageSize}>
        <FleetPager count={rows().length} start={start()} move={i => change(sort(), i)} subject="runs" />
      </Show>
    </Show>
  </section>
}

export function BucketDetail(p: View & { bucket: Bucket; report: Overview; zoom: (range: Window) => void }) {
  // For a sparse interval we usually already have every matching run.
  const selected = createMemo(() => p.report.recent.filter(r => r.startedAt >= p.bucket.from && r.startedAt < p.bucket.to))
  const more = createRunRequest<{ recent: Recent[] }>(() =>
    selected().length < Math.min(p.bucket.count, p.report.recent.length)
      ? reportURL(p.query, p.bucket, "recent") : "")
  return <div class="ix-detail">
    <strong>{intervalLabel(p.bucket)}</strong>
    <p>Completed runs started in this interval.</p>
    <dl>
      <div><dt>Passed</dt><dd>{p.bucket.passed}</dd></div>
      <div><dt>Failed</dt><dd>{p.bucket.failed}</dd></div>
      <div><dt>Canceled</dt><dd>{p.bucket.canceled}</dd></div>
      <div><dt>Median duration</dt><dd>{duration(p.bucket.p50Us)}</dd></div>
      <div><dt>P95 duration</dt><dd>{duration(p.bucket.p95Us)}</dd></div>
      <div><dt>Total execution</dt><dd>{duration(p.bucket.executionUs)}</dd></div>
      <div><dt>Total queue</dt><dd>{duration(p.bucket.queueUs)}</dd></div>
    </dl>
    <button class="launch-link" onClick={() => p.zoom(p.bucket)}>Zoom to interval <ArrowRight /></button>
    <RequestStatus request={more} loading="Loading runs…" />
    <Show when={!more.loading && !more.error}><RunList {...p} total={p.bucket.count} rows={more.data?.recent ?? selected()} /></Show>
  </div>
}

export function RecoveryDetail(p: View & { window: Window }) {
  // Keep the investigation fixed while live system gauges continue polling.
  const { from, to } = p.window
  const report = createRunRequest<{ recent: Recent[] }>(() => `/api/insights?recent=recovered&from=${from}&to=${to}`)
  return <div class="ix-detail">
    <strong>{intervalLabel({ from, to })}</strong>
    <p>Up to 100 recent completed runs started in this range, across all projects, with work repeated after an unknown outcome.</p>
    <RequestStatus request={report} loading="Loading recovered runs…" />
    <Show when={report.data}>{data =>
      <RunList {...p} rows={data().recent} total={data().recent.length}
        analyze={id => p.href({ id, stepView: "Retries" }, "run")} />
    }</Show>
  </div>
}

function Output(p: { id: string; step: Step; attempt: number }) {
  const output = createRunRequest<{ logs: Log[] | null; truncated: boolean }>(() => "/api/logs?" + new URLSearchParams({
    id: p.id, invocation: String(p.step.id), attempt: String(p.attempt),
  }))
  const text = createMemo(() => logBuffer()(output.data?.logs || []).map(line => line.text).join("\n"))
  return <>
    <RequestStatus request={output} loading="Loading output…" />
    <Show when={output.data}>{data => <>
      <Show when={text()} fallback={<p>{data().truncated ? "No output in the latest log batches." : "No recorded output."}</p>}>
        <pre class="ix-output">{text()}</pre>
        <Show when={data().truncated}><p>Showing the end of the recorded output.</p></Show>
      </Show>
    </>}</Show>
    <a class="link" href={logHref(p.id, p.step.id)}>Full step logs <ArrowRight /></a>
  </>
}

function Attempt(p: { view: View; id: string; step: Step; logs: boolean; previews: boolean; values?: Values }) {
  const s = p.step
  const attempt = createMemo(() => {
    const n = Number(p.view.query.get("attempt"))
    return Number.isInteger(n) && n > 0 && n <= s.attempts! ? n : s.attempts!
  })
  const history = new Map(s.history?.map(a => [a.number, a]))
  const record = createMemo(() => history.get(attempt()) || (attempt() === s.attempts ? s : undefined))
  const input = p.values?.input
  return <>
    <Show when={(s.attempts ?? 0) > 1}>
      <select aria-label="Attempt" value={attempt()} onChange={e => location.replace(p.view.href({ attempt: e.currentTarget.value }))}>
        <For each={Array.from({ length: s.attempts! }, (_, i) => i + 1)}>{n =>
          <option value={n}>Attempt {n} · {label(history.get(n)?.status || s.status)}</option>
        }</For>
      </select>
    </Show>
    <Show when={record()}>{a => <>
      <dl>
        <Show when={a().agent}><div><dt>Agent</dt><dd>{a().agent}</dd></div></Show>
        <Show when={a().startedAt}>{start => <div><dt>Started</dt><dd>{dateTime(start())}</dd></div>}</Show>
        <Show when={a().startedAt && a().endedAt}>
          <div><dt>Execution</dt><dd>{duration(a().endedAt! - a().startedAt!)}</dd></div>
        </Show>
        <Show when={s.options?.resources?.memory}>{bytes =>
          <div><dt>Requested memory</dt><dd>{size(bytes())}</dd></div>
        }</Show>
        <Show when={a().failure}>{failure =>
          <div><dt>Failure</dt><dd>{label(failure().kind)} {failure().exitCode != null && `· Exit ${failure().exitCode}`}</dd></div>
        }</Show>
      </dl>
      <Show when={p.previews && a().error}><p class="error">{a().error}</p></Show>
      <Show when={a().usage} keyed>{usage => <UsageDetails usage={usage} />}</Show>
    </>}</Show>
    <h3><SquareTerminal /> Output</h3>
    <Show when={p.logs} fallback={<p>Log access required.</p>}>
      <Output id={p.id} step={s} attempt={attempt()} />
    </Show>
    <Show when={p.previews}>
      <Show when={input !== undefined}>
        <h3>Step input</h3><pre class="ix-output">{JSON.stringify(input, null, 2)}</pre>
      </Show>
      <Show when={attempt() === s.attempts && p.values?.output !== undefined}>
        <h3>Step result</h3><pre class="ix-output">{JSON.stringify(p.values?.output, null, 2)}</pre>
      </Show>
    </Show>
  </>
}

export function Invocation(p: View & { id: string; invocation: number }) {
  const detail = createRunRequest<Detail>(() => "/api/run?" + new URLSearchParams({
    id: p.id, limit: "1", offset: String(p.invocation - 1),
  }))
  return <div class="ix-detail">
    <a class="link" href={runHref(p.id, p.invocation)}>{p.id} · Open in run <ArrowRight /></a>
    <RequestStatus request={detail} loading="Loading step…" />
    <Show when={detail.data} keyed>{d =>
      <Show when={d.invocations?.find(n => n.kind === "step" && n.id === p.invocation)} keyed
        fallback={<p>Step unavailable.</p>}>{s => <>
        <h3><Status value={s.status} badge />{s.name} · #{s.id}</h3>
        <Show when={s.attempts} fallback={<p>No recorded attempts.</p>}>
          <Attempt view={p} id={p.id} step={s} logs={!p.coordinator || !!d.canReadLogs}
            previews={!p.coordinator || !!d.canReadPreviews} values={d.values?.[s.id]} />
        </Show>
      </>}</Show>
    }</Show>
  </div>
}
