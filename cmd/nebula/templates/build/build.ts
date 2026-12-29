import { pipeline } from "@nebula/sdk"
import { exec, snapshot } from "@nebula/sdk/build"

export default pipeline("build", async () => {
  const binary = exec("compile", {
    input: snapshot("."),
    argv: ["cc", "hello.c", "-o", "hello"],
    outputs: ["hello"],
  })

  await exec("smoke-test", { input: binary, argv: ["./hello"] })
  return binary
}, { title: "Compile and smoke-test hello.c" })
