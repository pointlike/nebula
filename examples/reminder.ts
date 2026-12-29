import { pipeline, sleep } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

// A named run releases the VM during the wait. `nebula serve --db runs.db`
// delivers the reminder even if the process that started it has exited.
export default pipeline("reminder", async (message: string | null) => {
  const text = message ?? "Time for a break"
  await sleep("5s")
  await log(text)
  return text
})
