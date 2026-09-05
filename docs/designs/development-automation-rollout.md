# Development automation rollout

Phase 3 development automation is an ordinary signed Nostr participant. It reads complete local relay projections, signs through the normal CLI signer (NIP-46 in production), publishes caller-signed NIP-59 ContextVM commands, and regards an action as complete only after its exact resulting operation is applied locally. The operational SQLite journal is a recovery sidecar, not an index authority or API surface.

## Boundaries

Gitea/Forgejo, GitHub, and GitLab REST observations plus signed native NIP-34 events normalize into one logical commit boundary. Repository binding plus commit SHA identifies direct commits; binding plus PR number and merge SHA identifies merge origins. Provider revisions are retained, stale revisions cannot replace newer evidence, and collisions fail closed. Source cursors advance only after complete traversals.

Magic-word completion requires a landed default-branch merge or direct commit, a resolvable canonical/certified task reference, current workflow/checkpoint evidence, and the configured active grant. CI transitions require a complete same-commit aggregate for every exact configured context. ACKs are metadata only for both paths.

Parent automation is advisory. After an exact child lifecycle operation materializes locally, it may add one immutable `task/note-add` suggestion when the parent and complete readable child set prove that every nondeleted child is terminal. The note exposes only canonical child IDs and terminal revision IDs and carries a deterministic marker for deduplication. It never changes parent state.

Automatic parent transition is deliberately deferred until a signed policy entity can express repository consent. There is no configuration option for automatic parenting.

## Post-materialization forge side effects

Forge writes default off per repository binding. When explicitly enabled, an exact materialized task lifecycle action may enqueue a PR/MR comment and `manifest` commit status in the separate `forge_write_actions` operational journal. Comments name only the canonical task ID and exact materialized operation event ID and carry `<!-- manifest-integration:v1 action=<action-key> -->`. Statuses use the reserved `manifest` context and matching description convention. Each writer scans for its marker before posting, and durable provider receipts make retries and restarts duplicate-safe.

This lane runs only after local exact-operation materialization. A failed, forbidden, missing, or unreachable forge write remains retryable and cannot roll back, block, or reinterpret Manifest state. Forge receipts are operational evidence only. Observation sources suppress these status echoes, and webhook deliveries merely accelerate the ordinary authenticated poll.

## Deferred integrations

The following remain outside this workstream:

- branch creation, repository content writes, or pushes
- automatic parent transitions
- GRASP integration or dependency

All future adapters must implement the transport-neutral observation interfaces and preserve the same relay/local-projection authority boundary.
