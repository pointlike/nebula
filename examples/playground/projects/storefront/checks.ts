import { all, input, mapSettled, pipeline } from "@nebula/sdk"
import { exec, snapshot } from "@nebula/sdk/build"
import { log } from "@nebula/sdk/telemetry"
import { produce } from "../shared/work.ts"
import { bundle, verifyCart, type Cart } from "./build.ts"

const cases = [
  { name: "standard-shipping", sku: "headlamp", quantity: 1, expectedCents: 1750 },
  { name: "free-shipping", sku: "stove", quantity: 2, expectedCents: 5000 },
  { name: "volume-discount", sku: "stove", quantity: 3, expectedCents: 6750 },
  { name: "shipping-after-discount", sku: "headlamp", quantity: 4, expectedCents: 5000 },
] satisfies (Cart & { name: string })[]

export default pipeline("checks", async ({ revision, failShard }) => {
  if (!Number.isInteger(failShard)) throw Error("Expected a whole shard number")
  // Branches run the smoke matrix. Always include a requested fault.
  const matrix = revision === "main" ? cases : cases.slice(0, Math.max(3, failShard))
  // Validate the catalog while another worker builds the checkout package.
  const catalog = exec("lint-catalog", {
    input: snapshot("."),
    requires: { pool: "build" },
    argv: ["sh", "-ec", `grep -q Headlamp shop.json; grep -q 'Camp stove' shop.json; cksum shop.json`],
  })
  const [artifact] = await all([bundle(), catalog])
  const results = await mapSettled(matrix, { concurrency: 2 }, (cart, i) =>
    verifyCart(`shard-${i + 1}-${cart.name}`, artifact, cart, {
      worker: "test", duration: 8, fail: failShard === i + 1,
    }))

  // Publish every result before failing CI, even when a shard exits nonzero.
  const tests = results.map((result, i) => ({
    shard: i + 1, ...matrix[i], status: result.status,
    error: result.status === "failed" ? String(result.error) : undefined,
  }))
  const failed = tests.filter(test => test.status === "failed")
  const report = await produce("test-report", "general", 3, "test-report.json",
    JSON.stringify({ revision, digest: artifact.digest, tests }, null, 2))
  await log.info("Checkout report published", { tests: tests.length, failed: failed.length, digest: report.digest })
  if (failed.length) throw Error(`Failed: ${failed.map(test => test.name).join(", ")}. Report: ${report.digest}`)
  return { revision, passed: tests.length, report }
}, {
  title: "Check cart totals across pricing rules",
  queue: "ci",
  inputs: {
    revision: input.string({ default: "main" }),
    failShard: input.number({
      default: 0, min: 0, max: cases.length, description: "Inject a one-cent overcharge on this shard (0 disables)",
    }),
  },
})
