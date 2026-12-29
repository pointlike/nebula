# Plan a build

`build.ts` chooses build modes for a revision and logs the plan. The
CLI includes the runtime SDK, so you can run it right away:

```sh
nebula describe
nebula check
nebula run build.ts
nebula run --input '{"revision":"v1","debug":true}' build.ts
```

The first run plans a release build of `main`. The second adds a debug
build for `v1`. Both print the plan as JSON.

## Try another input

```sh
nebula dev build.ts --fixtures fixtures.json --once
```

Look for `log` in the trace and both modes in the result. Drop `--once`,
edit `input.debug` in `fixtures.json` and save to try another plan. Type
`quit` to exit.

For a run form, start `nebula serve --project .` and open
http://127.0.0.1:7331. Stop the server with Ctrl+C.

## Optional: type-check and test

`build.test.ts` checks the plan and the message it logs.

Use Node.js 22.18+ and the local SDK tarball from the same build as your
CLI. To make the tarball from source, run `npm ci` and `npm run pack:sdk`
in the Nebula checkout. Then run these commands here, substituting the
path to your tarball:

```sh
npm install --save-dev /path/to/nebula-sdk-0.1.0.tgz
npm run check
npm test
```
