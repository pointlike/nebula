import type { JSX } from "@solidjs/web"
import { onSettled } from "solid-js"
import type { Users } from "@lucide/solid"
import { Inspector } from "../cluster/Inspector"
import { ownsKeyboard } from "../keyboard"
import { HeaderActions } from "../PageHeader"
import "../insights.css"
import "../access.css"
import "../inspector.css"
import "../cluster.css"
import "./layout.css"

type Heading = { title: string; children: JSX.Element }

export function AdminPage(p: Heading & { actions?: JSX.Element; tabs?: JSX.Element; inspector?: JSX.Element }) {
  return <div class="ad-workspace cx-main">
    <HeaderActions>{p.actions}</HeaderActions>
    <div class="catalog scroll">
      <div class="catalog-body insights access ad-page">
        <h1 class="sr-only">{p.title}</h1>
        {p.tabs}
        {p.children}
      </div>
    </div>
    {p.inspector}
  </div>
}

export function AdminInspector(p: Heading & { icon: typeof Users; open: string; close: () => void }) {
  onSettled(() => {
    const escape = (e: KeyboardEvent) => {
      if (e.key === "Escape" && p.open && !e.defaultPrevented && !ownsKeyboard(e)) p.close()
    }
    window.addEventListener("keydown", escape)
    return () => window.removeEventListener("keydown", escape)
  })
  return <Inspector open={p.open} title={p.title} close={p.close} icon={p.icon} widthKey="nebula.adminInspectorWidth">
    <div class="catalog insights access ad-inspector">{p.children}</div>
  </Inspector>
}
