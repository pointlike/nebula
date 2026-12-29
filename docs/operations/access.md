# Users, teams and execution access

[Documentation](../README.md) · [Administration](administration.md) · [Deployment](deployment.md)

Standalone `nebula run` and `nebula ui` need no account. A fresh loopback
coordinator without `NEBULA_TOKEN` starts in **Trusted local mode**.
**Anyone who can reach it has administrator access.** Choose **Keep local**
to dismiss the prompt on a private machine.

## Enable sign-in

Review [automation](../guides/automation.md) before switching. Once sign-in
is enabled, give scripts their own tokens and grant unbound triggers explicit
machine access.

- **Trusted local:** Choose **Enable sign-in** on **Overview**, in the profile
  menu or under **Administration → Settings**. Set a username and password,
  review and select **Create admin and enable sign-in**. The browser signs
  you in. Sign-in remains mandatory across restarts. Keep an enabled local
  password user with `admin` rights, directly or through a team.
- **Token-protected:** First-visit setup requires the coordinator's private
  `NEBULA_TOKEN`. Setup closes once any user or service account exists.
  Keep the token for subsequent starts and CLI administration.
  [Remote listeners](deployment.md) also require `--tls-cert` and `--tls-key`.

Pass CLI secrets on standard input from a secret manager or a private file
outside the repository. For a local administrator named `alice`:

```sh
unset NEBULA_TOKEN
export NEBULA_SERVER=http://127.0.0.1:7331
nebula login "$NEBULA_SERVER" --user alice < "$HOME/alice-password"
nebula whoami
```

### Recover a local administrator

Restart with the same database and a private `NEBULA_TOKEN`. Set
`NEBULA_SERVER` to that coordinator and inject the same token in a trusted
terminal. Reset the password, then test the new login:

```sh
nebula user password alice < "$HOME/new-password"
unset NEBULA_TOKEN
nebula login "$NEBULA_SERVER" --user alice < "$HOME/new-password"
nebula whoami
```

## Give a team access to a pipeline

Grant permission to launch the pipeline and let its execution identity use
a suitable worker. For example, as an administrator with `catalog/release`
and the `general` pool:

```sh
nebula user create sam < "$HOME/sam-password"
nebula team create engineering
nebula team add engineering sam
nebula grant team:engineering runner catalog
nebula grant team:engineering logs catalog/release
nebula grant team:engineering use pool:general
nebula access check sam catalog/release
```

Sam can now log in and run `nebula launch catalog/release`. New accounts
start without grants. Direct and team grants add together. Catalog grants
flow from `'*'` to project to `project/pipeline`.

| Role | Access |
| --- | --- |
| `viewer` | Catalog metadata and run history. |
| `runner` | Viewer plus launch the current revision with validated inputs. |
| `operator` | Runner plus cancel and resume. |
| `maintainer` | Operator plus change operational defaults and lifecycle. |
| `admin` | Instance administration, only at `'*'`, e.g. `nebula grant user:alice admin '*'`. |

Grant `logs`, `previews`, `artifacts`, `signal` and `publish` separately.
Each implies view access. `publish` permits reading source and publishing
definitions. Treat logs, previews, artifacts and source as sensitive.

Administrators alone can change event routing, promote revisions, override
launch settings, submit raw `run --remote` jobs, run instance diagnostics
or change code and settings on service-bound pipelines.

To withdraw a grant, run `nebula revoke team:engineering runner catalog`.
Other memberships may still grant access. Under **Administration**:

- **Users**, **Teams** and **Service accounts** show memberships and grants.
  Preview lost access before removing a team member. Check an account's
  pinned pipelines before disabling it.
- **Permissions → Permission matrix** traces direct and inherited grants.
  **Access explorer** checks the current revision, execution identity,
  boundaries and eligible machines. Use **Check access** from a pipeline.
- **Audit log** filters changes by actor, action, target, result and local
  time. Use `nebula access list` and `nebula audit --q sam` from the CLI.

## Restrict machines and data

On `pool:NAME` or `agent:ID`, `view` permits inspection, `use` adds execution
and `manage` adds drain and undrain to `view`. Managers need `use` to execute.
A pool grant covers **every machine** in it. For a subset, grant individual
[named workers](distributed-execution.md). The embedded agent is `agent:local`.
For example, with a `platform` team and a `large-01` worker in `build`:

```sh
nebula grant team:engineering use agent:large-01
nebula grant team:platform manage pool:build
nebula access set catalog --pools general,build
nebula access set catalog/release --agents local,large-01
nebula access check sam catalog/release
```

**`access set` replaces the entire boundary at that scope**, including any
service account binding. Omitted lists are unrestricted. Remove a boundary
with `nebula access clear catalog/release`. Project and pipeline boundaries
intersect, even for admins. They can only narrow existing rights. Project
policy, step `requires.pool`, labels, resources and environments further
restrict placement. Queues and labels grant no permissions.

For [secrets and resources](../guides/extensions.md), grant the execution
identity `use` on the exact name. For example,
`nebula grant service:deployer use resource:releases` allows the consumer
to read the resource's nested credentials. A direct request for a secret
requires a separate grant such as `use secret:signing-key`.

The **Artifacts** tab shows committed output trees even with previews off.
With `artifacts`, `GET /api/run-artifact?id=RUN` lists up to 100 trees.
Use `after=LAST_DIGEST` for another page or `digest=sha256:…` to download
a listed tar file. Only committed outputs of that run qualify; knowing an
input digest gives no download rights.

## Delegate a reviewed revision

To let a team launch a deployment without granting it direct use of production
machines, bind one immutable revision to a service account. Set `REVISION`
to the full 64-character lowercase hex digest from `nebula publish` after
reviewing the code. Assume the `release` team and `production` pool exist:

```sh
nebula service-account create deployer
nebula grant service:deployer use pool:production
nebula access set releases/deploy --pools production \
  --run-as service:deployer --revision "$REVISION"
nebula grant team:release runner releases/deploy
```

A different revision is blocked until an administrator updates the binding.
Treat inputs and signals as untrusted: keep them from selecting arbitrary
commands, scripts or executable artifacts. A trigger uses the same pinned
identity. Otherwise managed triggers use `system:automation`. A grant such
as `nebula grant system:automation use pool:general` applies across unbound
automated pipelines. Restrict who can publish to those pipelines.

Runs record the initiator, origin and execution identity. Disabling an
account, withdrawing required rights or replacing a binding blocks new
authorizations, including after a wait, retry or restart. Already authorized
commands may finish. Use `nebula cancel RUN` to stop a run. A mutable
workspace stays on its original agent. Revoking a token only ends access
through that credential; its owner's submitted jobs can continue.

## Sessions and tokens

Use the sidebar profile menu to inspect effective access, revoke a browser
under **Sessions** or issue a personal token under **API tokens**. **Sign out**
ends that browser session. **Change password** requires the current local
password. Password changes, resets and account disablement revoke all
sessions and tokens for the account.

For a script, create a service account, grant only the rights it needs and
issue a token:

```sh
nebula service-account create ci
nebula token issue service:ci --label build-bot --ttl 720h
nebula token list
```

The `secret` appears once. Use that value alone as `NEBULA_TOKEN` or pipe
it to `nebula login https://ci.example.org`. Check [credential precedence](../reference/configuration.md#endpoints-and-credentials)
if `whoami` reports an unexpected identity.

Browser and password CLI logins last 12 hours. Personal and service tokens
last at most 365 days. `nebula logout` revokes a password login. It forgets
a supplied token locally; `nebula token revoke TOKEN_ID` invalidates it.

The optional `NEBULA_RUN_TOKEN` maps to `system:runner`: catalog-wide view,
logs and previews, use of `general`, and current-revision launches where
pipeline **Settings** enables shared runners. It requires a distinct admin
token. Named accounts use explicit grants.

## OpenID Connect

Configure one issuer under `oidc` in `serve --config`. Set `NEBULA_TOKEN`
even on loopback, inject the client secret into the named environment
variable and register this exact redirect URL with the provider:

```json
{
  "oidc": {
    "issuer": "https://id.example.org",
    "clientId": "nebula",
    "secretEnv": "NEBULA_OIDC_SECRET",
    "redirectUrl": "https://ci.example.org/auth/oidc/callback"
  }
}
```

Provision each verified issuer and subject pair explicitly. Email and group
names confer no access.

```sh
nebula user create bob --issuer https://id.example.org --subject "$SUBJECT"
```

Protect [backups](storage.md) like the live database. They contain accounts,
token hashes, permissions and audit records.
