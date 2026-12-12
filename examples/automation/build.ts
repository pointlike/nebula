import { input, pipeline } from "@nebula/sdk"
import { sha256 } from "@nebula/sdk/steps"

export default pipeline("build", async ({ revision }) => ({
  revision,
  label: (await sha256(revision)).slice(0, 12),
}), {
  title: "Generate a build label",
  inputs: { revision: input.string() },
})
