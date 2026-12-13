import { input, pipeline } from "@nebula/sdk"
import { work } from "../shared/work.ts"
import { bundle, verifyCart, type Cart } from "./build.ts"

export default pipeline("staging", async ({ buildRun }) => {
  const artifact = await bundle()
  await work("deploy-staging", "general", 8, `Stage checkout ${artifact.digest} from ${buildRun}`)
  const cart: Cart = { sku: "headlamp", quantity: 3, expectedCents: 3875 }
  await verifyCart("staging-checkout", artifact, cart, { worker: "test", duration: 12 })
  return { buildRun, artifact }
}, {
  title: "Stage checkout and smoke-test a discounted cart",
  queue: "ci",
  inputs: { buildRun: input.string({ default: "manual" }) },
})
