# <img src="web/public/nebula.svg" width="32" alt=""> Nebula

> **v0.1.0 · Early development.** APIs and storage formats can change.

**Nebula is what you’ve always wanted Jenkins to be.**

It's a workflow engine for TypeScript and JavaScript. From software
builds to data processing and infrastructure automation, write your
pipelines as functions and run them locally or across a fleet of agents.

Nebula handles dependencies, parallel execution, retries and recovery.
A built-in dashboard lets you inspect every step as it runs.

Same code. Same engine. Any scale.

[Quick start](#quick-start) · [Examples](#examples) · [Dashboard](docs/guides/dashboard.md) · [Playground](docs/getting-started/playground.md) · [Documentation](docs/README.md)

This [pipeline](examples/hello.ts) builds and tests debug and release versions
of [hello.c](examples/hello/hello.c) in parallel. With `--allow-read examples`
and `source` set to `"hello"`, `snapshot(source)` captures [examples/hello](examples/hello).
Each build gets its own copy.

```ts
import { all, input, pipeline } from "@nebula/sdk"
import { exec, snapshot } from "@nebula/sdk/build"

export default pipeline("build", async ({ source }) => {
  const tree = snapshot(source)

  function check(mode: "debug" | "release") {
    const binary = exec(`build-${mode}`, {
      input: tree,
      argv: ["make", `MODE=${mode}`],
      outputs: ["bin/hello"],
    })
    return exec(`check-${mode}`, { input: binary, argv: ["./bin/hello", mode] })
  }

  await all([check("debug"), check("release")])
  return "Both builds passed"
}, {
  inputs: { source: input.string({ default: "hello" }) },
})
```

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/graph-dark.png">
  <img src="docs/images/graph.png" alt="Nebula graph: one snapshot feeds the debug and release builds. Both checks passed and the branches rejoined at the all step.">
</picture>

<details>
<summary>Run this example</summary>

From the repository root, with `nebula`, `make` and `cc` on your `PATH`:

```sh
nebula run --db demo.db --id hello --allow-read examples \
  --input '{"source":"hello"}' --artifacts objects --allow-exec examples/hello.ts
nebula ui --db demo.db
```

Open [the run](http://127.0.0.1:7331/#hello) and select **Graph**.
Only use `--allow-exec` with trusted code. Commands run with your permissions.

</details>

## Quick start

[Install the CLI](docs/getting-started/installation.md), then start the
dashboard with a [starter project](docs/getting-started/first-pipeline.md):

```sh
nebula init hello
cd hello
nebula serve --project .
```

Open [the dashboard](http://127.0.0.1:7331), select **Pipelines** and run
`hello/build`.

## Examples

| Try this | What you'll learn |
| --- | --- |
| [Build a C program](docs/guides/builds.md) | Export the compiled binary and reuse unchanged builds. |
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

[Architecture](ARCHITECTURE.md) · [CLI reference](docs/reference/cli.md) · [TypeScript SDK](docs/reference/sdk.md) · [All guides](docs/README.md) · [MIT license](LICENSE)
