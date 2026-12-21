import { createMemo, createSignal, For, Show } from "solid-js"
import { ArrowRight, Boxes, ChevronRight, Folder, ListOrdered, ShieldCheck } from "@lucide/solid"
import { AdminTable, fields, Suggestions } from "../AdminUI"
import type { Catalog } from "../catalog"
import { label } from "../model"
import { AccountSection } from "./AccountSection"
import { settingsHref } from "./routes"
import { activeNames, projectID, projectPolicy, type AdminState } from "./settings"

export function Projects(p: { state: AdminState; catalog?: Catalog; project: string }) {
  const { config, owners } = p.state
  const [name, setName] = createSignal(p.project)
  const projects = createMemo(() => {
    const names = new Set(Object.keys(config.projects || {}))
    for (const pipe of p.catalog?.pipelines || []) names.add(pipe.project)
    return [...names].sort()
  })
  const policy = (id: string) => projectPolicy(config, id)
  const owner = (id: string) => owners?.[`projects/${id}`]
  const source = (id: string) => owner(id) ? `Managed by ${owner(id)}` : policy(id) ? "Manual" : "Inherited"
  return <AccountSection title="Project defaults" icon={Folder} hint={<>
    Projects inherit <a class="link" href={settingsHref("execution")}>coordinator settings</a> unless a policy overrides them.
    Choose a project to set limits and restrict its queues and worker pools.
  </>}>
    <form class="op-project" onSubmit={e => {
      const project = fields(e).project
      if (projectID.test(project)) location.hash = settingsHref("projects", project)
    }}>
      <label>Project name
        <input name="project" placeholder="deploy" value={name()} list="op-projects" autocomplete="off" spellcheck={false}
          required pattern={projectID.source} title="Use 1–100 letters, digits, dots, underscores or hyphens, starting with a letter or digit."
          onInput={e => setName(e.currentTarget.value)} />
        <Suggestions id="op-projects" options={projects()} query={name()} />
      </label>
      <button class="launch-link" type="submit">Open policy <ArrowRight /></button>
      <p class="hint">Enter a name to set policy even before the project’s first pipeline is published.</p>
    </form>
    <div class="ad-list ac-table">
      <AdminTable label="Projects" rows={projects()} columns={["Project · policy", "Queue · priority", "Restrictions"]}
        empty="No project policies or published projects." searchText={id => `${id} ${source(id)}`}>{id => {
        const policy = projectPolicy(config, id)
        const restricted = [policy?.allowedQueues?.length && "Queues", policy?.allowedPools?.length && "Pools",
          policy?.limits?.maxParallelism && "Parallelism", policy?.limits?.maxTimeout && "Timeout"].filter(Boolean)
        return <>
          <td><a class="ad-open" href={settingsHref("projects", id)}>{id}<ChevronRight /></a>
            <div class="hint">{source(id)}</div></td>
          <td data-label="Queue · priority">
            <div>{policy?.defaultQueue || <span class="hint">{config.settings?.defaultQueue || "default"} · inherited</span>}</div>
            {policy?.defaultPriority ? label(policy.defaultPriority)
              : <span class="hint">{label(config.settings?.defaultPriority || "normal")} · inherited</span>}
          </td>
          <td data-label="Restrictions">{restricted.join(", ") || "None"}</td>
        </>
      }}</AdminTable>
    </div>
  </AccountSection>
}

// Keep the full selection across searches, including references that are
// no longer available. A filtered or archived item must not silently vanish.
function AllowList(p: { label: string; name: string; options: string[]; selected?: string[]; inheritedQueue?: string }) {
  const [selected, select] = createSignal(new Set(p.selected))
  const [search, find] = createSignal("")
  const names = [...new Set([...(p.selected || []), ...p.options])]
  const active = new Set(p.options)
  const visible = createMemo(() => {
    const term = search().trim().toLowerCase()
    if (!term) return names
    const matches = names.filter(name => name.toLowerCase().includes(term))
    return matches.sort((a, b) => Number(b === search().trim()) - Number(a === search().trim()))
  })
  function toggle(name: string, checked: boolean) {
    const next = new Set(selected())
    if (checked) next.add(name)
    else next.delete(name)
    select(next)
  }
  return <fieldset class="op-list">
    <legend>{p.label}</legend>
    <input type="hidden" name={p.name} value={[...selected()].join(",")} />
    <Show when={names.length > 10}>
      <input type="search" aria-label={`Search ${p.label.toLowerCase()}`} placeholder="Search…" value={search()}
        onKeyDown={e => { if (e.key === "Enter") e.preventDefault() }}
        onInput={e => find(e.currentTarget.value)} />
    </Show>
    <div class="op-checks">
      <For each={visible().slice(0, 10)} fallback={<span class="hint">{names.length ? "No matches" : "None available"}</span>}>{name =>
        <label><input type="checkbox" checked={selected().has(name)}
          onChange={e => toggle(name, e.currentTarget.checked)} />
          {name}{!active.has(name) && " · unavailable"}
        </label>
      }</For>
    </div>
    <Show when={visible().length > 10}><p class="hint">Showing 10 of {visible().length}. Search to narrow the list.</p></Show>
    <p class="hint">{selected().size ? `Only ${[...selected()].join(", ")}` : "No project restriction"}</p>
    <Show when={p.inheritedQueue && selected().size && !selected().has(p.inheritedQueue)}>
      <p class="access-danger">The inherited queue ({p.inheritedQueue}) is excluded. Runs need an allowed queue override to launch.</p>
    </Show>
  </fieldset>
}

export function Restrictions(p: { state: AdminState; project: string; queue: string }) {
  const { config } = p.state
  const policy = projectPolicy(config, p.project)
  return <AccountSection title="Execution restrictions" icon={ShieldCheck} hint={<>
    An empty list adds no restriction. Queue rules apply at launch. Pool restrictions apply to new placements, including steps in active runs.
    Grants and execution boundaries still apply.
  </>}>
    <div class="op-grid">
      <AllowList label="Allowed queues" name="allowedQueues" options={activeNames(config.queues)} selected={policy?.allowedQueues}
        inheritedQueue={p.queue ? undefined : config.settings?.defaultQueue || "default"} />
      <AllowList label="Allowed worker pools" name="allowedPools" options={activeNames(config.pools)} selected={policy?.allowedPools} />
    </div>
    <div class="ac-links">
      <a class="link" href="#@cluster/queues"><ListOrdered />Queues</a>
      <a class="link" href="#@pools"><Boxes />Worker pools</a>
    </div>
  </AccountSection>
}
