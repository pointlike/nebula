import { input, pipeline } from "@nebula/sdk"
import { counter, gauge, histogram, log } from "@nebula/sdk/telemetry"

const checks = counter("bundle.checks", { labels: ["target", "result"], description: "Bundle size checks" })
const size = histogram("bundle.size_kib", { labels: ["target"] })
const headroom = gauge("bundle.headroom_kib", { labels: ["target"] })

export default pipeline("budget", async ({ target, sizeKiB, limitKiB }) => {
  const remaining = limitKiB - sizeKiB
  const result = remaining < 0 ? "over" : "within"
  await checks.inc({ target, result })
  await size.observe(sizeKiB, { target })
  await headroom.set(remaining, { target })

  // Application logs and measurements are public run data.
  const fields = { target, sizeKiB, limitKiB }
  if (remaining < 0) await log.warn("Bundle exceeds budget", fields)
  else await log.info("Bundle fits budget", fields)
  return { target, result, remaining }
}, {
  title: "Check bundle size",
  inputs: {
    target: input.enum(["web", "mobile"], { default: "web" }),
    sizeKiB: input.number({ default: 384, min: 0 }),
    limitKiB: input.number({ default: 512, min: 0 }),
  },
})
