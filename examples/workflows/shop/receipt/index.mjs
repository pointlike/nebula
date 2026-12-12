import { cart } from "../cart/index.mjs"
import { tax } from "../tax/index.mjs"

export function receipt(prices) {
  const { cents, label } = cart(prices)
  return `${label}\n${tax(cents)}`
}
