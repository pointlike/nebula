import { createSignal, For, Show } from "solid-js"
import { Check, Monitor, Moon, Rows3, Sun } from "@lucide/solid"
import { AccountSection } from "./admin/AccountSection"
import { key } from "./catalog"
import { runHref, runPhase, RunStart, Status, type Run } from "./model"
import { remember } from "./preferences"
import "./appearance.css"

export default function Appearance(p: { runs: Run[]; now: number }) {
  const settings = document.documentElement.dataset
  const [theme, setTheme] = createSignal(settings.theme)
  function change(key: "theme" | "density", value: string) {
    settings[key] = value
    if (key === "theme") setTheme(value)
    remember(key, value)
  }

  return <div class="catalog scroll">
    <div class="catalog-body appearance">
      <h1 class="sr-only">Appearance</h1>
      <AccountSection title="Theme" icon={Monitor} hint="Choose a color theme for this browser.">
        <div class="appearance-themes" role="group" aria-label="Theme">
          <For each={["light", "dark"]}>{value =>
            <button type="button" class="launch-link" aria-pressed={theme() === value ? "true" : "false"}
              onClick={() => change("theme", value)}>
              {value === "light" ? <><Sun />Light</> : <><Moon />Dark</>}
              <Show when={theme() === value}><Check /></Show>
            </button>
          }</For>
        </div>
      </AccountSection>
      <AccountSection title="List density" icon={Rows3} hint="Adjust row spacing in this browser.">
        <label><input type="checkbox" checked={settings.density === "compact"}
          onChange={e => change("density", e.currentTarget.checked ? "compact" : "comfortable")} />
          Compact lists
        </label>
        <Show when={p.runs.length}>
          <div class="appearance-preview" role="group" aria-label="Recent runs">
            <For each={p.runs.slice(0, 5)}>{run =>
              <a href={runHref(run.id)} title={run.id}>
                <span>{run.project && run.pipeline ? key(run) : run.name || run.id}</span>
                <Status value={runPhase(run)} />
                <RunStart at={run.startedAt} now={p.now} />
              </a>
            }</For>
          </div>
        </Show>
      </AccountSection>
    </div>
  </div>
}
