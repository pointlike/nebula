# Build and run a C program

With `cc` on your PATH, run:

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

Optional: install editor types and simulate the build without `cc` (Node.js 22.18+).
For an unpublished SDK, use `npm install -D /path/to/nebula-sdk-0.1.0.tgz`
instead of `npm install` (create it with `npm run pack:sdk` in the Nebula checkout).

```sh
npm install
npm run check
npm test
```
