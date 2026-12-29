# Work on Nebula

[Documentation](README.md) · [Architecture](../ARCHITECTURE.md) · [Release process](../RELEASE.md)

Use Go 1.26+, Node.js 22.18+ and npm in a trusted checkout. Start in
the repository root:

```sh
npm run build:cli
./nebula run --file README.md examples/manifest.ts
```

The [build script](../scripts/build-cli.mjs) installs the locked web
dependencies, builds the dashboard, then compiles the CLI. To keep an
existing binary, choose another output path:
`npm run build:cli -- -o /path/to/nebula`.

## Edit the dashboard

The [Solid.js dashboard](../web/src/main.tsx) uses Zag components and
named icon imports from `@lucide/solid`. Icons and fonts ship locally.
To try a frontend edit, start the coordinator:

```sh
./nebula serve --project examples/catalog --db dev.db
```

In another terminal, run `npm run dev --prefix web` and open the URL
Vite prints. It proxies `/api` and `/auth` to `127.0.0.1:7331`. Keep both
servers on loopback. A fresh local coordinator grants administrator access
to anyone who can reach it.

## Check a change

Before calling Go directly on a fresh checkout, generate the assets it
embeds. Rebuild them after changing the frontend. Commit the web sources
and lockfile; Git ignores `internal/dashboard/dist`.

```sh
npm run build:dashboard
npm test --prefix web
go test ./...
```

For the SDK and the [TypeScript examples](../examples):

```sh
npm ci
npm test
npm run test:pack
```

`test:pack` installs the SDK into a clean consumer project and checks
both NodeNext and bundler imports. To compare your work with a trusted
revision, see the [benchmark runner](../benchmarks/README.md) and
`npm run bench -- --compare main`. For packaging and
cross-build checks, see [release validation](../RELEASE.md#release-validation).
