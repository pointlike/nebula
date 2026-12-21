import { createMemo, createUniqueId, For, Match, onSettled, Show, Switch } from "solid-js"
import { ArrowRight, ChevronDown, FileBox, LocateFixed, Server } from "@lucide/solid"
import { LogViewer, type Logs } from "../logs/LogViewer"
import { artifacts } from "./Artifacts"
import { StepSummary, StepValue, type StepContext } from "./Inspector"
import { dateTime, elapsed, label, size, Status, stepStatus } from "./model"
import { defaultPanel, type StepPanel } from "./runOutput"

type Props = StepContext & {
  logs?: Logs; partial: boolean; truncated: boolean; tabs: StepPanel[]; panel: StepPanel
  change: (name: StepPanel) => void; openArtifacts: () => void
  follow: boolean; toggleFollow?: () => void; chooseStep?: () => void; choosing: boolean
}

function Heading(p: Props) {
  const status = () => stepStatus(p.node, p.run)
  const exit = () => p.node.failure?.exitCode ?? (status() === "failed" ? p.node.history?.at(-1)?.failure?.exitCode : undefined)
  return <header class="developer-selected">
    <h2 aria-live="polite" title={p.node.name}>
      <Show when={p.chooseStep} fallback={p.node.name}>
        <button aria-label={`Choose a step, ${p.node.name}, ${label(status())}`} aria-haspopup="dialog"
          aria-expanded={p.choosing ? "true" : "false"} onClick={() => p.chooseStep?.()}>
          <Status value={status()} /><strong>{p.node.name}</strong><ChevronDown />
        </button>
      </Show>
    </h2>
    <time>{elapsed(p.node, p.node.endedAt || p.run.endedAt || p.now, p.run.endedAt)}</time>
    <Show when={p.node.agent}>{agent =>
      <span class="developer-worker" title={`Worker: ${agent()}`}><Server /><span>{agent()}</span></span>
    }</Show>
    <Show when={exit() != null}><span class="developer-exit">Exit {exit()}</span></Show>
    <Show when={p.toggleFollow}>
      <button class="icon" aria-label="Follow active step" aria-pressed={p.follow ? "true" : "false"}
        title={p.follow ? "Pin this step" : "Follow active step"} onClick={() => p.toggleFollow?.()}><LocateFixed /></button>
    </Show>
  </header>
}

// Summarize small, flat results without guessing a handler-specific schema.
// Structured data and scalars open directly on the original JSON.
function Result(p: StepContext & { openArtifacts: () => void }) {
  const tree = createMemo(() => p.canReadArtifacts && p.canReadPreviews && artifacts([p.node], p.run)[0]?.ref)
  const fields = createMemo(() => {
    const value = p.values?.output
    if (!value || typeof value !== "object" || Array.isArray(value) || tree()) return []
    const entries = Object.entries(value)
    return entries.length <= 16 && entries.every(([, v]) => v === null || typeof v !== "object") ? entries : []
  })
  return <div class="developer-result">
    <Show when={tree()}>{ref =>
      <button class="developer-artifact" onClick={() => p.openArtifacts()}>
        <FileBox />Output tree <span>{size(ref().size)}</span><ArrowRight />
      </button>
    }</Show>
    <Show when={fields().length}>
      <dl><For each={fields()}>{([key, value]) =>
        <div><dt>{key}</dt><dd>{value === "" ? '""' : String(value)}</dd></div>
      }</For></dl>
    </Show>
    <details open={!fields().length && !tree()}>
      <summary>Output JSON</summary>
      <StepValue {...p} output />
    </details>
  </div>
}

function Overview(p: StepContext) {
  return <div class="developer-overview">
    <div class="developer-status">
      <Status value={stepStatus(p.node, p.run)} badge />
      <span>{label(p.node.kind)} #{p.node.id}</span>
      <Show when={p.node.handler}><code>{p.node.handler}</code></Show>
      <Show when={p.node.endedAt}>{at => <span>Finished {dateTime(at())}</span>}</Show>
    </div>
    <StepSummary {...p} />
  </div>
}

// The sidebar needs the effective tab, including automatic fallbacks after a
// tail arrives, so only one copy of the overview (and its signal form) mounts.
export function createConsoleTabs(step: () => StepContext, p: {
  logs?: Logs; linked: boolean; partial: boolean; choice?: StepPanel
}) {
  const logState = createMemo(() => {
    const logs = p.logs
    if (!logs) return "hidden"
    const lines = logs.lines(), latest = step().node.attempts
    if (!lines.length) return "empty"
    // A previous attempt can be the only one with output in a loaded
    // journal. Respect an explicit choice of earlier or all attempts.
    if (latest && latest > 1 && !p.partial && lines.at(-1)?.attempt !== latest &&
        logs.page(step().node.id).state.attempt == null && !lines.some(line => line.attempt === latest)) return "empty"
    return "present"
  })
  const automatic = createMemo(() => defaultPanel(step().node, step().values, p.logs?.loading?.() ? "loading" : logState(), p.linked))
  const tabs = createMemo(() => {
    const { node, values } = step()
    const names: StepPanel[] = []
    if (automatic() === "Overview") names.push("Overview")
    // Keep retries reachable even if the latest attempt wrote nothing.
    if (automatic() === "Logs" || p.logs && (p.partial || (node.attempts ?? 0) > 1)) names.push("Logs")
    if (values?.input !== undefined || values?.inputHash) names.push("Input")
    if (values?.output !== undefined || values?.outputHash || values?.size) names.push("Output")
    return names
  })
  const panel = createMemo(() => p.choice && tabs().includes(p.choice) ? p.choice : automatic())
  return { tabs, panel }
}

export function StepConsole(p: Props) {
  let pane!: HTMLElement
  const id = createUniqueId()
  function choose(name: StepPanel) {
    p.change(name)
    // The toolbar changes owners when entering or leaving Logs.
    onSettled(() => pane.querySelector<HTMLElement>(".developer-tabs [aria-selected=true]")?.focus({ preventScroll: true }))
  }
  function move(e: KeyboardEvent, name: StepPanel) {
    const list = p.tabs, index = list.indexOf(name)
    let target: number
    if (e.key === "ArrowRight") target = (index + 1) % list.length
    else if (e.key === "ArrowLeft") target = (index + list.length - 1) % list.length
    else if (e.key === "Home") target = 0
    else if (e.key === "End") target = list.length - 1
    else return
    e.preventDefault()
    choose(list[target])
  }
  const controls = () => <div class="developer-tabs" role="tablist" aria-label="Step information">
    <For each={p.tabs}>{name =>
      <button role="tab" aria-controls={id} aria-selected={p.panel === name ? "true" : "false"} tabindex={p.panel === name ? 0 : -1}
        onClick={() => choose(name)} onKeyDown={e => move(e, name)}>{name}</button>
    }</For>
  </div>
  return <section ref={pane} class="developer-step" aria-label="Selected step">
    <Heading {...p} />
    <Show when={p.panel === "Logs" && p.logs} keyed fallback={<>
      <div class="developer-tabrow">{controls()}</div>
      <div id={id} class="scroll developer-value" role="tabpanel" aria-label={p.panel} tabindex={0}>
        <Show when={p.node} keyed>{node =>
          <Switch>
            <Match when={p.panel === "Overview"}><Overview {...p} node={node} /></Match>
            <Match when={p.panel === "Input"}><StepValue {...p} node={node} output={false} /></Match>
            <Match when={p.panel === "Output"}><Result {...p} node={node} /></Match>
          </Switch>
        }</Show>
      </div>
    </>}>{logs =>
      <section id={id} class="developer-logs" role="tabpanel" aria-label="Step logs" data-partial={p.partial}>
        <Show when={p.partial}>
          <div class="developer-excerpt">
            <span>{p.truncated ? "Recent output only" : "Latest attempt only"}</span>
            <a class="link" href={logs.href(p.node.id, undefined, true)}>Load full logs</a>
          </div>
        </Show>
        <LogViewer logs={logs} scope={p.node.id} inspector partial={p.partial} focusTabs={controls()} />
      </section>
    }</Show>
  </section>
}
