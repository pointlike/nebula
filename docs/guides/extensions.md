# Use handlers, secrets and resources

[Documentation](../README.md) · [Process handlers](../../examples/extensions/README.md) · [Providers](../../examples/providers/README.md)

A **handler** turns a program into a step. A **secret** supplies a file of
bytes to one attempt. A **resource** supplies a JSON file with a versioned
type, settings and paths to named secrets. The operator installs programs
and chooses where values come from. Pipeline code requests them by name.

**Review every bundle before running it.** `--extension DIR` grants host
execution as the worker account, independently of `--allow-exec`,
`--artifacts` and container settings. The program has the worker's
filesystem and network privileges.

## Run a handler

From the repository root with Python 3 on `PATH`, try the
[JUnit pipeline](../../examples/junit.ts):

```sh
nebula extension check examples/extensions/junit
nebula extension test examples/extensions/junit
nebula run examples/junit.ts --extension examples/extensions/junit
# {"total":2,"failed":1,"skipped":0,"passed":1}
```

`check` inspects the bundle, command availability and optional fixtures
without running the handler. `test` runs the real commands against the
fixtures. The [manifest](../../examples/extensions/junit/extension.json)
maps `ci.junit` to a Python program that reads XML in a JSON request on
stdin and writes the counts as JSON on stdout.

In TypeScript, `extension("ci.junit", { input, output })` infers the argument
and result types from two synchronous decoders. Call the returned function
as a step, for example `const counts = await summary(xml)`. Validate input
again inside the handler: a caller can use `step()` directly. The
[invoice pipeline](../../examples/invoice.ts) uses `step()` and Node.js:

```sh
nebula run examples/invoice.ts --extension examples/extensions/invoice
# {"subtotal":597,"tax":49,"total":646}
```

You can [share a typed helper](../reference/sdk.md) and
[test it with mocks](../../sdk/extension.test.ts). Each execution host
still needs the executable. See [Write a process handler](../../examples/extensions/README.md)
for the protocol, fixture formats, replay requirements and a remote example.

## Pass a secret file to a command

Save this as `probe.ts` in the repository root. The command checks that
the token file is nonempty without printing the token:

```ts
import { pipeline, secret } from "@nebula/sdk"
import { exec } from "@nebula/sdk/build"

export default pipeline("probe", () => exec("check token file", {
  argv: ["sh", "-c", 'test -s "$TOKEN_FILE"'],
  secretFiles: { TOKEN_FILE: secret("api-token") },
}))
```

Map `api-token` to an environment variable on the worker. Use a disposable
value for this local example:

```sh
echo '{"secrets":{"api-token":{"env":"SERVICE_TOKEN"}}}' > probe.json
SERVICE_TOKEN=example-only nebula run probe.ts --bindings probe.json \
  --allow-exec --artifacts ./probe-objects
```

`TOKEN_FILE` contains a temporary path. To rotate a protected file in
place, configure the source with an absolute `file` path. Keep real
binding configuration and credential sources outside checkouts, snapshots
and bundles. Keep secret references and values out of step arguments,
logs and results.

## Request a typed resource

The [signing pipeline](../../examples/sign.ts) requests a signer by its
logical name and type in the `release.sign` extension options:

```ts
resourceFiles: { SIGNER: resource("releases", "hmac.signer/v1") }
```

The [binding configuration](../../examples/providers/bindings.json) selects
a Python provider to derive a demo key. A separate handler reads the
resource at `SIGNER`, follows `secrets.key` to the key file and returns only
a signature. Repeat `--extension` to install both bundles:

```sh
nebula provider check examples/providers/demo
nebula provider test examples/providers/demo
nebula extension test examples/providers/signer --json
DEMO_PROVIDER_TOKEN=example-only nebula run examples/sign.ts \
  --extension examples/providers/demo --extension examples/providers/signer \
  --bindings examples/providers/bindings.json
```

`secretFiles` and `resourceFiles` work with host or container `exec`,
`extension` and namespaced `step` handlers. Mutable workspaces reject
bindings. Use `resources` for CPU, memory and disk reservations. See
[Bind secrets and typed resources](../../examples/providers/README.md)
for file formats, providers, leases and rotation, or [mock bindings](../../sdk/bindings.test.ts)
to test without credentials.

## Grant access and check placement

- Install matching bundle and binding grants on `serve` and eligible
  [agents](../operations/distributed-execution.md). With `--no-local-exec`
  the coordinator still needs the bundles and configuration to verify
  their digests. Only workers need the credentials and interpreters.
- On a managed coordinator, grant the execution identity `use` on the
  machine and the exact binding. For example,
  `nebula grant service:deployer use resource:releases` permits reading
  **all** its nested secret files. A direct `secret("signing-key")` request
  also needs `use secret:signing-key`. Revocation blocks new authorizations,
  including retries. Already authorized work can finish. See [access](../operations/access.md).
- For queued work, start with `nebula explain RUN`. Administrators can
  compare versions and digests in **Agents → Extensions** (`nebula extensions`)
  and check availability in **Administration → Secrets & resources**
  (`nebula resources`). Preview removal there or from the CLI without
  changing grants or retrieving credentials:

  ```sh
  nebula extension inspect ci.junit --since 24h
  nebula resource inspect releases --since 24h
  ```

Each authorized attempt gets fresh files outside its workspace. Containers
see a read-only mount. Bound commands skip caching and process logs are
suppressed. Trust both provider and consumer: a process can still copy
credentials to outputs or send them elsewhere. Enforce expiry at the
provider in case a worker dies before revocation.
