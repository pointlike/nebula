import type { JSX } from "@solidjs/web"
import type { LucideIcon } from "@lucide/solid"
import "./accountSection.css"

export function AccountSection(p: {
  title: string; icon: LucideIcon; hint: JSX.Element; children: JSX.Element
}) {
  return <section class="ac-section">
    <div>
      <h2><p.icon aria-hidden="true" />{p.title}</h2>
      <div class="ac-hint">{p.hint}</div>
    </div>
    <div class="ac-body">{p.children}</div>
  </section>
}
