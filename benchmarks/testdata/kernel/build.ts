import { pipeline } from "@nebula/sdk"
import { snapshot, workspace } from "@nebula/sdk/build"

export default pipeline("kernel", async (pageShifts: number[]) => {
  const tree = snapshot(".")
  const builds = []
  // Give each configuration the full make job budget, as in the native control.
  for (const shift of pageShifts) {
    builds.push(await workspace(tree, async ws => {
      const make = ["make", "-j4", `PAGE_SHIFT=${shift}`, "image"] as const
      await ws.exec("clean", make)
      const clean = await ws.snapshot(["kernel.bin", "built"])
      await ws.exec("edit", ["make", "edit"])
      await ws.exec("incremental", make)
      const incremental = await ws.snapshot(["kernel.bin", "built"])
      return { clean, incremental }
    }))
  }
  return builds
})
