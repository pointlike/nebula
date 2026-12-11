import { pipeline, step } from "@nebula/sdk"

const log = step<string>("log")

export default pipeline("sync", () => log("Synchronizing the build index"))
