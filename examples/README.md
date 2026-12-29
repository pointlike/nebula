# Nebula examples

[Install Nebula](../docs/getting-started/installation.md) · [First pipeline](../docs/getting-started/first-pipeline.md) · [Documentation](../docs/README.md)

From the **repository root**, with `nebula` on your `PATH`, try:

```sh
nebula run --file README.md examples/manifest.ts
```

In [manifest.ts](manifest.ts), one read feeds two steps. The pipeline
logs a line count and returns JSON with the digest. Change the path after
`--file` to inspect another text file.

## Try a workflow

| Source | What to try |
| --- | --- |
| [signals/release.ts](signals/release.ts) | [Pause for approval](../docs/getting-started/first-pipeline.md#pause-for-approval), exit the CLI and resume tomorrow. |
| [catalog/release.ts](catalog/release.ts) | [Launch from a form](../docs/guides/projects.md) and change the target architecture. |
| [automation/nebula.ts](automation/nebula.ts) | [Schedule a run](../docs/guides/automation.md) or test a webhook mapping. |
| [ci.ts](ci.ts), [partitions.ts](partitions.ts), [release.ts](release.ts), [events.ts](events.ts) | [Run four shop workflows](workflows/README.md), including a release you can debug with fixtures. |
| [telemetry/budget.ts](telemetry/budget.ts) | [Compare two runs](../docs/operations/observability.md) and find a bundle that went over budget. |
| [capacity/study.json](capacity/study.json) | [Simulate a worker outage](../docs/guides/simulation.md) without starting workers. |

## Run commands on a worker

Review the pipeline, source tree and any extensions first. These examples
can execute programs with the worker's host permissions.

- [Build a C program](../docs/guides/builds.md) and reuse unchanged outputs.
- [Try a local fleet](../docs/getting-started/playground.md) with four agents.
- [Add a handler](extensions/README.md) or [supply credentials](providers/README.md).
- [Preview a Linux kernel build](linux/README.md) with fixtures before running Make.
- Read [Nebula's release pipeline](self.ts) to see how the CLI and SDK
  [build and test themselves](../RELEASE.md).
