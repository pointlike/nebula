# Fingerprint text

`build.ts` counts lines and hashes the same text in parallel. Inspect the
inputs and try the two-line example in `fixtures.json`:

```sh
nebula describe
nebula check
nebula dev build.ts --fixtures fixtures.json --once
```

Look for `lineCount` and `sha256` in the preview. Drop `--once` to watch
for edits, then change `input.text` in `fixtures.json` and save.

Run with the default text or supply your own:

```sh
nebula run build.ts
nebula run --input '{"text":"one\ntwo"}' build.ts
```

For a run form, start `nebula serve --project .` and open http://127.0.0.1:7331.

Optional: install editor types and run the simulation test with Node.js 22.18+.
For an unpublished SDK, use `npm install -D /path/to/nebula-sdk-0.1.0.tgz`
instead of `npm install` (create it with `npm run pack:sdk` in the Nebula checkout).

```sh
npm install
npm run check
npm test
```
