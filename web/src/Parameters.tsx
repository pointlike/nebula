import { createSignal, For, Show, untrack } from "solid-js"
import { Plus, Trash2 } from "@lucide/solid"
import type { Field } from "./catalog"
import { enumValue, initialValue, inputName, quantity, required } from "./pipelineInput"
import "./parameters.css"

function Hint(p: { field: Field }) {
  const field = p.field
  const example = field.example
  const hints = [field.description]
  if (field.type === "string") {
    const { minLength: min, maxLength: max } = field
    if (min && max !== undefined) hints.push(min === max ? quantity(min, "character") : `${min}–${max} characters`)
    else if (min) hints.push(`At least ${quantity(min, "character")}`)
    else if (max !== undefined) hints.push(`Up to ${quantity(max, "character")}`)
  }
  const help = hints.filter(Boolean).join(" · ")
  return <Show when={help || example !== undefined}>
    <span class="hint">{help}
      <Show when={example !== undefined}>
        {help && " · "}Example: <code>{typeof example === "string" && example ? example : JSON.stringify(example)}</code>
      </Show>
    </span>
  </Show>
}

function Items(p: { name: string; label: string; field: Extract<Field, { type: "array" }>; value: unknown }) {
  const field = p.field
  const initial = Array.isArray(p.value) ? p.value : field.minItems ? [field.items.default] : []
  // Give even identical primitive values distinct identities. Removing a
  // row renumbers the remaining controls without resetting their edits.
  const [rows, update] = createSignal(initial.map(value => ({ value })))
  const min = field.minItems ?? 0
  const max = field.maxItems
  function edit(button: HTMLButtonElement, next: { value: unknown }[]) {
    update(next)
    button.dispatchEvent(new Event("input", { bubbles: true }))
  }
  return <div class="parameter-items">
    <input type="hidden" name={p.name} value={rows().length} />
    <For each={rows()}>{(row, index) =>
      <div class="parameter-row">
        <Parameter name={`${p.name}/${index()}`} label={`${field.items.label || "Item"} ${index() + 1}`}
          field={field.items} value={row.value} item />
        <button type="button" class="icon" title={`Remove ${p.label} item ${index() + 1}`} disabled={rows().length <= min}
          onClick={e => edit(e.currentTarget, rows().filter(r => r !== row))}><Trash2 /></button>
      </div>
    }</For>
    <div class="parameter-add">
      <button type="button" name={"add:" + p.name} aria-label={`Add item to ${p.label}`} disabled={max !== undefined && rows().length >= max}
        onClick={e => edit(e.currentTarget, [...rows(), { value: field.items.default }])}><Plus />Add item</button>
      <span class="hint">
        {rows().length || !field.placeholder ? quantity(rows().length, "item") : field.placeholder}
        {min > 0 && ` · Min ${min}`}{max !== undefined && ` · Max ${max}`}
      </span>
    </div>
  </div>
}

function ObjectFields(p: { name: string; fields: Record<string, Field>; value: unknown }) {
  return <For each={Object.entries(p.fields)} fallback={<p>No parameters required.</p>}>{([key, field]) =>
    <Parameter name={inputName(p.name, key)} label={field.label || key} field={field} value={initialValue(p.value, key, field)} />
  }</For>
}

function Parameter(p: { name: string; label: string; field: Field; value: unknown; item?: boolean }) {
  // Both forms key this subtree by revision. Only the name and label of
  // an existing row can change (when an earlier array item is removed).
  const field = untrack(() => p.field)
  const value = untrack(() => p.value)
  const optional = !p.item && field.optional
  const title = <span>{p.label} <Show when={optional}><small>Optional</small></Show></span>

  if (field.type === "object" || field.type === "array") {
    const [enabled, enable] = createSignal(!optional || value !== undefined)
    return <fieldset class="parameter-group" disabled={!enabled()}>
      <legend>{optional ? <label>
        <input type="checkbox" name={"include:" + p.name} checked={enabled()} onChange={e => enable(e.currentTarget.checked)} />
        {title}
      </label> : title}</legend>
      <Hint field={field} />
      <div hidden={!enabled()} class="parameter-children">
        {field.type === "array"
          ? <Items name={p.name} label={p.label} field={field} value={value} />
          : <ObjectFields name={p.name} fields={field.fields} value={value} />}
      </div>
    </fieldset>
  }

  const needed = required(field, p.item, value)
  const text = String(value ?? "")
  function control() {
    if (field.type === "boolean") {
      if (!optional || field.default !== undefined) return <input type="checkbox" name={p.name} defaultChecked={value === true} />
      return <select name={p.name}>
        <option value="">{field.placeholder || "Unset"}</option>
        <option value="true" defaultSelected={value === true}>True</option>
        <option value="false" defaultSelected={value === false}>False</option>
      </select>
    }
    if (field.type === "enum") return <select name={p.name} required={needed}>
      <option value="">{field.placeholder || "Choose a value"}</option>
      <For each={field.values}>{v => <option value={enumValue(v)} defaultSelected={v === value}>{v || "(empty string)"}</option>}</For>
    </select>
    if (field.type === "number" || field.type === "integer") return <input type="number" step={field.type === "integer" ? "1" : "any"}
      min={field.min} max={field.max} name={p.name} placeholder={field.placeholder} defaultValue={text} required={needed} />
    if (field.type === "string" && (field.multiline || /[\r\n]/.test(text))) {
      return <textarea name={p.name} rows="3" placeholder={field.placeholder} required={needed} value={text} />
    }
    return <input type="text" name={p.name} placeholder={field.placeholder} defaultValue={text} required={needed} />
  }

  return <label>{title}{control()}<Hint field={field} /></label>
}

export function Parameters(p: { fields?: Record<string, Field>; input?: unknown }) {
  return <Show when={p.fields} fallback={<label>JSON input
    <textarea name="json" rows="6" spellcheck={false} required value={JSON.stringify(p.input ?? null, null, 2)} />
  </label>}>{fields => <ObjectFields name="" fields={fields()} value={p.input} />}</Show>
}
