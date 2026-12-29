# Your first pipeline

[Documentation](../README.md) · [Installation](installation.md) · [Playground](playground.md)

Start with the [CLI](installation.md) and an empty working directory.
You'll run two checks in parallel, inspect their results and see how a
workflow can pause across separate CLI invocations.

## Run the starter

```sh
nebula init hello
cd hello
nebula check
nebula run build.ts
```

The [starter](../../cmd/nebula/templates/minimal/README.md) uses `nebula.json`
to map the name `build` to `build.ts`. That file defines one
input, `text`, with the default `"Hello, Nebula!"`. The result is:

```json
{"lines":1,"digest":"1dd46d17d945f10eb28ce3934104f162e4ec05289a2864adde7650bac3a33007"}
```

Change the text without editing the pipeline:

```sh
nebula run --input '{"text":"one\ntwo"}' build.ts
```

Now `lines` is `2` and the digest changes. Results go to stdout. Log
messages and `--progress` updates go to stderr.

## Watch the steps

```sh
nebula dev build.ts --fixtures fixtures.json
```

The starter's fixture supplies the same two lines. Look for `lineCount`
and `sha256` in the preview. Change `input.text` in `fixtures.json` and
save. Nebula runs the preview again. Type `quit` when you're done.

`dev` can simulate steps that would normally touch the outside world.
[Try a release with a simulated reviewer](../../examples/workflows/README.md#try-a-release-without-publishing).

## Launch from a browser

From `hello`, run:

```sh
nebula serve --project .
```

1. Open [127.0.0.1:7331](http://127.0.0.1:7331). On a private machine,
   choose **Keep local** if prompted. Anyone with access to this local
   server can administer it.
2. Open **Pipelines**, find `hello/build` and start a run. Edit the
   text in the form before submitting.
3. Switch between **Graph** and **Timeline**. Select a step to see its
   timing and dependencies.

The coordinator records this launch in `runs.db`. The earlier unnamed
CLI runs were in memory. Stop the server with Ctrl+C. For a tour of the
other views, see [Watch a run](../guides/dashboard.md).

## Pause for approval

This second example uses
[`examples/signals/release.ts`](../../examples/signals/release.ts).
Run it from the **Nebula repository root** with the CLI on your `PATH`.
Choose a fresh `--id` if you repeat the exercise.

```sh
nebula run --json --db review.db --id review examples/signals/release.ts
```

The CLI prints a `waiting` status and exits. The run can wait for up to
48 hours without a process running. You can close the terminal now.
Return to the same directory with the same CLI and send the decision:

```sh
nebula signal --db review.db --id reply-1 --key v1.0 \
  --data '"approved"' review review.completed
nebula resume --json --db review.db --id review examples/signals/release.ts
```

`review` is the run, `reply-1` identifies the message, and `v1.0` is the
version under review. The log step that requested approval ran once.
The resumed pipeline returns:

```json
{"status":"passed","id":"review","result":{"version":"v1.0","outcome":"ready"}}
```

The example records a decision. It doesn't publish or deploy anything.
To wake waiting runs automatically, see [durability and replay](../concepts/durability-and-replay.md).

## Where next?

- [Learn how tasks share work](../concepts/pipelines-and-tasks.md).
- Create a [C build](../../cmd/nebula/templates/build/README.md) with
  `nebula init --template build native`.
- Set up [scheduled reminders](../../cmd/nebula/templates/automation/README.md)
  with `nebula init --template automation reminders`.
- [Explore a distributed shop](playground.md) with a local fleet.
