import { step, type Step } from "../../sdk/index.ts"

/** Write one message to the run log. Await the task to actually emit it. */
export const log: Step<[message: string], void> = step<string>("log")
