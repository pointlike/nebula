# Administer a coordinator

[Documentation](../README.md) · [Configuration](../reference/configuration.md) · [Access](access.md)

A **queue** controls when eligible work starts. A **pool** groups workers
that can run it. [Grant execution access](access.md) separately.
`nebula publish` leaves administrative configuration unchanged.

## Try a reviewed change

Use a trusted machine and a fresh database. With `NEBULA_TOKEN` unset,
anyone who can reach this loopback service has admin access.

```sh
nebula serve --project examples/catalog --db admin-demo.db --timeout 5m
```

In a second terminal, check the
[example declaration](../../examples/admin/nebula.admin.ts) and save a plan:

```sh
export NEBULA_SERVER=http://127.0.0.1:7331
nebula admin check examples/admin/nebula.admin.ts
nebula admin describe examples/admin/nebula.admin.ts
nebula admin plan examples/admin/nebula.admin.ts --out plan.json
```

Review the changes to the `checks` and `releases` queues, `builders` pool
and `catalog` project. Apply the saved plan, preview a launch, then run it:

```sh
nebula admin apply plan.json
nebula config explain catalog/release --jobs 12 --timeout 5m
nebula launch catalog/release
```

Expect `releases` as the default queue. Project limits reduce the preview
to four simultaneous steps and two minutes. The launch uses defaults.
Use its run ID to [inspect the recorded settings](../reference/configuration.md#inspect-a-decision).

## Write a declaration

Use the SDK's `queue()` and `pool()` references as in the example, or
generate named resources with plain JavaScript:

```js
import { defineAdmin } from "@nebula/sdk/admin"

const teams = ["storefront", "analytics"]
export default defineAdmin({
  queues: Object.fromEntries(teams.map(team => [
    `${team}-ci`, { weight: 3, maxConcurrentRuns: 6 },
  ])),
  projects: Object.fromEntries(teams.map(team => [
    team, { defaultQueue: `${team}-ci`, limits: { maxParallelism: 8 } },
  ])),
})
```

The CLI defaults to `nebula.admin.ts`. Name other entries explicitly, e.g.
`nebula admin plan nebula.admin.js`. The embedded compiler and restricted VM
evaluate the module and relative imports locally without Node.js.
**Keep credentials out of declarations.** Plans and history expose the data.

| Resource | What to set |
| --- | --- |
| `queues` | Positive scheduling `weight`, `maxConcurrentRuns` (0 for unlimited), `description`, `archived`. |
| `pools` | `maxAgents` (0 for unlimited registrations), `description`, `archived`. |
| `projects` | `defaultQueue`, `defaultPriority`, `allowedQueues`, `allowedPools`, `limits.maxParallelism`, `limits.maxTimeout`. |
| `settings` | System defaults and limits, critical preemption, audit and delivery retention, event backlog limits. |
| `retention` | [Cleanup rules](storage.md) for runs, logs, previews, revisions and unused artifacts. |
| `grants` | Roles for existing identities, e.g. `{ subject: "team:engineering", role: "runner", scope: "catalog" }`. |

## Review ownership and changes

- **Validate.** `check` (alias `validate`) runs locally. `describe` lists
  resolved resources. `plan` checks live resources and permissions without
  applying changes.
- **Simulate.** With [recorded history](../guides/simulation.md), add
  `--simulate --since 7d` to `plan` to replay arrivals with proposed queue
  weights, concurrency, ready limits and preemption. This excludes changes
  to admission, defaults, archiving and pool membership.
- **Apply.** Pass a declaration or a saved plan. A plan binds the reviewed
  data to the installation and configuration version, independent of source
  edits. On conflict, regenerate and review. Reapplying an unchanged
  declaration makes no further changes.
- **Check ownership.** `nebula admin status --json` lists owners. Pick a
  stable, distinct `--owner` per declaration (default: file name). Only the
  owner can edit managed resources. Actions such as pausing a queue remain
  available.
- **Adopt.** Start with `nebula admin export --format ts --out nebula.admin.ts`.
  Keep only the manual resources you intend to own. Plan with `--adopt`,
  even if the values already match.

Each named resource is a complete definition. Omitting a resource leaves it
alone. Within `settings`, omitted required capacities, retention day counts
and `preemptForCritical` keep their current values; omitted optional defaults
and ceilings are cleared.

## Remove a policy or retire capacity

To remove a project policy or grant, omit it from the declaration and include
its key explicitly. For example, when retiring the `shop` policy and grant:

```sh
nebula admin plan nebula.admin.ts --remove projects/shop \
  --remove 'grants/team:engineering runner shop' --out removal.json
nebula admin apply removal.json
nebula admin history --key projects/shop
```

Queue and pool names are permanent. Remove policy references, move active
pipelines off the queue and move or revoke pool registrations first. Use
`archived: true` to retire a resource and `archived: false` to restore it.
The `default` queue always exists.

For manual changes, use **Infrastructure → Queues** or **Worker pools**,
**Administration → Settings**, or the CLI:

```sh
nebula queue create nightly --weight 2 --max-concurrent-runs 4
nebula queue update nightly --weight 1
nebula queue get nightly
nebula admin history queues/nightly
nebula queue archive nightly
nebula queue unarchive nightly
```
