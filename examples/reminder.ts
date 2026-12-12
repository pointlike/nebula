import { pipeline, sleep, step } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

const digest = step<(message: string) => string>("sha256", {
  retry: { attempts: 3, delay: "500ms", backoff: "exponential", maxDelay: "2s" },
})

// A named run releases the VM during the wait. `nebula serve --db runs.db`
// delivers the reminder even if the process that started it has exited.
export default pipeline("reminder", async (message: string | null) => {
  const text = message ?? "Time for a break"
  const id = await digest(text)
  await sleep("5s")
  await log(`${id.slice(0, 8)}: ${text}`)
  return id
})
