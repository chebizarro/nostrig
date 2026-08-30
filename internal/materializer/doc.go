// Package materializer implements the deterministic, causal in-memory fold for
// one Manifest task.
//
// # Trust and ownership boundary
//
// NewTask creates an empty per-task fold. Apply accepts a kind-1900 operation
// event plus an immutable AuthorizationDecision. Callers MUST first verify the
// event's NIP-01 ID and signature and resolve repository policy and coordination
// authority. RestoreTask has the same trust requirement for its kind-30911
// checkpoint and authorization decision. The package performs structural
// protocol validation and fixed capability enforcement, but never verifies
// signatures, queries relays, resolves policy, coordinates writers, signs, or
// publishes events.
//
// A TaskMaterializer is not safe for concurrent use. Its owner must serialize
// every call for one task. This is the integration point for the nostrig-jot
// indexer/storage workstream; persistence and task-instance lifecycle remain
// outside this package.
//
// # Causal and deterministic contract
//
// Applied operations form a DAG. Unknown parents quarantine an operation
// without partial mutation. Arrival of missing parents releases ready
// descendants in deterministic (created_at,event_id) order. Frontier returns
// the sorted maximal event IDs. Duplicate delivery is idempotent, while reuse of
// an event ID with different bytes is rejected.
//
// Scalar registers discard causal ancestors and retain incomparable maximal
// candidates. Concurrent scalar winners are selected by the greatest
// (created_at,event_id) tuple and losers remain visible through Conflicts. Sets
// use observed-remove add-event dots. Dependencies use stable edge IDs. Append
// streams use a deterministic causal linear extension. Reducers accept only the
// explicit scalar/set field registry and the typed payload structures exported
// by this package; unknown fields and payload members fail closed.
//
// Snapshot, Conflicts, AppendEntries, Pending, and Frontier return defensive
// copies. Snapshot returns a canonical protocol.TaskCheckpointV3 body that has
// passed protocol.ValidateTaskCheckpointEvent; it does not return a signed
// event. Canonical output never depends on Go map iteration or delivery order.
//
// # Checkpoint restoration and compatibility
//
// ExportReplayBasis emits the versioned, digested exact-replay companion
// intended for trusted local persistence. RestoreTask with a matching basis
// reconstructs complete scalar, OR-set, dependency, append, conflict, and
// ancestry provenance. RestoreTask without a basis exposes the checkpoint as
// CompletenessBoundedIncomplete: later operations must cover the entire seed
// frontier, and mutations requiring compacted provenance reject with
// CodeMissingSeedProvenance.
//
// ProjectV3ToV2 is the pure, intentionally lossy compatibility seam consumed by
// the nostrig-yol dual-write workstream. V2CompatibilityRevision identifies the
// semantic projection; it is not a kind-30900 event ID. Coordination services in
// nostrig-3pq produce AuthorizationDecision values but do not participate in the
// fold itself.
package materializer
