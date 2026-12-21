import { createMemo, For, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { BookOpen, ChevronDown, SquareDashed } from "@lucide/solid"
import type { AccessState, Boundary } from "../AdminAccess"
import { subjectHref } from "../AdminUI"
import { key, type Catalog } from "../catalog"
import { DataTable } from "../InsightUI"
import { AdminPage } from "./Layout"
import { boundaryPreview, roles } from "./permissions"
import { boundaryHref, permissionsHref, permissionViews, type PermissionView } from "./routes"
import "./permissions.css"

export function scopes(catalog?: Catalog) {
  return [...new Set(catalog?.pipelines.flatMap(pipe => [pipe.project, key(pipe)]))]
}

export function summary(values?: string[], empty = "Any") {
  return values?.length ? values.slice(0, 3).join(", ") + (values.length > 3 ? ` +${values.length - 3}` : "") : empty
}

const tabs = [
  ...permissionViews,
  { id: "boundaries", name: "Execution boundaries", icon: SquareDashed },
] as const

export function PermissionPage(p: {
  view: PermissionView; scope?: string; children: JSX.Element; actions?: JSX.Element; inspector?: JSX.Element
}) {
  return <AdminPage title={p.view === "boundaries" ? "Execution boundaries" : "Permissions"} actions={p.actions} inspector={p.inspector}
    tabs={<nav class="subnav" aria-label="Permissions">
      <For each={tabs}>{tab =>
        <a aria-current={p.view === tab.id ? "page" : undefined} href={permissionsHref(tab.id, "",
          tab.id === "matrix" || tab.id === "explorer" && p.scope?.includes("/") ? p.scope : "")}>
          <tab.icon aria-hidden="true" />{tab.name}
        </a>
      }</For>
    </nav>}>
    {p.children}
  </AdminPage>
}

export function Subject(p: { name: string }) {
  return <Show when={!p.name.startsWith("system:")} fallback={p.name}>
    <a class="link" href={subjectHref(p.name)}>{p.name}</a>
  </Show>
}

export function SubjectFilter(p: { value: string; change: (value: string) => void; automation?: boolean }) {
  return <select aria-label="Subject type" value={p.value} onChange={e => p.change(e.currentTarget.value)}>
    <option value="">All subjects</option>
    <option value="user:">Users</option>
    <option value="service:">Service accounts</option>
    <option value="team:">Teams</option>
    <Show when={p.automation}><option value="system:automation">Automation</option></Show>
  </select>
}

export function RoleGuide() {
  return <details class="ap-guide">
    <summary><BookOpen />Role & scope reference<ChevronDown /></summary>
    <p>Direct and team grants add up. A grant on <code>*</code> covers all projects; a project grant covers all its pipelines.
      A narrower grant never takes access away.</p>
    <DataTable label="Role reference" columns={["Role", "Scope", "Access"]} rows={roles}>{row => <>
      <td><code>{row.role}</code></td>
      <td data-label="Scope"><code>{row.scope}</code></td>
      <td data-label="Access">{row.description}</td>
    </>}</DataTable>
    <p>Logs, previews, artifacts, signals and publishing each need a separate role, even for maintainers.
      Only admins can change settings or publish on service-bound pipelines. Other publishers retain source access.</p>
    <p>The execution account needs <code>use</code> on eligible agents and any requested secrets or resources.
      Resource access includes nested credentials. Execution boundaries apply even to admins.</p>
  </details>
}

export function Limits(p: { scope: string; project?: Boundary; pipeline?: Boundary; state?: AccessState }) {
  const preview = createMemo(() => p.state && boundaryPreview(p.project, p.pipeline, p.state.agents || []))
  function List(q: { rule?: Boundary }) {
    return <span>Pools: {summary(q.rule?.pools)}<br />Agents: {summary(q.rule?.agents)}</span>
  }
  return <dl class="ap-check ap-limits">
    <div><dt>Project</dt><dd>
      <a class="link" href={boundaryHref(p.scope.split("/")[0])}>{p.scope.split("/")[0]}</a>
      <List rule={p.project} />
    </dd></div>
    <Show when={p.scope.includes("/")}>
      <div><dt>Pipeline</dt><dd>{p.scope.split("/")[1]}<List rule={p.pipeline} /></dd></div>
    </Show>
    <Show when={preview()}>{result =>
      <div><dt>Combined limits</dt>
        <dd aria-live="polite" class={!result().count ? "access-danger" : ""}>
          {result().count} matching {result().count === 1 ? "agent" : "agents"}
          <span>{result().conflict ? "Lists do not overlap" : "Before execution grants and capacity"}</span>
        </dd>
      </div>
    }</Show>
  </dl>
}
