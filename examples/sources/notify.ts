import { input, pipeline, step } from "@nebula/sdk"

const log = step<string>("log")

export default pipeline("notify", ({ version }) => log(`Published ${version}`), {
  inputs: { version: input.string() },
})
