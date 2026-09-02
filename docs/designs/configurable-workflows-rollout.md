# Configurable workflows: activation and rollback

Status: landed (`nostrig-a93`). This document is the operational contract for
turning workflow enforcement on, and for what happens if it has to come off.

The protocol contract lives in
[`docs/protocol/manifest-task-collaboration-protocol.md`](../protocol/manifest-task-collaboration-protocol.md)
§5.1; this document covers only rollout.

## What activation changes

Publishing a workflow configuration changes nothing on its own. A repository
enforces its configuration only when its owner-signed `RepositoryPolicy`
revision declares:

```json
{ "schema": "manifest.repository-policy.v1", "workflow_mode": "required" }
```

Until then — and for every repository that never publishes a configuration —
task mutation behaves byte-for-byte as it did before configurable workflows
existed: no workflow evidence is resolved, no operation carries a workflow pin,
and no transition, priority, or label rule is applied.

Once `workflow_mode` is `required`, for the governed operations
(`lifecycle/transition`, `field/set|clear` of `status`, `status_category`,
`priority`, `workflow_state_id`, and `set/add|remove` of `labels`,
`label_ids`):

- the coordinator resolves exactly one configuration — the task's team's, or
  the repository's when the task names no team — and validates the mutation
  against it before signing anything;
- every governed operation it signs carries `workflow` and `workflow_event_id`
  pinning the exact revision that authorized it;
- the indexer refuses a governed operation that carries no pin, and refuses a
  pin whose revision it cannot resolve under the named coordinate;
- unresolved evidence — an unreachable policy revision, an unprojected or
  incomplete configuration, an unprojected team — is **unresolved**. It never
  falls back to pre-workflow behavior.

## Activation order

Each step is safe to stop at; only step 6 changes behavior.

1. **Upgrade every indexer and service** that authorizes for the repository.
   Older binaries reject kind-30910 workflow entities and any policy revision
   carrying `workflow_mode`, and cannot verify a pinned operation.
2. **Migrate the index to schema 11** (`manifest migrate`, or any service start
   that opens the store) and let a full rebuild complete. Schema 11 adds only
   generation-scoped, disposable workflow tables; no raw event is rewritten.
3. **Publish the configuration** for the repository and for every team that
   needs its own: `manifest workflow validate FILE`, then
   `manifest workflow publish FILE`. Confirm each is projected and complete:
   `manifest workflow get --json` (and `--team` per team) must report
   `completeness=complete`.
4. **Preflight the existing tasks.** For every open task, confirm that
   - its state maps unambiguously: it either records a `workflow_state_id` the
     configuration defines, or its raw status names exactly one configured
     state, or its category is shared by exactly one enabled state;
   - it satisfies every `required_one` label group;
   - the transitions your automation performs exist as edges with an actor
     class its callers hold.
   `manifest workflow check-transition TASK --to-state STATE` answers the third
   question for one task and explains any refusal.
5. **Repair what the preflight found** while the repository is still
   unenforced: add the missing edges or labels to the configuration and publish
   a new revision, or fix the tasks.
6. **Publish the RepositoryPolicy revision with `workflow_mode:"required"`.**
   Enforcement begins with the next mutation that pins that revision.
7. **Let clients emit state names.** `manifest task update --workflow-state-id`
   (RPC `task/update` parameter `workflow_state_id`) is how a caller selects a
   configured state; the coordinator fills the canonical status and category
   from the pinned configuration, so a caller cannot assert a category a state
   does not carry.

## Rules that surprise people

- **A team never inherits its repository's configuration.** A task that names a
  team is governed by that team's configuration or by nothing; in required
  mode, "or by nothing" is a refusal. Publish a configuration per team that
  owns tasks.
- **Creates land in the configured initial state** and must satisfy every
  `required_one` group. That is why step 4 checks label groups: a group that
  every existing task violates will refuse every subsequent mutation of it.
- **Closing stays with `task/close`.** A configured state in the `completed` or
  `canceled` category cannot be entered through `task/update
  --workflow-state-id`, because closing runs review, quality, and close policy.
- **`coordinator` is not a role a caller can hold.** It names the coordination
  epoch authority, so a transition that requires it is not takeable from the
  request surface in this revision. Use `maintainer` for "privileged human".
- **Labels the configuration never mentions are left alone.** Adopting a
  workflow does not retire a repository's existing labels; only configured
  labels participate in groups, and only a configured-but-disabled label is
  refused on addition.
- **Priorities stay numeric.** `name` and `alias` are display metadata;
  P0–P4 remain the only accepted mutation values, and legacy P9 data stays
  readable but cannot be newly assigned under a configuration.

## Rollback

Schema 11 is forward-only and a required-workflow policy is not interpretable
by an older binary. There is no automatic path back, by design: the alternative
would be a service that silently ignores an owner's activation.

- **Before activation (steps 1–5):** nothing to roll back. Stop publishing
  configurations; behavior never changed.
- **After activation, to stop enforcing:** publish a new owner-signed
  `RepositoryPolicy` revision without `workflow_mode`. This is an explicit
  security-policy change with the same authority as activation — it is not an
  outage response, and no evidence failure performs it automatically.
- **After activation, to downgrade binaries:** restore a matched pair — an
  index at schema 10 (from backup, or rebuilt by the older binary) and the
  older binary — and ensure no policy revision the older binary must read
  carries `workflow_mode`. A schema-11 database opened by a schema-10 binary is
  refused, which is the intended failure.

## Local ACL and signed grants

Workflow authority is signed state. A non-owner may publish configuration only
with an active grant scoped to the `workflow/publish` method whose effective
roles are administrative (admin, operator, maintainer, organization-admin,
organization-owner, team-lead). The local static ACL is a narrowing overlay: it
can deny a caller, a method, a field, or a repository, and it can never supply
workflow authority. See `config/nostrig-acl.example.json`.

## Deferred

Native task flags beyond `workflow_state_id` and the label-ID parameters,
automatic mirroring of configured label IDs into the compatibility label set,
and configuration-aware saved views remain out of scope; cycles
(`nostrig-zx0`), templates/recurrence (`nostrig-bhx`), and saved views
(`nostrig-r2y`) are separate beads. No custom status category outside
`triage|backlog|unstarted|started|completed|canceled` will be added.
