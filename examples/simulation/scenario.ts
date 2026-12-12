import { scenario } from "@nebula/sdk/simulation"

// Double the arrival rate and add a second worker. How much work piles up
// when the cache goes offline and the release pipeline starts rebuilding?
// In this directory: nebula simulate scenario.ts --workload workload.json --flow pipeline.ts --fixtures fixtures.json
export default scenario({
  name: "Release cache outage",
  duration: "2m",
  seed: 42,
  workload: { release: { frequency: 2 } },
  fleet: { linux: { replicas: 2 } },
  faults: [{ at: "20s", type: "failure", step: "cache", duration: "25s", probability: 1 }],
  expectations: { p95Duration: "<1m", indeterminateRuns: 0 },
})
