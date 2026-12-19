import { all, input, pipeline } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"

// nebula run --allow-exec --artifacts ./objects examples/check-targets.ts
export default pipeline("check-targets", async ({ release, targets, notes }) => {
  await all(targets.map(target => exec(`check-${target}`, {
    argv: ["sh", "-ec", 'printf "%s %s (build %s)\\n" "$1" "$2" "$3"', "check", target, release.branch, String(release.build)],
    queueTimeout: "5s",
    timeout: "10s",
    retry: {
      attempts: 3, delay: "500ms", backoff: "exponential", jitter: true,
      when: { exitCodes: [75] },
    },
  })))
  return { release, targets, notes }
}, {
  title: "Check release targets",
  jobs: 2,
  timeout: "1m",
  queueTimeout: "15s",
  inputs: {
    release: input.object({
      branch: input.string({
        label: "Git branch", minLength: 1, maxLength: 80, pattern: "^[a-zA-Z0-9._/-]+$",
        placeholder: "main", example: "release/1.2", default: "main",
      }),
      build: input.integer({ label: "Build number", min: 1, default: 1 }),
    }, { label: "Release", default: {} }),
    targets: input.array(input.enum(["linux", "macos", "windows"]), {
      label: "Targets", minItems: 1, maxItems: 3, default: ["linux", "macos"],
    }),
    notes: input.string({ label: "Release notes", multiline: true, optional: true, placeholder: "What changed?" }),
  },
})
