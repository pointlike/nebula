# Build and run a C program

Inspect the pipeline and test its control flow without a compiler:

```sh
nebula describe
nebula dev build.ts --fixtures fixtures.json --once
```

`fixtures.json` supplies the results of `snapshot`, `compile` and `smoke-test`
by step name. No commands run. Drop `--once` to watch for edits. Try replacing
`"output": null` with `"error": "bad exit code"` to simulate a failed smoke test.

For a real build, put `cc` on your PATH and add these grants to the run
example from `describe`:

```sh
nebula check --source src --artifacts .nebula/objects --allow-exec
nebula run --source src --artifacts .nebula/objects --allow-exec build.ts
```

`build.ts` snapshots `src`, compiles `hello.c` and runs the binary in a fresh
workspace. The greeting goes to stderr; stdout contains the artifact reference.
`--allow-exec` grants host command access, so use trusted code only.

To keep a copy, replace `sha256:…` with the returned digest and use a new directory:

```sh
nebula export --artifacts .nebula/objects sha256:… dist
./dist/hello
```

To run from the dashboard at http://127.0.0.1:7331:

```sh
nebula serve --project . --source src --artifacts .nebula/objects --allow-exec
```

Optional: run `build.test.ts` with Node.js 22.18+. It reuses `fixtures.json`
to check that the smoke test receives the compiled binary.
For an unpublished SDK, use `npm install -D /path/to/nebula-sdk-0.1.0.tgz`
instead of `npm install` (create it with `npm run pack:sdk` in the Nebula checkout).

```sh
npm install
npm run check
npm test
```
