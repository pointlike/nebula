# <img src="web/public/nebula.svg" width="32" alt=""> Nebula

**Nebula is a local-first workflow engine for TypeScript and JavaScript.**

Run a build on your laptop, inspect each step in the browser and pause
for an approval that might come tomorrow. When a job outgrows one machine,
run the same code across a fleet of agents. One executable includes the
runtime, scheduler and dashboard.

[Quick start](#quick-start) · [Examples](#examples) · [Dashboard](docs/guides/dashboard.md) · [Playground](docs/getting-started/playground.md) · [Documentation](docs/README.md) · [v0.1.0 (experimental)](#project-status)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/graph-dark.png">
  <img src="docs/images/graph.png" alt="Nebula execution graph: six sales totals run in parallel, then merge into one report">
</picture>

*The [sales pipeline](examples/playground/projects/analytics/transform.ts) splits 1,000 orders into six groups and merges the results into a CSV.*

## Quick start

[Install the CLI](docs/getting-started/installation.md) or build it from
the repository root with Go 1.26+, Node.js 22.18+ and npm:

```sh
npm run build:cli
export PATH="$PWD:$PATH"
```

With `nebula` on your `PATH`, you can run the starter without Node.js,
Docker or a running server:

```sh
nebula init hello
cd hello
nebula run build.ts
```

The starter plans a release build. Set `debug` to include a second mode.
Here's the whole [pipeline](cmd/nebula/templates/minimal/build.ts):

```ts
import { input, pipeline } from "@nebula/sdk"
import { log } from "@nebula/sdk/steps"

export default pipeline("build", async ({ revision, debug }) => {
  const modes = debug ? ["release", "debug"] : ["release"]
  await log(`Build ${revision} in ${modes.join(" and ")} mode`)
  return { revision, modes }
}, {
  title: "Plan a build",
  inputs: {
    revision: input.string({ default: "main", minLength: 1 }),
    debug: input.boolean({ default: false }),
  },
})
```

`log` returns a [lazy task](docs/concepts/pipelines-and-tasks.md). The
`await` writes the plan to the run log. The CLI prints the result as JSON.

Try a different input, then open the same project in the browser:

```sh
nebula run --input '{"revision":"v1","debug":true}' build.ts
nebula serve --project .
```

Open [127.0.0.1:7331](http://127.0.0.1:7331), choose **Pipelines** and
run `hello/build`. The `inputs` declaration gives you a form. The local
dashboard grants admin access to anyone who can reach it, so keep it on
loopback. Stop the server with Ctrl+C.

[Walk through your first pipeline](docs/getting-started/first-pipeline.md) · [Add types and Node.js tests](docs/getting-started/installation.md#optional-install-the-sdk-in-a-project)

## What happens when a workflow has to wait?

Give the run an ID and a SQLite file. At the approval step, the CLI
saves its progress and exits. Once the reviewer signs off, send the
decision and resume the run. Nebula reuses the recorded build result and
continues with the rollout.

[Try it from the terminal](docs/getting-started/first-pipeline.md#pause-for-approval)
or [run the shop demo](docs/getting-started/playground.md) and approve a
canary deployment from the dashboard.

<details>
<summary>Watch an approval, canary check and rollout</summary>

![A reviewer sends an approval signal. The timeline shows the canary, verification and promotion steps completing.](docs/images/approval.gif)

</details>

## Examples

| Try this | What you'll learn |
| --- | --- |
| [Build a C program](docs/guides/builds.md) | Share one source snapshot between debug and release builds. |
| [Test affected packages](examples/workflows/README.md#local) | Start child runs for a changed package and everything that depends on it. |
| [Debug a release](examples/workflows/README.md#try-a-release-without-publishing) | Change a simulated approval in `nebula dev` and see which steps run, without publishing anything. |
| [Run a small fleet](docs/getting-started/playground.md) | Find a busy queue and add a worker to clear it. |
| [Simulate a failure](docs/guides/simulation.md) | Estimate how long a queue takes to recover if workers go offline. |

[Browse the examples](examples/README.md), including a Linux kernel build
and Nebula's own release pipeline.

## How it works

The Go engine runs your pipeline in an embedded JavaScript VM. Steps do
the work that needs access to a file, process or external service. You
choose which capabilities to grant. **Run only trusted pipelines**:
the VM shares a process with Nebula.

Use `nebula run` for a local job. Start a coordinator when you need
[schedules and webhooks](docs/guides/automation.md), shared history or
[remote agents](docs/operations/distributed-execution.md). You can also
[debug a recorded run](docs/guides/debugging.md#debug-a-recorded-run)
without repeating its side effects.

[Architecture](ARCHITECTURE.md) · [CLI reference](docs/reference/cli.md) · [TypeScript SDK](docs/reference/sdk.md) · [All guides](docs/README.md)

## Project status

**v0.1.0 · Early development.** APIs and storage formats can change.
Keep the original CLI, matching SDK and backups for runs you need to resume.
Even builds with the same version label can differ. See
[compatibility and recovery](RELEASE.md#compatibility-and-recovery).

Trying Nebula? Open a GitHub issue with what you wanted to build, what
worked and where you got stuck.

[MIT license](LICENSE)
