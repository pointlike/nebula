import { createMemo, createSignal, For, Show, untrack } from "solid-js"
import { ArrowRight, CalendarClock, CalendarDays, ChevronLeft, ChevronRight, Globe, Timer } from "@lucide/solid"
import { key } from "../catalog"
import { scheduled } from "../trigger"
import { agenda, dayLimit, midnight, zone, type Slot } from "./schedule"
import type { View } from "./types"
import "./upcoming.css"

const ranges = [["today", "Today"], ["tomorrow", "Tomorrow"], ["week", "Next 7 days"]] as const
const pageSize = 16
const groupSize = 6
const date = new Intl.DateTimeFormat("en-GB", { timeZone: zone, weekday: "long", day: "numeric", month: "short" })
const shortDate = new Intl.DateTimeFormat("en-GB", { timeZone: zone, weekday: "short", day: "numeric" })
const clock = new Intl.DateTimeFormat("en-GB", { timeZone: zone, hour: "2-digit", minute: "2-digit", second: "2-digit" })
const offset = new Intl.DateTimeFormat("en-GB", { timeZone: zone, timeZoneName: "shortOffset" })
const count = (n: number, noun: string) => `${n} ${noun}${n === 1 ? "" : "s"}`

function time(at: number) {
  const full = clock.format(at / 1000)
  if (at % 1e6) return `${full}.${String(at % 1e6).padStart(6, "0").replace(/000$/, "")}`
  return at % 60e6 ? full : full.slice(0, 5)
}

function TimeSlot(p: { slot: Slot; view: View; showOffset: boolean }) {
  const collision = () => p.slot.triggers.length > 1
  const [expanded, expand] = createSignal(false)
  const entries = createMemo(() => expanded() ? p.slot.triggers : p.slot.triggers.slice(0, groupSize))
  return <div class="ag-slot" data-collision={collision() || undefined}>
    <div class="ag-time">
      <time datetime={new Date(p.slot.at / 1000).toISOString()}>{time(p.slot.at)}</time>
      <Show when={p.showOffset}>
        <span class="hint">{offset.formatToParts(p.slot.at / 1000).find(part => part.type === "timeZoneName")?.value}</span>
      </Show>
      <Show when={collision()}><span class="cx-badge" data-tone="amber">{p.slot.triggers.length} at once</span></Show>
    </div>
    <div>
      <For each={entries()}>{t =>
        <div class="ag-entry">
          <a class="ag-trigger" href={p.view.inspect("trigger", t.id)} title={`Inspect ${t.project}/${t.name}`}
            aria-current={p.view.query.get("inspect") === "trigger:" + t.id ? "true" : undefined}>
            <span class="glyph" aria-hidden="true">{t.every ? <Timer /> : <CalendarClock />}</span>
            <strong>{t.name}</strong>
          </a>
          <div class="ag-rule">{t.every ? `Every ${t.every}` : <><code>{t.cron}</code><span>{t.timezone || "UTC"}</span></>}</div>
          <a class="ag-pipeline" href={p.view.inspect("pipeline", key(t))} title={`Inspect pipeline ${key(t)}`}
            aria-current={p.view.query.get("inspect") === "pipeline:" + key(t) ? "true" : undefined}>
            <ArrowRight aria-hidden="true" />{key(t)}
          </a>
        </div>
      }</For>
      <Show when={p.slot.triggers.length > groupSize}>
        <button type="button" class="link ag-schedule-more" aria-expanded={expanded() ? "true" : "false"} onClick={() => expand(!expanded())}>
          {expanded() ? "Show fewer" : `Show ${p.slot.triggers.length - groupSize} more`}
        </button>
      </Show>
    </div>
  </div>
}

export function Upcoming(p: View) {
  let section!: HTMLElement
  const field = (name: string) => p.query.get(name) || ""
  const project = createMemo(() => p.pipe?.project || field("project"))
  const projects = createMemo(() => [...new Set(p.triggers.map(t => t.project))].sort())
  const range = createMemo(() => ranges.find(([id]) => id === field("agendaRange"))?.[0] ?? "today")

  // The coordinator advances nextAt on every dispatch without changing
  // version or phase. Only a definition or eligibility change invalidates
  // the week; reading the moving nextAt happens inside the calculation.
  const active = createMemo(() => p.triggers
    .filter(t => scheduled(t.kind) && !t.paused && (!project() || t.project === project()) &&
      (!p.pipe || key(t) === key(p.pipe)) && !p.issue(t))
    .map(t => ({ trigger: t, version: t.version })), {
    equals: (a, b) => a.length === b.length && a.every((r, i) => r.trigger === b[i].trigger && r.version === b[i].version),
  })
  function calculate(start: number, length: number, after?: number) {
    const rows = active()
    return untrack(() => agenda(rows.map(r => r.trigger), start, length, after))
  }
  const start = createMemo(() => midnight(p.now))
  const asOf = createMemo(() => p.now, { equals: (a, b) => Math.floor(a / 60e6) === Math.floor(b / 60e6) })
  const future = createMemo(() => range() === "today" ? [] : calculate(midnight(start(), 1), range() === "week" ? 6 : 1))
  const days = createMemo(() => range() === "tomorrow" ? future() : [...calculate(start(), 1, asOf()), ...future()])
  const day = createMemo(() => days().find(d => String(d.at) === field("agendaDay")) || days().find(d => d.starts) || days()[0])
  const showOffset = createMemo(() => new Date(day().at / 1000).getTimezoneOffset() !== new Date((day().end - 1) / 1000).getTimezoneOffset())
  const collisions = createMemo(() => field("agendaCollisions") === "1")
  const slots = createMemo(() => collisions() ? day().slots.filter(s => s.triggers.length > 1) : day().slots)
  const pages = () => Math.max(1, Math.ceil(slots().length / pageSize))
  const page = createMemo(() => Math.min(pages(), Math.max(1, Math.floor(Number(field("agendaPage"))) || 1)))
  const visible = createMemo(() => slots().slice((page() - 1) * pageSize, page() * pageSize))
  const href = (changes: Record<string, string>) => p.href({ agendaPage: "", inspect: "", ...changes })
  function go(n: number) {
    section.focus({ preventScroll: true })
    section.scrollIntoView({ block: "start" })
    location.hash = href({ agendaPage: n > 1 ? String(n) : "" })
  }

  return <div class="ag-upcoming">
    <div class="ag-schedule-tools">
      <nav class="ag-ranges" aria-label="Agenda range">
        <For each={ranges}>{([key, label]) =>
          <a href={href({ agendaRange: key === "today" ? "" : key, agendaDay: "" })}
            aria-current={range() === key ? "true" : undefined}>{label}</a>
        }</For>
      </nav>
      <Show when={!p.pipe}>
        <select aria-label="Project" value={project()} onChange={e => location.hash = href({ project: e.currentTarget.value })}>
          <option value="">All projects</option>
          <Show when={project() && !projects().includes(project())}><option value={project()}>{project()}</option></Show>
          <For each={projects()}>{name => <option value={name}>{name}</option>}</For>
        </select>
      </Show>
      <span class="ag-zone"><Globe />{zone}
        <Show when={day().at === start()}> · As of {clock.format(asOf() / 1000)}</Show>
      </span>
    </div>

    <Show when={range() === "week"}>
      <nav class="ag-week" aria-label="Scheduled starts by day">
        <For each={days()}>{d =>
          <a href={href({ agendaDay: String(d.at) })} aria-current={d === day() ? "date" : undefined}
            aria-description={`${date.format(d.at / 1000)}, ${d.limited ? "at least " : ""}${count(d.starts, "start")}, ${count(d.collisions, "collision")}`}>
            <span>{shortDate.format(d.at / 1000)}</span>
            <strong>{d.starts}{d.limited ? "+" : ""}</strong>
            <span class="ag-day-unit">{d.starts === 1 ? "start" : "starts"}</span>
          </a>
        }</For>
      </nav>
    </Show>

    <div class="ag-schedule-summary">
      <h2><CalendarDays />{date.format(day().at / 1000)}</h2>
      <span role="status">{count(day().starts, "start")} · {count(day().collisions, "collision")}</span>
      <label title="Show only times when multiple triggers fire together">
        <input type="checkbox" checked={collisions()}
          onChange={e => location.hash = href({ agendaCollisions: e.currentTarget.checked ? "1" : "" })} />
        Collisions only
      </label>
    </div>
    <Show when={day().unavailable.length}>
      <p class="ag-limit" role="status">Couldn’t preview {count(day().unavailable.length, "schedule")} in this browser.{" "}
        <a class="link" href={p.inspect("trigger", day().unavailable[0].id)}>Inspect {day().unavailable[0].name}</a>
      </p>
    </Show>
    <Show when={day().limited}>
      <p class="ag-limit">Preview and counts cover the first {dayLimit} distinct times{day().at === start() ? " after the time shown above" : " on this day"}.</p>
    </Show>
    <section class="cx-table ag-table" aria-label="Scheduled starts" ref={section} tabindex={-1}>
      <Show when={slots().length} fallback={
        <div class="ag-schedule-empty" role="status">
          <p>{collisions() ? "No collisions in this preview." : day().unavailable.length ? "No other starts to show." : "No active triggers scheduled for this day."}</p>
          <Show when={collisions()} fallback={
            <Show when={!p.pipe && (project() || range() !== "week")} fallback={<a href={p.href({}, "triggers")}>View triggers <ArrowRight /></a>}>
              <a href={href({ project: "", agendaRange: "week", agendaDay: "" })}>See all projects for the next 7 days <ArrowRight /></a>
            </Show>
          }>
            <a href={href({ agendaCollisions: "" })}>Show all starts <ArrowRight /></a>
          </Show>
        </div>
      }>
        <div class="cx-head ag-head" aria-hidden="true">
          <span>Time</span><span>Trigger</span><span>Schedule</span><span>Target pipeline</span>
        </div>
        <For each={visible()}>{slot => <TimeSlot slot={slot} view={p} showOffset={showOffset()} />}</For>
        <Show when={pages() > 1}>
          <div class="ag-pages">
            <span>{(page() - 1) * pageSize + 1}–{Math.min(page() * pageSize, slots().length)} of {count(slots().length, "time")}</span>
            <button type="button" aria-label="Previous times" disabled={page() === 1} onClick={() => go(page() - 1)}><ChevronLeft /></button>
            <button type="button" aria-label="Next times" disabled={page() === pages()} onClick={() => go(page() + 1)}><ChevronRight /></button>
          </div>
        </Show>
      </Show>
    </section>
  </div>
}
