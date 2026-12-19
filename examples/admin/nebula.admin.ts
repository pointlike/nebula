import { defineAdmin, pool, queue } from "@nebula/sdk/admin"

const checks = queue("checks", { weight: 3, maxConcurrentRuns: 4 })
const releases = queue("releases", { weight: 5, maxConcurrentRuns: 2 })
const builders = pool("builders", { description: "Linux build workers" })

// The catalog example can still run on the coordinator's general pool.
// Registering a pool neither creates a machine nor grants access to it.
export default defineAdmin({
  queues: [checks, releases],
  pools: [builders],
  projects: {
    catalog: {
      defaultQueue: releases,
      allowedQueues: [checks, releases],
      allowedPools: ["general", builders],
      limits: { maxParallelism: 4, maxTimeout: "2m" },
    },
  },
})
