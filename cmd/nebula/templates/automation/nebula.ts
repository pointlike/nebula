import { interval, project, schedule } from "@nebula/sdk/project"
import build from "./build.ts"

export default project({
  name: "__PROJECT__",
  pipelines: { build },
  triggers: {
    hourly: interval("1h", build),
    weekdays: schedule("0 9 * * 1-5", build, {
      timezone: "UTC",
      input: { message: "Review the build queue" },
    }),
  },
})
