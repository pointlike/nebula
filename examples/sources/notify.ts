import { input, pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

export default pipeline("notify", ({ version }) => log(`Published ${version}`), {
  inputs: { version: input.string() },
})
