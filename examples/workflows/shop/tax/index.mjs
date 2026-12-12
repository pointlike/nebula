import { dollars } from "../money/index.mjs"

export function tax(cents) {
  return `Tax: ${dollars(Math.round(cents * 0.08))}`
}
