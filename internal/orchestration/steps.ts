import { step, type Step } from "../../sdk/index.ts"

/** Lowercase hex SHA-256 of the UTF-8 bytes of `text`. */
export const sha256: Step<[text: string], string> = step<string, string>("sha256")

/** Count lines, including a final line without a trailing newline. Empty text has zero lines. */
export const lineCount: Step<[text: string], number> = step<string, number>("lineCount")

/** Write one message to the run log. Await the task to actually emit it. */
export const log: Step<[message: string], void> = step<string>("log")

/** Read the UTF-8 file granted by the operator with `--file` (up to 1 MiB). */
export const readText: Step<[], string> = step<void, string>("readText")
