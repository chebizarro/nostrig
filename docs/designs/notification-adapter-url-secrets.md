# Notification adapter URLs as capability-like secrets

Status: **decision documented, no code change.**

## Problem

Slack webhook URLs and some external endpoint URLs are effectively capabilities:
holding the URL == holding authentication. An in-range Slack webhook URL looks
like `https://hooks.slack.com/services/T.../B.../...` and grants the holder the
ability to post arbitrary messages to the configured channel.

Manifest's configuration policy (`internal/workspace/config.go`) already refuses
raw secrets: the `signer_ref`, `notification_worker_signer_ref`, and
`notification_coordinator_capability_ref` fields all require `env:MANIFEST_*`
references and reject plaintext values. But adapter URL fields (e.g.
`webhook_url` in `AdapterConfig`) accept raw URL strings — they are not
channeled through the same env-reference guard.

This is the conflict observed by `nostrig-ze0y`: raw-secret policy rejected the
capability-like values, but raw-URL policy lets them through because they
syntactically validate as URLs, not as secrets.

## Trade-off

Adapter URLs currently live in `.manifest/workspace.json` as plain strings
alongside relays and Blossom server URLs. Treating them as secrets would mean:

1. **Move them to env references.** Every webhook/URL field would require an
   `env:MANIFEST_*` reference, forcing operators to keep the URLs in their
   shell environment or a secret manager rather than in the workspace config.
2. **They remain readable at point of use.** An env reference resolved to a URL
   is still a plain string that appears in logs, config dumps, and error
   mesages — the env-reference pattern prevents *persistent* storage of the
   raw value in workspace.json, but it does not prevent the value from
   appearing ephemerally in process memory or logs.

## Recommendation

**For now, accept the trade-off and treat adapter URLs as capability-like
but not secret-like.** The practical risk is lower than it appears:

- Slack webhook URLs are scoped to a single channel, not the whole workspace.
- An attacker who can read `.manifest/workspace.json` can already read relay
  URLs, team membership, repository coordinates, and index path.
- The env-reference pattern *is* the right eventual answer, but it requires
  CLI and adapter infrastructure changes (per-field env resolution, adapter
  configuration from environment, test coverage) that are not worth the
  engineering cost for the current P3 priority.

**Future option:** Add optional `env:MANIFEST_*` support to adapter URL fields
alongside the current raw-string path. When an adapter URL starts with `env:`,
resolve it via `workspace.ResolverEnvReference` (or `EnvReference`) the same
way signer references are resolved. Backward-compatible because raw URLs
continue to work; the env-reference path is additive.

## Related

- `internal/workspace/config.go` — `normalizeEnvReference` and the
  `signerReferencePattern` guard
- `internal/workspace/adapter_config.go` — `AdapterConfig` struct with raw URL
  fields
- `nostrig-revp` — the original bead that refused raw secrets