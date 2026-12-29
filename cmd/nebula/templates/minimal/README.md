# Fingerprint text

`build.ts` counts lines and hashes the same text in parallel. From this
directory, use the `nebula` CLI to inspect the input, check the project
and try the two-line example. The CLI includes the runtime SDK.

```sh
nebula describe
nebula check
nebula dev build.ts --fixtures fixtures.json --once
```

Look for `lineCount` and `sha256` in the trace and `"lines":2` in the
result. Drop `--once`, edit `input.text` in `fixtures.json` and save to
try another example. Type `quit` to exit.

## Run the pipeline

```sh
nebula run build.ts
nebula run --input '{"text":"one\ntwo"}' build.ts
```

The first run uses `"Hello, Nebula!"`. Both print JSON with `lines` and
`digest`. For a run form, start `nebula serve --project .` and open
http://127.0.0.1:7331. Stop the server with Ctrl+C.

## Optional: type-check and test

`build.test.ts` checks that both steps receive the same text.

Use Node.js 22.18+ and the local SDK tarball from the same build as your
CLI. To make the tarball from source, run `npm ci` and `npm run pack:sdk`
in the Nebula checkout. Then run these commands here, substituting the
path to your tarball:

```sh
npm install --save-dev /path/to/nebula-sdk-0.1.0.tgz
npm run check
npm test
```
