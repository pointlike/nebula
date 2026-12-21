import assert from "node:assert/strict"
import test from "node:test"
import { currentDestination, destinationAccess, filterRuns, pipelineKey, projectHref, runFilters, runsHref, workspaceRoute } from "../src/navRoutes.ts"

test("the header and pipeline workspace resolve the same detail, without treating filters as paths", () => {
  for (const suffix of ["", "?view=details", "/insights?project=other", "/run?from=run-1"]) {
    assert.equal(pipelineKey("@pipelines/shop/build" + suffix), "shop/build")
  }
  for (const path of ["@pipelines", "@pipelines/shop", "@pipelines/shop?from=/build", "@pipelines//build", "@triggers/shop/build"]) {
    assert.equal(pipelineKey(path), "")
  }
})

test("the coordinator opens Overview; standalone and legacy Runs links open history", () => {
  assert.equal(workspaceRoute("", true).section, "@overview")
  const local = workspaceRoute("", false)
  assert.equal(local.section, "@runs")
  assert.equal(local.list, true)
  for (const coordinator of [true, false]) {
    assert.equal(workspaceRoute("@runs", coordinator).list, true)
    assert.deepEqual(workspaceRoute("@runs?follow=1", coordinator), workspaceRoute("@runs", coordinator))
    const pinned = workspaceRoute("run%2F123?invocation=1&view=logs&lines=2-5", coordinator)
    assert.equal(pinned.section, "@runs")
    assert.equal(pinned.list, false)
  }
})

test("project links use each destination's existing URL format", () => {
  const name = "Orders-v1.2_eu"
  for (const section of ["@overview", "@pipelines", "@runs", "@triggers", "@sources"]) {
    assert.equal(projectHref(section), `#${section}`)
    const href = projectHref(section, name)
    assert.equal(href, section === "@pipelines" ? `#@pipelines/${name}` : `#${section}?project=${name}`)
    const route = workspaceRoute(href.slice(1), true)
    assert.equal(route.section, section)
    assert.equal(route.project, name)
  }
  assert.equal(workspaceRoute("@triggers/activity?project=media&activitySearch=event", true).project, "media")
  assert.equal(workspaceRoute("@pipelines/media/publish/run?project=other", true).project, "media")
  assert.equal(workspaceRoute("@access/settings?view=projects&project=media", true).project, undefined)
  assert.equal(workspaceRoute("@insights?project=media", true).project, undefined)
})

test("filtered run history stays scoped and drops unknown phases before opening a stream", () => {
  assert.equal(runsHref(), "#@runs")
  assert.equal(runsHref("media", "failed"), "#@runs?project=media&phase=failed")
  for (const phase of runFilters) {
    const route = workspaceRoute(runsHref("media", phase).slice(1), true)
    assert.deepEqual(route, { section: "@runs", project: "media", phase, list: true })
    const params = new URLSearchParams({ beforeID: "older" })
    filterRuns(params, route.project, route.phase)
    assert.deepEqual(Object.fromEntries(params), {
      beforeID: "older", project: "media", [phase === "active" ? "status" : "phase"]: phase,
    })
  }
  assert.equal(workspaceRoute("@runs?phase=typo", true).phase, "")
})

test("local, scoped, and managed sessions get only their navigation capabilities", () => {
  const feed = { ready: true, coordinator: true }
  const me = { managed: true, name: "user:tom", session: true, hasPassword: true }
  const enabled = (...args) => Object.entries(destinationAccess(...args)).filter(([, ok]) => ok).map(([key]) => key).sort()
  assert.deepEqual(enabled({ ready: true }, false), ["always", "reports", "simulate"])
  assert.deepEqual(enabled(feed, true, { managed: false }),
    ["account", "admin", "always", "coordinator", "local", "reports", "simulate"])
  assert.deepEqual(enabled({ ...feed, runner: true }, false, me),
    ["account", "always", "coordinator", "password", "personal", "scoped"])
  assert.deepEqual(enabled(feed, true, me),
    ["account", "admin", "always", "coordinator", "manage", "password", "personal", "reports", "simulate"])
  assert.equal(destinationAccess(feed, true, { ...me, name: "system:admin" }).personal, false)
  assert.equal(destinationAccess(feed, true, { ...me, session: false }).password, false)
})

test("deep links keep personal and administrative tokens, agents and queue access separate", () => {
  const resolve = (paths, hash) => currentDestination(paths.map(path => ({ path })), hash, workspaceRoute(hash, true).section)?.path
  const scoped = ["@access", "@access/tokens", "@access/agents"]
  const admin = ["@access", "@access/tokens", "@access/tokens?all", "@cluster", "@cluster/queues"]
  assert.equal(resolve(scoped, "@access/me"), "@access")
  assert.equal(resolve(scoped, "@access/agents"), "@access/agents")
  assert.equal(resolve(admin, "@access/agents"), "@cluster")
  assert.equal(resolve(scoped, "@access/tokens?view=mine"), "@access/tokens")
  assert.equal(resolve(admin, "@access/tokens?view=any&all"), "@access/tokens?all")
  assert.equal(resolve(admin, "@cluster/queues/default/queued?offset=50"), "@cluster/queues")
  for (const hash of ["@access/tokens?all", "@access/settings", "@access/grants", "@cluster/queues/media", "@cluster"]) {
    assert.equal(resolve(scoped, hash), undefined)
  }
})
