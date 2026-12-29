import { child, map, pipeline } from "@nebula/sdk"
import { exec, snapshot, workspace, type Artifact } from "@nebula/sdk/build"

const render = pipeline("render", async (page: Artifact, site: string, platform: string) => {
  const output = await exec("render-page", {
    input: page,
    argv: ["sh", "-ec", `
      read -r title < title
      printf '<html class="%s"><title>%s</title></html>\\n' "$2" "$title" > index.html
      echo "render:$1:$2"
    `, "render", site, platform],
    outputs: ["index.html"],
    cache: {},
  })
  return { site, platform, digest: output.digest }
})

const buildSite = pipeline("build-site", async (source: Artifact, site: string) => {
  // Keep the other site's sources out of both render cache keys.
  const page = await workspace(source, async ws => {
    await ws.exec("prepare", ["sh", "-ec", `
      read -r brand < shared/brand.txt
      read -r name < "$1/title.txt"
      printf '%s | %s\\n' "$name" "$brand" > title
    `, "prepare", site])
    await ws.exec("validate", ["sh", "-ec", 'test -s title; echo "staged:$1"', "validate", site])
    return ws.snapshot(["title"])
  })
  return map(["desktop", "mobile"], { concurrency: 2 }, platform => child(render, page, site, platform))
})

export default pipeline("sites", async () => {
  const source = snapshot(".")
  const pages = await map(["shop", "docs"], { concurrency: 2 }, site => child(buildSite, source, site))
  return pages.flat()
})
