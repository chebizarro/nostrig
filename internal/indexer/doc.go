// Package indexer is the verified ingestion and deterministic projection
// boundary for Manifest V3 task events.
//
// # Trust boundary
//
// Ingest hashes the supplied raw representation before trusting an event ID,
// verifies the NIP-01 ID and signature, validates the closed protocol schema,
// and obtains an explicit fail-closed authorization decision. Only then may an
// operation enter the frozen materializer. Ephemeral presence events are never
// added to the durable corpus. RawEncoding records whether stored bytes are an
// exact relay representation or a canonical re-encoding.
//
// # Ownership and transactions
//
// An Indexer serializes each repository/task coordinate through a keyed owner.
// The durable event, relay observation, authorization evidence, disposition,
// pending joins, and complete replacement projection commit atomically through
// indexstore.Store. SQL is a disposable projection; causal semantics belong
// exclusively to materializer.TaskMaterializer.
//
// # Relay evidence
//
// BackfillStream and RecoverAndSubscribe are caller-controlled bounded
// operations. Cursors are scoped to one normalized relay, repository, stream,
// and filter digest and always resume inclusively at their boundary second.
// CompletenessComplete means complete only for the recorded filters, relays,
// bounds, scan generation, and observation time. Truncation, subscription loss,
// unresolved authorization, missing parents, and missing checkpoint provenance
// remain explicit CoverageGap records.
//
// # Checkpoints and rebuilds
//
// Checkpoint candidates are ranked by exact local replay basis before
// checkpoint-only state, then by outer-event (created_at,event_id). A complete
// operation history outranks every checkpoint. Checkpoint-only restoration is
// always bounded_incomplete. RebuildRepository writes only to a staging
// generation, catches up inputs under the repository generation gate, compares
// deterministic projection evidence, and switches the active generation with a
// store-level compare-and-swap. Cancellation or process exit before activation
// leaves the previous active generation unchanged.
//
// # Non-goals
//
// This package owns no signing key, publication or dual-write path, policy
// implementation, reconnect daemon, service loop, search ranking, or SQL query
// semantics. Those capabilities consume this contract through Authorizer,
// RelaySource, indexstore.Store, and the exported orchestration methods.
package indexer
