# Nebula documentation

New to Nebula? [Install the CLI](getting-started/installation.md), then
[run your first pipeline](getting-started/first-pipeline.md). Change a
build plan from the dashboard, then resume a workflow after the CLI exits.

To explore the dashboard, [launch a project from the browser](guides/projects.md#launch-the-catalog-example).
For a busier system, [start the Playground](getting-started/playground.md):
a shop with checkout tests, sales reports and a deployment that waits for
your approval. You can also [browse the examples](../examples/README.md).

## Write a pipeline

| I want to… | Start here |
| --- | --- |
| Share one result between tasks or run work in parallel | [Pipelines and tasks](concepts/pipelines-and-tasks.md) |
| Wait, retry or recover after a restart | [Durability and replay](concepts/durability-and-replay.md) |
| Run commands, share files or cache builds | [Builds](guides/builds.md) |
| Test a branch without executing its steps | [Debugging](guides/debugging.md) |
| Write automated tests with mocks and a virtual clock | [Testing](guides/testing.md) |
| Call an external program or supply credentials | [Extensions and resources](guides/extensions.md) |

## Run and automate

- [Projects](guides/projects.md) — publish a pipeline and give it a run form.
- [Dashboard](guides/dashboard.md) — follow a run, inspect a step and read its logs.
- [Automation](guides/automation.md) — start runs from schedules, webhooks or other pipelines.
- [Signals and events](guides/signals-and-events.md) — send a decision to a waiting run.
- [Simulation](guides/simulation.md) — try different capacity and failure scenarios.

## Operate a coordinator

| Topic | Guide |
| --- | --- |
| Workers, queues and scheduling | [Distributed execution](operations/distributed-execution.md) |
| Managed settings and change review | [Administration](operations/administration.md) |
| Accounts, permissions and worker access | [Access](operations/access.md) |
| Performance, logs, metrics and traces | [Observability](operations/observability.md) |
| Retention, cleanup and backups | [Storage](operations/storage.md) |
| High availability with PostgreSQL and S3 | [Deployment](operations/deployment.md) |

## Reference

[CLI](reference/cli.md) · [TypeScript SDK](reference/sdk.md) ·
[Configuration](reference/configuration.md) · [Event delivery](reference/events.md)

For a look inside the engine, see the [architecture](../ARCHITECTURE.md),
[development setup](development.md), [benchmarks](../benchmarks/README.md)
and [release process](../RELEASE.md).

## Before you upgrade

Nebula 0.1.0 is in early development. Use trusted pipeline code. Keep the
exact CLI, SDK and source used by any run you plan to resume. A matching
version number alone doesn't guarantee replay across builds.
