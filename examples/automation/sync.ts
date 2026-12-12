import { pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

export default pipeline("sync", () => log("Synchronizing the build index"))
