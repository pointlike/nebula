import { input, pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

export default pipeline("build", async ({ message }) => {
  await log(message)
  return { message }
}, {
  title: "Log a reminder",
  inputs: { message: input.string({ default: "Time to stretch!" }) },
})
