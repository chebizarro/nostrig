# Integration adapter SDK

Status: module-internal version 1 (`internal/integrationsdk`). Public packaging and compatibility guarantees are deferred to workstream `nostrig-8h5`.

## Authority boundary

An adapter never owns Manifest state. Manifest changes are accepted only as caller-signed Nostr operations from granted principals through the existing `internal/developmentautomation` journal and materializer path. An ACK is transport metadata, not proof of materialization.

Forge reads and writes are external side-channel I/O. They do not create journal authority, add a Nostr kind or method, or change materializer rules. A `ForgeWriter` call is permitted only as a side effect of an already-materialized Manifest operation; it is never a precondition for that operation and its receipt is never Manifest state.

## Version 1 contracts

`ObservationSource.Poll(ctx, cursor)` returns an `ObservationBatch` containing a complete traversal and its next opaque `Cursor`. On any error it returns no observations and the input cursor. The runtime persists observations and all source cursors atomically only after every configured source completes.

Each `Observation` has:

- a forge-neutral `LogicalKey`; commit observations use the repository binding plus normalized commit SHA;
- an immutable `SourceReference` revision and digest;
- provider-local `ObservationOrigin` entries, persisted by the runtime as `origin_links`; and
- a redacted transport-neutral payload.

Provider-local PR, status, and NIP-34 revisions enrich the commit logical record through origin links. They must not create competing records for the same commit. Duplicate or reordered provider results must produce the same logical identities and revisions.

Cursors are generated with `integrationsdk.EncodeCursor` and decoded with `DecodeCursor`. The cursor generation is derived only from public adapter configuration. Reusing a cursor after its configured origin, repository identity, relay set, or other query-defining configuration changes returns `integrationsdk.ErrStaleGeneration`. Credentials must never participate in cursor generation.

`ObservationBatch.Unchanged` records provider proof that the prior cursor remains current. For conditional HTTP adapters, a complete traversal of `304 Not Modified` responses preserves the cursor and sets `Unchanged`.

`ForgeWriter.Write(ctx, ForgeWrite)` is the version 1 action-sink contract. A write carries a durable idempotency key, a machine-readable origin marker, an optional provider revision precondition, and an already-redacted JSON payload. Its receipt carries only provider IDs and revisions. Item 1 provides no real writer; `integrationsdk/conformance.FakeForgeWriter` exists only for tests. Real writers belong to item 5.

## Required invariants

1. **Atomic cursor advance:** never expose a new cursor for partial pagination or a failed multi-request traversal. The runtime commits the complete multi-source batch and cursor map in one SQLite transaction.
2. **Logical identity:** normalize commit SHAs and key commit facts independently of provider delivery order. Record forge-local enrichment as origins.
3. **Restart safety:** a newly constructed adapter resumes from its persisted cursor without replay changing the logical result.
4. **Stale-generation rejection:** bind every cursor to query-defining public configuration and fail closed on mismatch.
5. **Network boundary:** construct clients only from validated configured origins. Redirects or discovered URLs must not escape those origins.
6. **Redaction:** load tokens only from regular owner-only files. Never serialize tokens or secrets into configuration, cursors, payloads, URLs, logs, errors, receipts, or the operational database. Provider failures use stable sanitized classifications.
7. **No-change handling:** preserve conditional-read state and cursor across a complete 304 traversal.
8. **Echo suppression:** item 5 will define writer origin-marker recognition and suppression. Until then sources preserve origin metadata but must not infer Manifest authority from it.

## Webhook polling accelerator

Inbound webhooks are optional wake signals only. A verified delivery selects a configured provider and repository binding, then wakes that source's ordinary authenticated `ObservationSource.Poll` call with its cursor from the operational store. The payload is never decoded into an observation, cursor, revision, planner input, journal entry, or Manifest state. Duplicate deliveries are harmless because triggers are rate-limited and coalesced per provider/repository while a poll is pending.

The receiver accepts JSON `POST` requests at `/webhooks/{provider}/{repository-binding}` for configured Gitea, GitHub, and GitLab push, PR/MR, and status/CI event headers. Gitea and GitHub use constant-time HMAC-SHA256 verification; GitLab uses constant-time token comparison. Secrets come only from regular owner-only files. Bodies are strictly bounded and syntactically validated, and rejection logs contain only fixed rate-limited reason classes.

The daemon listens on the configured `webhooks.listen` address or `--listen`; when bindings exist and neither is set it defaults to `127.0.0.1:8081`. Non-loopback binds are refused unless `webhooks.allow_external` is explicitly true. The process does not terminate TLS; deployments should put the loopback listener behind a trusted TLS reverse proxy that preserves the provider signature headers and raw body.

## Running conformance

Adapter tests construct their real source and a deterministic fixture server through `conformance.Factory`, then run:

```go
func TestSourceConformance(t *testing.T) {
    conformance.RunObservationSource(t, newAdapterConformanceDriver)
}
```

The driver exposes configured/contacted origins, restart construction, a non-secret generation selector, and fixture scenarios for partial traversal, duplicate/reordered results, no-change responses, and redaction. Run the shared and reference suites with:

```sh
go test ./internal/integrationsdk/... ./internal/developmentautomation ./internal/gitea
```

The conformance package's own test launches a deliberately broken adapter fixture in a subprocess and requires the suite to reject it.

## Deferred scope

Workstream `nostrig-8h5` owns public module packaging, external semantic-version support, compatibility policy, and third-party distribution. Item 5 owns real forge writers and echo suppression. This SDK does not add protocol kinds, taskfabric methods, materializer rules, or a forge-backed Manifest authority path.
