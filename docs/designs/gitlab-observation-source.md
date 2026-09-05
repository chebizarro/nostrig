# GitLab observation source

`internal/gitlab` is the read-only GitLab REST boundary. `developmentautomation.GitLabSource` implements `integrationsdk.ObservationSource`; it observes forge state and cannot authorize or mutate Manifest state. Manifest changes still require caller-signed Nostr operations from granted principals through the development-automation journal, and journal acknowledgement is not materialization.

## Binding and authentication

A `source_bindings` entry with `source: gitlab` references a repository binding. `forge_origin` is the only network origin the adapter may contact. The project is `forge_owner/forge_repository`. The token is loaded from `token_file`, which must be a regular owner-only file, and is sent only in the `PRIVATE-TOKEN` request header. It is never put in URLs, configuration serialization, logs, errors, observations, cursors, or the operational database. GitLab App/token exchange and public adapter packaging defer to workstream `8h5`.

The client rejects cross-origin redirects and cross-origin pagination links. Pagination links are reduced to bounded opaque cursor query fields and the next request is rebuilt on the configured origin. `Link` keyset cursors are preferred; `X-Next-Page` is accepted for GitLab endpoints/versions that expose only offset continuation. Traversal is bounded. ETags are retained per page and `304 Not Modified` is a successful no-change result. A cursor is published only after every MR, commit, pipeline, and job page has completed, and its generation binds the source and public repository configuration.

Rate-limit responses (`429`, or `403` with `RateLimit-Remaining: 0`) use bounded jittered delay derived from `Retry-After`, `RateLimit-Reset`, or `RateLimit-ResetTime`. Other `401`/`403` responses are blocked configuration, `404` is a binding failure, and `5xx` is transient.

## Identity and revisions

The lower-case merge/landing commit SHA is the shared logical key used by Gitea, GitHub, GitLab, and NIP-34. The GitLab MR IID is forge-local enrichment recorded through `origin_links`; it is not a second Manifest identity. If a previously observed merged MR is rewritten or removed from a complete changed listing, the source emits a revisioned provider-scoped tombstone. Provider IDs and payload revisions remain evidence only.

## CI normalization

Pipeline observations use the exact non-empty GitLab pipeline `name` as the CI context. Job observations use the exact non-empty job `name`. Unnamed pipelines are retained as origin evidence but do not synthesize a context. Provider revisions are `pipeline:<id>` and `job:<id>`.

| GitLab status | CI state / treatment |
| --- | --- |
| `success` | `success` |
| `failed` | `failure` |
| `canceled` | `cancelled` |
| `created`, `waiting_for_resource`, `preparing`, `pending` | `queued` |
| `running` | `running` |
| `scheduled` | `queued` (not yet complete) |
| `skipped`, `manual` | excluded |
| unknown | `queued` (fail closed) |

Excluding `skipped` and `manual` matches the GitHub neutral/skipped policy: they are not counted as success. If such a context is explicitly required, its absence leaves the required-context aggregate incomplete.

## Conformance

The GitLab source is exercised with `integrationsdk/conformance.RunObservationSourceSuite` using a hermetic GitLab fixture server. Run:

```sh
go test ./internal/gitlab ./internal/integrationsdk/conformance ./internal/developmentautomation
```

The suite covers partial-traversal cursor rollback, duplicates/reordering, restart resume, secret redaction, stale generations, configured-origin confinement, and `304` no-change behavior. Echo suppression for future write adapters is item 5; real write-side adapters and public SDK packaging defer to later workstream items.
