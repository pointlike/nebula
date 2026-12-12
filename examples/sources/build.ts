import { input, pipeline } from "@nebula/sdk"
import { sha256 } from "@nebula/sdk/steps"

export default pipeline("build", ({ revision }) => sha256(revision), {
  inputs: { revision: input.string() },
})
