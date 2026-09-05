# GitHub observation source

The module-internal GitHub adapter implements `integrationsdk.ObservationSource` as read-only external I/O. It observes merged pull requests, default-branch commits, check runs, and commit statuses. It cannot mutate Manifest state or a forge. Manifest authority remains caller-signed Nostr operations from granted principals through the existing development-automation journal; ACK is not materialization.

## Identity and revisions

Commit observations use the same normalized commit-SHA `LogicalCommitKey` as Gitea and NIP-34. Pull request numbers, check-run IDs, and commit-status IDs are forge-local enrichment recorded in `origin_links`. The canonical provider response determines each origin revision, so a changed, rewritten, or removed provider representation is never silently treated as the old revision. A changed merge SHA selects the new commit logical identity.

## CI mapping

Commit-status contexts use GitHub's exact `context`. Check-run contexts use the exact check-run `name`.

| GitHub check-run status/conclusion | `CIState` |
| --- | --- |
| `queued`, `requested`, `waiting`, `pending` | `queued` |
| `in_progress` | `running` |
| completed `success` | `success` |
| completed `failure`, `timed_out`, `action_required`, `startup_failure` | `failure` |
| completed `cancelled` | `cancelled` |
| completed `neutral`, `skipped` | excluded |
| unknown state/conclusion | `queued` (fail closed) |

Neutral and skipped checks are not evidence of required success. They are excluded from the normalized observations; if their names are explicitly configured as required contexts, the aggregate remains incomplete. GitHub commit statuses use the existing closed status normalization (`pending`, `success`, `failure`/`error`, and `cancelled` where supplied).

## Authentication and transport

`token_file` contains either a fine-grained PAT or a pre-issued GitHub App installation token. It must be a regular owner-only file. GitHub App installation-token exchange and refresh belong to `nostrig-8h5`.

The token is sent only in the `Authorization: Bearer` header. It is excluded from configuration values, request URLs, cursors, observations, errors, logs, and the operational database; response strings are redacted defensively.

Reads use ETags and `If-None-Match`; a complete 304 traversal is successful no-change. Link-header pagination and every source traversal are bounded. No cursor is returned after a partial traversal. The client retries bounded jittered delays for transport failures, 5xx responses, primary rate limits (`X-RateLimit-Remaining: 0` plus `X-RateLimit-Reset`), and secondary rate limits (`Retry-After` or 429). It distinguishes those from blocked 401/403 configuration and 404 repository-binding failures. Redirects may not cross the configured scheme and host, and Link headers contribute only a page number to URLs rebuilt from the configured origin.
