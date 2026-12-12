import { dollars } from "../money/index.mjs"

export function cart(prices) {
  const cents = prices.reduce((sum, price) => sum + price, 0)
  return { cents, label: `${prices.length} items: ${dollars(cents)}` }
}
