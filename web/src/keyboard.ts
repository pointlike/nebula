export const modifier = /Mac|iPhone|iPad/.test(navigator.platform) ? "⌘" : "Ctrl"

// Leave keyboard input to editors and to the topmost dialog or popover.
export function ownsKeyboard(e: KeyboardEvent) {
  if (e.target instanceof Element && e.target.closest(
    "input,textarea,select,form,[contenteditable],dialog,[popover],[role=dialog],[role=menu],[role=listbox],[role=combobox],[role=textbox]"
  )) return true
  return !!document.querySelector("dialog[open],[aria-modal=true]:not([hidden]),[role=menu]:not([hidden]),[role=dialog]:not([hidden]),:is(:popover-open)")
}
