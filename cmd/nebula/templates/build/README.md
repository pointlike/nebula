# Build and run a C program

`build.ts` snapshots `src`, compiles `hello.c` and runs the binary in a
fresh directory. From this directory, preview the steps with just the
`nebula` CLI. The CLI includes the runtime SDK.

```sh
nebula describe
nebula dev build.ts --fixtures fixtures.json --once
```

`fixtures.json` supplies replies for `snapshot`, `compile` and `smoke-test`.
No compiler runs. Drop `--once` to watch for edits. Replace `"output": null`
with `"error": "bad exit code"` to simulate a failing test. Restore the
fixture and type `quit` to exit.

## Compile and run

Put `cc` on your `PATH`. `--allow-read src` lets `snapshot(".")` capture
the contents of `src`, so the compiler sees `hello.c` at the root of its
working directory. Keep `--artifacts` outside `src`. Use trusted code and
sources: `--allow-exec` lets the pipeline run commands with your host permissions.

```sh
nebula check --allow-read src --artifacts .nebula/objects --allow-exec
nebula run --allow-read src --artifacts .nebula/objects --allow-exec build.ts
```

The greeting goes to stderr. Stdout contains a tree reference. Replace
`sha256:…` with its `digest` to export into a new directory:

```sh
nebula export --artifacts .nebula/objects sha256:… dist
./dist/hello
```

To launch builds from http://127.0.0.1:7331, start a local coordinator
with the same grants. Stop it with Ctrl+C.

```sh
nebula serve --project . --allow-read src --artifacts .nebula/objects --allow-exec
```

## Optional: type-check and test

`build.test.ts` reuses `fixtures.json` to check that the smoke test receives
the compiled binary.

Use Node.js 22.18+ and the local SDK tarball from the same build as your
CLI. To make the tarball from source, run `npm ci` and `npm run pack:sdk`
in the Nebula checkout. Then run these commands here, substituting the
path to your tarball:

```sh
npm install --save-dev /path/to/nebula-sdk-0.1.0.tgz
npm run check
npm test
```
