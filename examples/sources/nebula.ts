import { project, source } from "@nebula/sdk/project"
import build from "./build.ts"
import notify from "./notify.ts"
import { forge } from "./forge.ts"

const releases = source({
  secretEnv: "RELEASE_KEY",
  events: {
    "release.published"(data) {
      if (!data || typeof data !== "object" || !("version" in data) || typeof data.version !== "string" || !data.version) {
        throw new TypeError("Expected a release version")
      }
      return { version: data.version }
    },
  },
})
const repo = forge({ secretEnv: "FORGE_KEY" })

export default project({
  name: "sources",
  pipelines: { build, notify },
  sources: { releases, repo },
  triggers: {
    announce: releases.on("release.published", notify),
    stable: releases.on("release.published", build, {
      when: release => !release.version.includes("-"),
      input: release => ({ revision: `v${release.version}` }),
    }),
    push: repo.on("push", build, {
      when: push => push.repository === "org/repo",
      input: push => ({ revision: push.revision }),
    }),
  },
})
