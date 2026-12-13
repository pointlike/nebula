import { pipeline } from "@nebula/sdk"
import { exec, type Artifact } from "@nebula/sdk/build"
import { pool, seconds, work } from "../shared/work.ts"

// A tiny checkout executable shared by CI, staging and production. All prices
// are in cents. Apply the volume discount before testing for free shipping.
const checkout = `case "$1" in
  headlamp) unit=1250 ;;
  stove) unit=2500 ;;
  *) exit 1 ;;
esac
total=$((unit * $2))
if [ "$2" -ge 3 ]; then total=$((total - total / 10)); fi
if [ "$total" -lt 5000 ]; then total=$((total + 500)); fi
printf '%s\\n' "$total"
`

// The script is part of the cache key. Rebuilding on a cold agent produces
// the same tree as a cache hit, without a mutable "latest" tag.
export function bundle(target: "build" | "production" = "build") {
  return exec("bundle-checkout", {
    requires: { pool: pool(target) },
    argv: ["sh", "-ec", `
      printf '%s' "$1" > checkout.sh
      cksum checkout.sh > CHECKSUM
      cat CHECKSUM
    `, "bundle", checkout],
    outputs: ["checkout.sh", "CHECKSUM"],
    cache: { tools: ["cksum", "cat"] },
  })
}

export type Cart = { sku: "headlamp" | "stove", quantity: number, expectedCents: number }
type Check = { worker: "build" | "test" | "production", duration: number, fail?: boolean }

export function verifyCart(name: string, input: Artifact, cart: Cart, check: Check) {
  return exec(name, {
    input,
    requires: { pool: pool(check.worker) },
    env: {
      SKU: cart.sku, QUANTITY: String(cart.quantity), EXPECTED: String(cart.expectedCents),
      OVERCHARGE: check.fail ? "1" : "0",
    },
    argv: ["sh", "-ec", `
      test "$(cksum checkout.sh)" = "$(cat CHECKSUM)"
      sleep "$1"
      actual=$(sh checkout.sh "$SKU" "$QUANTITY")
      actual=$((actual + OVERCHARGE))
      echo "$QUANTITY x $SKU: expected $EXPECTED cents, charged $actual cents"
      test "$actual" -eq "$EXPECTED"
    `, name, seconds(check.duration)],
  })
}

export default pipeline("build", async () => {
  await work("compile-storefront", "build", 40, "Preparing catalog prices and checkout rules")
  const artifact = await bundle()
  const cart: Cart = { sku: "headlamp", quantity: 1, expectedCents: 1750 }
  await verifyCart("smoke-test-package", artifact, cart, { worker: "build", duration: 25 })
  return { artifact }
}, {
  title: "Build and verify the checkout package",
  queue: "ci",
  inputs: {},
})
