import { For, Show } from "solid-js"
import type { JSX } from "@solidjs/web"
import { ChevronDown, Folder } from "@lucide/solid"
import { HeaderActions, HeaderProject } from "./PageHeader"
import "./listPage.css"

type Scope = {
  project?: string
  projects: string[]
  onProject: (name: string) => void
}

export function ProjectFilter(p: Scope) {
  return <label>
    <Folder /><span>{p.project || "All projects"}</span><ChevronDown />
    <select aria-label="Project" value={p.project || ""} onChange={e => p.onProject(e.currentTarget.value)}>
      <option value="">All projects</option>
      <Show when={p.project && !p.projects.includes(p.project)}><option>{p.project}</option></Show>
      <For each={p.projects}>{name => <option value={name}>{name}</option>}</For>
    </select>
  </label>
}

export function ListHeading(p: Scope & {
  title: string
  headingRef?: (el: HTMLHeadingElement) => void
  children?: JSX.Element
}) {
  return <>
    <h1 class="sr-only" tabindex="-1" ref={el => p.headingRef?.(el)}>{p.title}</h1>
    <Show when={p.project || p.projects.length}>
      <HeaderProject>
        <ProjectFilter project={p.project} projects={p.projects} onProject={p.onProject} />
      </HeaderProject>
    </Show>
    <HeaderActions>{p.children}</HeaderActions>
  </>
}
