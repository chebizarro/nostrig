# Integrations platform rollout

Status: complete (`nostrig-gt7`, items `nostrig-vfs`, `nostrig-soe`, `nostrig-v87`, `nostrig-gnd`, `nostrig-1c2`, and `nostrig-pkr`).

## Authority boundary

Integrations never own Manifest state. Manifest mutations remain caller-signed Nostr operations from granted principals through the existing development-automation journal and materializer. A relay ACK is not materialization. Forge reads, forge writes, incoming webhooks, and Slack delivery are external side-channel I/O; none is a Manifest precondition, journal authority, or materializer input.

## Adapter SDK

The module-internal version 1 SDK lives in [`internal/integrationsdk`](../../internal/integrationsdk). It defines:

- `ObservationSource.Poll`, opaque generation-bound cursors, complete `ObservationBatch` traversal, commit-SHA logical identity, and provider-local `origin_links` enrichment;
- `ForgeWriter.Write`, redacted `ForgeWrite` requests with durable idempotency keys, origin markers and optional provider revision preconditions, plus provider ID/revision receipts; and
- reusable read- and write-side conformance suites in [`internal/integrationsdk/conformance`](../../internal/integrationsdk/conformance).

Cursor persistence is atomic with a complete multi-source batch. Partial traversal cannot advance a cursor. Duplicate or reordered observations converge on the same logical record, stale generations fail closed, and adapters may contact only their configured origins. Writer conformance verifies marker presence, artifact scanning, duplicate suppression, and secret-redacted failures.

## Adapter matrix

| Integration | Observe | Write | Notify |
|---|---:|---:|---:|
| Gitea | merged PRs, default-branch commits, commit statuses | PR comments and `manifest` commit statuses | — |
| GitHub | merged PRs, default-branch commits, check runs and commit statuses | PR comments and `manifest` commit statuses | — |
| GitLab | merged MRs, default-branch commits, pipelines and jobs | MR notes and `manifest` commit statuses | — |
| NIP-34 | native repository observations | — | — |
| Slack incoming webhook | — | — | Block Kit-style notification payload through the hardened webhook adapter |

Provider-specific PR/MR numbers remain forge-local origin enrichment. Landing commit SHA is the shared logical key across Gitea, GitHub, GitLab, and NIP-34.

## Webhooks accelerate polling only

The inbound receiver verifies provider signatures and coalesces wakes per configured provider/repository binding. A verified delivery selects which ordinary authenticated `ObservationSource.Poll` runs with its stored cursor. Webhook payload content never creates an observation, advances a cursor, invokes a planner directly, or changes Manifest state. Invalid, forged, duplicate, replayed, and unconfigured deliveries therefore cannot become authority.

## Forge write loop safety

Forge writes begin only after the exact resulting Manifest operation event materializes. The separate `forge_write_actions` operational lane keys each pending artifact to that materialized action and event ID. Failures are retryable side-effect failures and cannot roll back or block Manifest state.

Comments carry `<!-- manifest-integration:v1 action=<action-key> -->`. Commit statuses use context `manifest` and description `manifest-integration:v1 action=<action-key>`. Writers scan for the exact marker before posting, covering retries and a crash between remote creation and receipt persistence. Gitea and GitHub suppress matching status descriptions; GitLab reserves the `manifest` pipeline/job context. Comment bodies are not source observations. Webhook acceleration only invokes the same echo-suppressing poll.

The stable update-loop proof is exercised by [`forge_update_loop_test.go`](../../test/acceptance/developmentautomation/forge_update_loop_test.go) and the GitHub closure journey in [`github_rollout_journey_test.go`](../../test/acceptance/developmentautomation/github_rollout_journey_test.go): writes are observed through scheduled and webhook-triggered polls, suppressed, and do not create another action or artifact across retries and restarts.

## Slack delivery

`slack` is a notification preference channel alongside `webhook`. Signed preferences contain only a bounded opaque `target_ref`; a Slack incoming-webhook URL is a bearer secret and exists only in the operator-owned local `WebhookTargetConfig` mapping. It never appears in signed preferences, notification facts, request bodies, errors, or delivery state.

`notificationworker.SlackAdapter` renders Block Kit-style JSON from exactly the generic adapter facts: notification idempotency key, recipient and source-event prefixes, rule, channel, occurrence time, and attempt. The generic adapter deliberately exposes no title or source content, so Slack does not add either. Delivery reuses the webhook adapter's exact HTTPS origin allowlist, DNS/address rejection, pinned-IP dialing, TLS verification, redirect refusal, signing framing, sanitized error classification, bounded retry/backoff, and dead-letter states. Slack failures remain external delivery failures and never revise the canonical notification delivery.

## Secrets

Forge read/write tokens, inbound webhook verification secrets, outbound webhook signing secrets, and Slack incoming-webhook URLs are local operator secrets. Tokens and secrets are loaded through owner-only local configuration/file boundaries and are excluded from signed state, cursors, serialized observation/config payloads, logs, errors, receipts, and operational databases. Tokens are never placed in generated request URLs. A Slack incoming-webhook URL is itself the locally configured bearer secret and is used only as the selected target's outbound endpoint; only its opaque local target reference crosses the notification preference boundary.

## Deferred to `nostrig-8h5`

This rollout intentionally does not provide:

- OAuth or delegated provider applications;
- GitHub App token exchange or Slack bot/socket/OAuth flows;
- public SDK packaging, external compatibility promises, or public adapter authoring documentation; or
- support-tool adapters such as Zendesk, Intercom, Front, or similar systems.

No new Nostr kind, taskfabric method, or materializer rule was introduced by this workstream.
