# Bind secrets and typed resources

Use `secret("npm-config")` for a file of bytes and
`resource("releases", "hmac.signer/v1")` for a versioned contract that
combines settings and secret files. The pipeline can ask for either by
name. Only the worker handling the attempt resolves it.

## Try a signing step

Run from the repository root with `nebula` and Python 3 on `PATH`.
The [provider](demo/provider.py) derives a demo key. A separate
[handler](signer/sign.py) reads the resource and returns a signature.
Both use only the Python standard library.

```sh
nebula provider check examples/providers/demo
nebula provider test examples/providers/demo
nebula extension test examples/providers/signer --json

export DEMO_PROVIDER_TOKEN=example-only
nebula resource check releases --bindings examples/providers/bindings.json \
  --extension examples/providers/demo
nebula run examples/sign.ts --input '"v1.2.3"' \
  --bindings examples/providers/bindings.json \
  --extension examples/providers/demo --extension examples/providers/signer
```

`provider check` inspects the captured bundle, commands and fixtures.
`provider test` executes the fixtures. `resource check` does a **live**
local acquisition and release of the named resource or secret. It can
contact external services. It does not run the consumer or print values.
All three support `--json`.

In [sign.ts](../sign.ts) the `release.sign` extension declares:

```ts
resourceFiles: { SIGNER: resource("releases", "hmac.signer/v1") }
```

The handler reads the JSON file at the path in `SIGNER`. For example:

```json
{
  "type": "hmac.signer/v1",
  "config": { "label": "release" },
  "secrets": { "key": "/private/attempt/bindings/secret-0" }
}
```

Follow the path in `secrets.key` to read the bytes. Never save a path
for another attempt. Nebula matches the exact type string; the consumer
defines and validates the schema of `config` and the required aliases.
Use a new type version for incompatible contracts. See the
[SDK guide](../../sdk/README.md#request-secret-and-resource-files) to test
the pipeline without real credentials.

## Configure an execution host

Pass one `--bindings FILE` to `run`, `resume`, `check`, `serve` or `agent`.
The [demo configuration](bindings.json) is sufficient for signing.
This larger example shows the three source choices and a leased resource:

```json
{
  "providers": {
    "issuer": {
      "extension": "company",
      "provider": "company.credentials",
      "config": { "region": "west" },
      "env": ["ISSUER_TOKEN"],
      "timeout": "4s"
    }
  },
  "secrets": {
    "npm-config": { "file": "/run/secrets/npmrc" },
    "api-token": { "env": "SERVICE_TOKEN" },
    "db-password": {
      "provider": "issuer", "ref": "ci/database",
      "field": "password", "mode": "acquire"
    }
  },
  "resources": {
    "test-db": {
      "type": "postgres/v1",
      "config": { "host": "db.example.org", "port": 5432 },
      "secrets": { "password": "db-password" }
    }
  }
}
```

- Sections are optional. Supply a UTF-8 JSON object up to 1 MiB with
  unique keys. There can be 256 provider grants and 256 total secrets
  and resources. Names share one namespace for secrets and resources.
  Start names with an ASCII letter or digit and use at most 64 letters,
  digits, `.`, `_` or `-`. Append `/v` and a positive version of up to
  six digits to a type name.
- Use an absolute path to a protected regular file or the name of a
  worker environment variable. Values are nonempty, at most 64 KiB, and
  read as-is, including a file's final newline. The worker follows file
  rotation symlinks. Restart a process to change its inherited environment.
- A provider grant names an installed `--extension` bundle and one of
  its providers. `provider` can be omitted for a single-provider bundle.
  `env` grants up to 64 variable names to the provider only. The timeout
  defaults to 5s and must be positive and at most 1m. Use `resolve` (the
  default) for lookup and `acquire` for renewable credentials.
- `secretFiles` and `resourceFiles` map environment variable names to
  references. They work with `exec`, `extension` and namespaced `step`
  handlers. Use distinct names, separate from `env`, `PATH`, `HOME`,
  `TMPDIR`, `TRACEPARENT` and `NEBULA_IDEMPOTENCY_KEY`. An attempt can
  request 16 paths and expand to at most 16 distinct secrets. A resource
  can have 16 aliases. Multiple references to the same logical secret
  share one acquisition within an attempt.

Keep configuration and credential sources outside pipeline checkouts,
snapshot roots and extension directories. Put **no credentials** in
`config`, `ref`, `field`, manifests, argv, inputs, event payloads or
fixtures. The coordinator needs the contract to calculate its digest.
Only execution hosts need the bootstrap credentials.

## Write a provider

Declare up to 128 providers in [extension.json](demo/extension.json):

```json
{
  "name": "demo", "version": "1.0.0", "protocol": 1,
  "providers": {
    "demo.token": {
      "kind": "secrets", "protocol": 1,
      "command": ["python3", "-I", "provider.py"]
    }
  }
}
```

Providers can coexist with `handlers` in a bundle. A provider name is
local to that bundle and cannot be invoked as a step. The same
[installation and command rules](../extensions/README.md#install-the-program)
apply. Each operation runs a fresh process in a private copy of the
bundle, with `PATH`, private `HOME` and `TMPDIR`, and any granted variables.
Use an external service for state shared across processes. Vendor SDKs
and authentication logic belong in the provider.

Read one JSON request from stdin through EOF:

```json
{"protocol":1,"operation":"resolve","config":{},"secret":{"ref":"token","field":"token"}}
```

`field` is optional. `renew` and `revoke` also receive a top-level
`lease` string. Exit zero and return exactly one UTF-8 JSON object on
stdout, at most 128 KiB including whitespace. Use these exact fields:

| Operation | Success response |
| --- | --- |
| `resolve` | `{"value":"YWJj"}`; optional `version` and `expiresAt` |
| `check` | `{"ok":true}` |
| `acquire` | `{"value":"YWJj","lease":"opaque","expiresAt":"2099-01-01T00:00:00Z"}`; optional `version` |
| `renew` | `{"expiresAt":"2099-01-01T00:10:00Z"}` |
| `revoke` | `{"ok":true}` |

`value` is standard padded base64 without line breaks. `version` and
`lease` are nonempty private strings. Return future RFC 3339 timestamps.
`renew` must extend the previous expiry without changing the value or
lease. A `resolve` value with an expiry is never renewed.

Return `{"error":{"code":"denied"}}` for a protocol error. Allowed codes
are `not_found`, `denied`, `unavailable`, `invalid` and `unsupported`.
Implement `resolve`; use `unsupported` for unimplemented optional
operations. A provider offering `acquire` must support renewal and
revocation. Stderr is discarded. Nonzero exit, timeout and malformed
output are failures; arbitrary text is never a public diagnosis.

Use [provider-tests.json](demo/provider-tests.json) for conformance:
1–128 cases, at most 1 MiB. Each supplies `provider`, `operation` (`check`,
`resolve` or `acquire`), `ref` and `expect`. Optional fields are `field`,
`config` and `limit` (1ms–5s, default 5s). Expect `ok`, a protocol error
code, `invalid_response` or `timeout`. An expected successful acquisition
also tests renewal and revocation. Renewal starts halfway through the
remaining lifetime, with the fixture wait capped at 1s. It gets a fresh
`limit`, must finish before expiry and must extend the lease. Use a short
fixture lifetime if the provider enforces a renewal window. Revocation gets
up to 5s for cleanup even after cancellation. The suite validates all cases
first, has a 30s deadline and grants no bootstrap variables. Run against fixtures
or dedicated test infrastructure. The demo authenticates lease tokens but
does not maintain a real revocation service.

## Run on a worker

For a loopback trial use separate terminals, the same `NEBULA_AGENT_TOKEN`
on the coordinator and worker and a fresh database and worker directory.
Set `NEBULA_TOKEN` on the coordinator and client for admin access.
Set `DEMO_PROVIDER_TOKEN` **only on the worker**.

```sh
# Coordinator
nebula serve --listen 127.0.0.1:7331 --db sign.db --no-local-exec \
  --record-simulation --bindings examples/providers/bindings.json \
  --extension examples/providers/demo --extension examples/providers/signer

# Worker
nebula agent --name signing --dir ./signing-state --connect http://127.0.0.1:7331 \
  --bindings examples/providers/bindings.json \
  --extension examples/providers/demo --extension examples/providers/signer

# Client
export NEBULA_SERVER=http://127.0.0.1:7331
nebula run --remote --id sign-1 examples/sign.ts
nebula providers
nebula provider inspect local-demo
nebula resources
nebula secrets list
nebula resource inspect releases --agent signing --since 24h
```

An admin can grant `use resource:releases` to the execution identity.
That permits the consumer to read **all** the resource's nested secret
files. It does not grant a separate request for `secret:signing-key`.
A machine grant and permission to run the pipeline are still required.
For managed deployments use [named agents](../../README.md#add-an-agent)
and [execution boundaries](../../README.md#limit-execution-to-particular-machines).

**Agents → Resources** shows exact matches on accepting workers. Availability
is a configuration match, not a live check of an external service. Use
`nebula explain RUN` for queue diagnostics. `resource inspect NAME` models
loss of that logical binding, including a directly requested secret. Omit
`--agent` to remove it everywhere in the replay. Other bindings, including
resources backed by the same secret, remain available. This is a forecast
of lost placement capability, not a provider-wide outage.

## Rotation, recovery and trust

Workers take a configuration snapshot at startup and fetch fresh values
for each authorized attempt, including retries. Changing a value behind
the same selector allows rotation across a wait. Changing the selector,
resource contract, referenced provider configuration or bundle changes
the profile. Restore the original profile to resume existing runs.
Completed results replay without acquisition. A wait holds no credential.

The worker starts renewal halfway through the remaining lifetime. Expiry
or failed renewal cancels the consumer. On exit it removes the files and
attempts revocation in reverse order, with a shared five-second budget.
A confirmed success followed by a cleanup failure is non-retryable.
Provider-enforced expiry is essential: a crash or a lost acquisition
reply can prevent revocation. Use private ephemeral worker storage and
clean up abandoned work directories after a forced stop. There is no
durable lease ledger or cross-attempt credential cache.

Host code runs as the worker account. Use trusted providers and consumers,
and isolate workers from unrelated jobs. Files are outside the workspace;
containers see a read-only mount. Bound commands bypass caching and their
process logs are suppressed. Nebula rejects detectable raw or base64
credential echoes in extension results. A consumer can still copy bytes
into declared outputs, transform a value or send it elsewhere. Review
artifacts and restrict who can publish code that runs with these grants.
