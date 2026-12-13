import { interval, onSuccess, project } from "@nebula/sdk/project"
import uploads from "./media/uploads.ts"
import thumbnails from "./media/thumbnails.ts"
import transcode from "./media/transcode.ts"
import publish from "./media/publish.ts"
import { cadence, profile } from "./shared/work.ts"

export default project({
  name: "media",
  pipelines: { uploads, thumbnails, transcode, publish },
  triggers: {
    uploads: interval(cadence(15), uploads),
    thumbnails: interval(cadence(30), thumbnails),
    // A single encoder takes longer than the interval. A second one can drain the backlog.
    transcode: interval(profile.name === "quick" ? "12s" : cadence(120), transcode),
    publish: onSuccess(transcode, publish, { input: event => ({ sourceRun: event.run.id }) }),
  },
})
