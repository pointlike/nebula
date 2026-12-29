import { input, pipeline } from "@nebula/sdk"

export default pipeline("build", ({ revision }) => ({
  revision,
  label: `build-${revision.slice(0, 12)}`,
}), {
  title: "Generate a build label",
  inputs: { revision: input.string() },
})
