import { input, pipeline, step } from "@nebula/sdk"

const digest = step<string, string>("sha256")

export default pipeline("build", ({ revision }) => digest(revision), {
  inputs: { revision: input.string() },
})
