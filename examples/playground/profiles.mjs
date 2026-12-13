// rate multiplies arrivals; speed divides the duration of worker commands.
export const profiles = {
  standard: { rate: 1, speed: 1, builders: 2, testers: 2, media: 1, analytics: 1, deploy: 1 },
  quick:    { rate: 0.8, speed: 10, builders: 1, testers: 0, media: 1, analytics: 0, deploy: 1 },
  busy:     { rate: 4, speed: 3, builders: 4, testers: 5, media: 2, analytics: 2, deploy: 2 },
  chaos:    { rate: 1, speed: 1, builders: 2, testers: 2, media: 1, analytics: 1, deploy: 1 },
}

export const queues = {
  production: { weight: 10, maxConcurrentRuns: 2 },
  ci: { weight: 5, maxConcurrentRuns: 6 },
  media: { weight: 2, maxConcurrentRuns: 4 },
  analytics: { weight: 2, maxConcurrentRuns: 4 },
  background: { weight: 1, maxConcurrentRuns: 2 },
}

export function fleet(name) {
  const p = profiles[name]
  const compact = name === "quick"
  const agents = [{
    name: "local", pool: "general", slots: compact || name === "busy" ? 6 : 3,
    labels: ["shop"], enabled: true,
  }]
  // Pre-enroll spare media workers so scaling never restarts the coordinator.
  function group(prefix, pool, count, slots, labels, spares = 0) {
    for (let i = 1; i <= count + spares; i++) {
      agents.push({ name: `${prefix}-${String(i).padStart(2, "0")}`, pool, slots, labels, enabled: i <= count })
    }
  }
  group("builder", "build", p.builders, compact ? 4 : 2, ["compiler", "node"])
  group("tester", "test", p.testers, 3, ["browser"])
  group("media", "media", p.media, 1, ["encoder"], name === "busy" ? 2 : 1)
  group("analytics", "analytics", p.analytics, 8, ["warehouse"])
  group("deploy", "production", p.deploy, 1, ["release"])
  return agents
}
