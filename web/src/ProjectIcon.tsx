import { createMemo, Show } from "solid-js"
import { ChartNoAxesCombined, Clapperboard, Server, Store, Workflow } from "@lucide/solid"

// Keep project marks consistent across the sidebar and catalog, even when filtered.
const colors = [
  "var(--project-violet)", "var(--project-sky)", "var(--project-pink)",
  "var(--project-teal)", "var(--project-orange)", "var(--project-blue)",
]
export function projectColor(project: string) {
  return colors[[...project].reduce((n, c) => (n * 31 + c.charCodeAt(0)) % colors.length, 0)]
}

// Project names are free-form. Match whole words so "restore" isn't a store.
function appearance(project: string) {
  const words = project.toLowerCase().replace(/[-_]/g, " ")
  if (/\b(media|video|film)\b/.test(words)) return { icon: Clapperboard, color: 0 }
  if (/\b(shop|store|storefront|commerce)\b/.test(words)) return { icon: Store, color: 1 }
  if (/\b(analytics|metrics|reports)\b/.test(words)) return { icon: ChartNoAxesCombined, color: 2 }
  if (/\b(ops|operations|infra|infrastructure)\b/.test(words)) return { icon: Server, color: 3 }
  const color = [...project].reduce((n, c) => (n * 31 + c.charCodeAt(0)) % 5, 0)
  return { icon: Workflow, color }
}

export function ProjectIcon(p: { project?: string }) {
  const mark = createMemo(() => appearance(p.project || ""))
  return <span class="project-icon" data-color={mark().color} aria-hidden="true">
    <Show when={mark().icon} keyed>{Icon => <Icon />}</Show>
  </span>
}
