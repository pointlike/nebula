import { input, pipeline, step } from "@nebula/sdk"

const digest = step<string, string>("sha256")

export default pipeline("build", async ({ revision }) => ({
  revision,
  label: (await digest(revision)).slice(0, 12),
}), {
  title: "Generate a build label",
  inputs: { revision: input.string() },
})
