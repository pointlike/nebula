import { pipeline } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"

export default pipeline("smoke", () =>
  exec("write", { argv: ["sh", "-c", "echo nebula > result"], outputs: ["result"] }),
)
