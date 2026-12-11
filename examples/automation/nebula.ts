import { git, interval, onCompletion, onSuccess, project, schedule, webhook } from "@nebula/sdk/project"
import build from "./build.ts"
import notify from "./notify.ts"
import synchronize from "./sync.ts"

// Use one directly imported default export per pipeline. Helpers can use
// named imports, but inline pipelines and named-only entries have no file
// that can be launched independently. Only static relative imports are read.
export default project({
  name: "automation",
  pipelines: { build, synchronize, notify },
  triggers: {
    nightly: schedule("0 2 * * *", build, { timezone: "UTC", missed: "latest", input: { revision: "main" } }),
    sync: interval("15m", synchronize),
    publish: webhook(build, {
      authentication: "hmac", secretEnv: "RELEASE_KEY",
      when: e => e.body.action === "publish",
      input: e => ({ revision: e.body.revision }),
    }),
    main: git.push(build, {
      provider: "github", secretEnv: "GH_KEY", repository: "org/repo", branches: ["main"],
      input: e => ({ revision: e.commit.sha }),
    }),
    release: git.tag(build, {
      provider: "github", secretEnv: "GH_KEY", repository: "org/repo", tags: ["v*"],
      input: e => ({ revision: e.tag }),
    }),
    review: git.pullRequest(build, {
      provider: "gitlab", secretEnv: "GL_KEY", repository: "org/repo", branches: ["main"],
      input: e => ({ revision: e.head.sha }),
    }),
    index: onSuccess(build, synchronize),
    report: onCompletion(build, notify, { input: e => ({ run: e.run.id, status: e.run.status }) }),
  },
})
