import { pipeline } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"
import { progress } from "@nebula/sdk/telemetry"

// nebula run --progress --allow-exec --artifacts ./objects examples/progress.ts
export default pipeline("export", async () => {
  const batches = ["east", "west"]
  const artifacts = []
  for (const batch of batches) {
    progress({ completed: artifacts.length, total: batches.length, unit: "batches" })
    artifacts.push(await exec(`export-${batch}`, {
      progress: true,
      argv: ["sh", "-ec", `
        for i in 1 2 3; do
          sleep 1
          printf '%s,%s\\n' "$1" "$i" >> rows.csv
          if [ -n "$NEBULA_PROGRESS_FD" ]; then
            printf '%s 3 rows\\n' "$i" >&"$NEBULA_PROGRESS_FD"
          fi
        done
      `, "export", batch],
      outputs: ["rows.csv"],
    }))
  }
  return artifacts
})
