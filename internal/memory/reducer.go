package memory

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// ApplyStatus describes the deterministic disposition of one operation.
type ApplyStatus string

const (
	ApplyApplied       ApplyStatus = "applied"
	ApplyDuplicate     ApplyStatus = "duplicate"
	ApplyPendingParent ApplyStatus = "pending_parent"
	ApplyRejected      ApplyStatus = "rejected"
)

const (
	RejectionInvalidEvent          = "invalid_event"
	RejectionInvalidIdentity       = "invalid_identity"
	RejectionConflictingEventReuse = "conflicting_event_reuse"
	RejectionCausalCycle           = "causal_cycle"
	RejectionMissingSeedProvenance = "missing_seed_provenance"
)

// ApplyResult is intentionally data-only so indexers can map it to durable
// dispositions without depending on reducer error strings.
type ApplyResult struct {
	Status         ApplyStatus
	CurrentChanged bool
	MissingParents []string
	RejectionCode  string
}

// OperationRecord is the exact deterministic replay representation of an
// accepted or pending memory operation.
type OperationRecord struct {
	EventID   string                       `json:"event_id"`
	PubKey    string                       `json:"pubkey"`
	CreatedAt int64                        `json:"created_at"`
	Parents   []string                     `json:"parents,omitempty"`
	Payload   protocol.MemoryAppendPayload `json:"payload"`
}

// ReplayBasis is an exact operation companion for a memory snapshot.
type ReplayBasis struct {
	Repository string            `json:"repository"`
	MemoryID   string            `json:"memory_id"`
	Operations []OperationRecord `json:"operations"`
	Digest     string            `json:"digest"`
}

// PendingOperation exposes reducer-pending state for durable child indexes.
type PendingOperation struct {
	Operation      OperationRecord `json:"operation"`
	MissingParents []string        `json:"missing_parents"`
}

type operationNode struct {
	record      OperationRecord
	fingerprint string
	ancestors   map[string]struct{}
}

type pendingNode struct {
	record      OperationRecord
	fingerprint string
}

// Reducer folds one repository-anchored memory operation DAG. It is not a task
// materializer and never reads wall-clock time or policy state.
type Reducer struct {
	repository  string
	memoryID    string
	nodes       map[string]*operationNode
	pending     map[string]*pendingNode
	frontier    []string
	winner      string
	boundedSeed *protocol.MemorySnapshotV1
}

// New creates an empty exact-history reducer.
func New(repository, memoryID string) (*Reducer, error) {
	if memoryID == "" || !strings.HasPrefix(memoryID, "mem-") || len(memoryID) != 68 {
		return nil, fmt.Errorf("memory ID must be mem- followed by a full SHA-256 digest")
	}
	if _, err := hex.DecodeString(strings.TrimPrefix(memoryID, "mem-")); err != nil || memoryID != strings.ToLower(memoryID) {
		return nil, fmt.Errorf("memory ID must be mem- followed by a lowercase SHA-256 digest")
	}
	// Reuse the protocol identity validator without inventing a second
	// repository-coordinate parser. The synthetic payload is not retained.
	owner := repositoryOwner(repository)
	if owner == "" {
		return nil, fmt.Errorf("repository must be a canonical kind-30617 coordinate")
	}
	return &Reducer{
		repository: repository, memoryID: memoryID,
		nodes: make(map[string]*operationNode), pending: make(map[string]*pendingNode),
	}, nil
}

// Restore restores either an exact replay basis or a bounded snapshot-only
// seed. Snapshot-only state is deliberately not incrementally writable.
func Restore(snapshot protocol.MemorySnapshotV1, basis *ReplayBasis) (*Reducer, error) {
	if _, err := protocol.BuildMemorySnapshotEntity(snapshot); err != nil {
		return nil, fmt.Errorf("validate memory snapshot: %w", err)
	}
	if basis == nil {
		bounded := cloneSnapshot(snapshot)
		bounded.Completeness = protocol.MemoryCompletenessBoundedIncomplete
		bounded.MissingSeedProvenance = true
		bounded.StateDigest = ""
		digest, err := protocol.MemorySnapshotStateDigest(bounded)
		if err != nil {
			return nil, err
		}
		bounded.StateDigest = digest
		reducer, err := New(snapshot.Repository, snapshot.MemoryID)
		if err != nil {
			return nil, err
		}
		reducer.boundedSeed = &bounded
		reducer.frontier = append([]string(nil), bounded.Frontier...)
		reducer.winner = bounded.WinnerEventID
		return reducer, nil
	}
	if snapshot.Completeness != protocol.MemoryCompletenessComplete || snapshot.MissingSeedProvenance {
		return nil, fmt.Errorf("exact replay basis requires a complete snapshot")
	}
	canonicalBasis, err := canonicalReplayBasis(*basis)
	if err != nil {
		return nil, err
	}
	if canonicalBasis.Repository != snapshot.Repository || canonicalBasis.MemoryID != snapshot.MemoryID {
		return nil, fmt.Errorf("replay basis identity does not match snapshot")
	}
	if basis.Digest != canonicalBasis.Digest {
		return nil, fmt.Errorf("replay basis digest does not match operations")
	}
	reducer, err := New(snapshot.Repository, snapshot.MemoryID)
	if err != nil {
		return nil, err
	}
	for _, record := range canonicalBasis.Operations {
		if err := reducer.restoreRecord(record); err != nil {
			return nil, err
		}
	}
	reducer.releasePending()
	reducer.recompute()
	got, err := reducer.Snapshot(snapshot.Policy, snapshot.PolicyEventID)
	if err != nil {
		return nil, fmt.Errorf("snapshot restored replay basis: %w", err)
	}
	gotRaw, _ := json.Marshal(got)
	wantRaw, _ := json.Marshal(snapshot)
	if !bytes.Equal(gotRaw, wantRaw) {
		return nil, fmt.Errorf("replay basis does not reproduce snapshot")
	}
	return reducer, nil
}

// Apply validates and folds one signed-ID memory operation. Signature and
// policy authorization remain the caller's responsibility; CheckID is enforced.
func (r *Reducer) Apply(event *gonostr.Event) ApplyResult {
	if r == nil || event == nil || r.boundedSeed != nil {
		code := RejectionInvalidEvent
		if r != nil && r.boundedSeed != nil {
			code = RejectionMissingSeedProvenance
		}
		return rejected(code)
	}
	operation, err := protocol.ValidateOperationEvent(event)
	if err != nil || operation.Op != protocol.OpMemoryAppend || operation.Domain != protocol.DomainMemory {
		return rejected(RejectionInvalidEvent)
	}
	payload, _, err := protocol.CanonicalMemoryAppendPayload(operation, event.PubKey.Hex())
	if err != nil {
		return rejected(RejectionInvalidEvent)
	}
	record := OperationRecord{
		EventID: event.ID.Hex(), PubKey: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt),
		Parents: append([]string(nil), operation.Parents...), Payload: clonePayload(payload),
	}
	fingerprint, err := operationFingerprint(record)
	if err != nil {
		return rejected(RejectionInvalidEvent)
	}
	if knownFingerprint, exists := r.knownFingerprint(record.EventID); exists {
		if knownFingerprint == fingerprint {
			return ApplyResult{Status: ApplyDuplicate}
		}
		return rejected(RejectionConflictingEventReuse)
	}
	if !event.CheckID() || record.CreatedAt <= 0 {
		return rejected(RejectionInvalidEvent)
	}
	if operation.Repository != r.repository || payload.MemoryID != r.memoryID {
		return rejected(RejectionInvalidIdentity)
	}
	if r.wouldCreatePendingCycle(record.EventID, record.Parents) {
		return rejected(RejectionCausalCycle)
	}
	before := r.projectionSignature()
	missing := r.missingParents(record.Parents)
	if len(missing) != 0 {
		r.pending[record.EventID] = &pendingNode{record: cloneRecord(record), fingerprint: fingerprint}
		return ApplyResult{Status: ApplyPendingParent, MissingParents: missing}
	}
	r.insertReady(record, fingerprint)
	r.releasePending()
	r.recompute()
	return ApplyResult{Status: ApplyApplied, CurrentChanged: before != r.projectionSignature()}
}

// Snapshot returns the current canonical complete or bounded memory state.
func (r *Reducer) Snapshot(policy, policyEventID string) (protocol.MemorySnapshotV1, error) {
	if r == nil {
		return protocol.MemorySnapshotV1{}, fmt.Errorf("memory reducer is nil")
	}
	if r.boundedSeed != nil {
		snapshot := cloneSnapshot(*r.boundedSeed)
		snapshot.Policy = policy
		snapshot.PolicyEventID = policyEventID
		snapshot.StateDigest = ""
		digest, err := protocol.MemorySnapshotStateDigest(snapshot)
		if err != nil {
			return protocol.MemorySnapshotV1{}, err
		}
		snapshot.StateDigest = digest
		if _, err := protocol.BuildMemorySnapshotEntity(snapshot); err != nil {
			return protocol.MemorySnapshotV1{}, err
		}
		return snapshot, nil
	}
	winner := r.nodes[r.winner]
	if winner == nil {
		return protocol.MemorySnapshotV1{}, fmt.Errorf("memory reducer has no current state")
	}
	payload := winner.record.Payload
	createdAt := int64(0)
	createdEventID := ""
	for eventID, node := range r.nodes {
		if node.record.Payload.Action != protocol.MemoryActionRemember {
			continue
		}
		if createdAt == 0 || node.record.CreatedAt < createdAt || node.record.CreatedAt == createdAt && eventID < createdEventID {
			createdAt, createdEventID = node.record.CreatedAt, eventID
		}
	}
	if createdAt == 0 {
		createdAt = winner.record.CreatedAt
	}
	snapshot := protocol.MemorySnapshotV1{
		Schema: protocol.SchemaMemorySnapshotV1, Repository: r.repository,
		Policy: policy, PolicyEventID: policyEventID,
		MemoryID: payload.MemoryID, Key: payload.Key, Scope: payload.Scope, ScopeRef: payload.ScopeRef, Owner: payload.Owner,
		Deleted:   payload.Action == protocol.MemoryActionForget,
		CreatedAt: createdAt, UpdatedAt: winner.record.CreatedAt, WinnerEventID: winner.record.EventID,
		Frontier: append([]string(nil), r.frontier...), Completeness: protocol.MemoryCompletenessComplete,
	}
	if !snapshot.Deleted {
		// Sealed content is copied verbatim and never re-encrypted. Re-sealing
		// would draw a fresh nonce, which would change the state digest of an
		// unchanged memory and make projection non-deterministic.
		if payload.Sealed != nil {
			sealed := *payload.Sealed
			snapshot.Sealed = &sealed
		}
		snapshot.Title = payload.Title
		snapshot.Body = payload.Body
		snapshot.Tags = append([]string(nil), payload.Tags...)
		snapshot.SourceTaskIDs = append([]string(nil), payload.SourceTaskIDs...)
		snapshot.SourceEventIDs = append([]string(nil), payload.SourceEventIDs...)
		snapshot.Sensitivity = payload.Sensitivity
		if payload.ExpiresAt != nil {
			expiresAt := *payload.ExpiresAt
			snapshot.ExpiresAt = &expiresAt
		}
	}
	snapshot.FrontierDigest = protocol.FrontierDigest(snapshot.Frontier)
	digest, err := protocol.MemorySnapshotStateDigest(snapshot)
	if err != nil {
		return protocol.MemorySnapshotV1{}, err
	}
	snapshot.StateDigest = digest
	if _, err := protocol.BuildMemorySnapshotEntity(snapshot); err != nil {
		return protocol.MemorySnapshotV1{}, fmt.Errorf("validate reduced memory snapshot: %w", err)
	}
	return snapshot, nil
}

// ExportReplayBasis returns a stable exact-history companion. Pending operations
// are included so later parent arrival restores the same release behavior.
func (r *Reducer) ExportReplayBasis() (ReplayBasis, error) {
	if r == nil {
		return ReplayBasis{}, fmt.Errorf("memory reducer is nil")
	}
	if r.boundedSeed != nil {
		return ReplayBasis{}, fmt.Errorf("snapshot-only state has missing seed provenance")
	}
	basis := ReplayBasis{Repository: r.repository, MemoryID: r.memoryID}
	for _, node := range r.nodes {
		basis.Operations = append(basis.Operations, cloneRecord(node.record))
	}
	for _, node := range r.pending {
		basis.Operations = append(basis.Operations, cloneRecord(node.record))
	}
	return canonicalReplayBasis(basis)
}

// PendingOperations returns a canonical defensive copy of operations awaiting parents.
func (r *Reducer) PendingOperations() []PendingOperation {
	if r == nil {
		return nil
	}
	output := make([]PendingOperation, 0, len(r.pending))
	for _, node := range r.pending {
		output = append(output, PendingOperation{
			Operation:      cloneRecord(node.record),
			MissingParents: r.missingParents(node.record.Parents),
		})
	}
	sort.Slice(output, func(i, j int) bool { return recordLess(output[i].Operation, output[j].Operation) })
	return output
}

// WinnerEventID returns the current deterministic winner identity.
func (r *Reducer) WinnerEventID() string {
	if r == nil {
		return ""
	}
	return r.winner
}

// Frontier returns a defensive, sorted copy of the current causal frontier.
func (r *Reducer) Frontier() []string {
	if r == nil {
		return nil
	}
	return append([]string(nil), r.frontier...)
}

func (r *Reducer) restoreRecord(record OperationRecord) error {
	if err := validateRecord(record, r.repository, r.memoryID); err != nil {
		return err
	}
	fingerprint, err := operationFingerprint(record)
	if err != nil {
		return err
	}
	if known, exists := r.knownFingerprint(record.EventID); exists {
		if known != fingerprint {
			return fmt.Errorf("replay basis reuses event ID with conflicting content")
		}
		return nil
	}
	if r.wouldCreatePendingCycle(record.EventID, record.Parents) {
		return fmt.Errorf("replay basis contains a pending causal cycle")
	}
	if missing := r.missingParents(record.Parents); len(missing) != 0 {
		r.pending[record.EventID] = &pendingNode{record: cloneRecord(record), fingerprint: fingerprint}
		return nil
	}
	r.insertReady(record, fingerprint)
	r.releasePending()
	return nil
}

func validateRecord(record OperationRecord, repository, memoryID string) error {
	if !lowerEventID(record.EventID) || !lowerEventID(record.PubKey) || strings.Trim(record.PubKey, "0") == "" || record.CreatedAt <= 0 {
		return fmt.Errorf("replay operation metadata is invalid")
	}
	if len(record.Parents) > protocol.MaxParents || !sort.StringsAreSorted(record.Parents) {
		return fmt.Errorf("replay operation parents are invalid")
	}
	for index, parent := range record.Parents {
		if !lowerEventID(parent) || index > 0 && parent == record.Parents[index-1] {
			return fmt.Errorf("replay operation parents are invalid")
		}
	}
	raw, err := json.Marshal(record.Payload)
	if err != nil {
		return err
	}
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainMemory, Op: protocol.OpMemoryAppend,
		Repository: repository, Parents: append([]string(nil), record.Parents...), Value: raw,
	}
	payload, canonical, err := protocol.CanonicalMemoryAppendPayload(&operation, record.PubKey)
	if err != nil || !bytes.Equal(raw, canonical) || payload.MemoryID != memoryID {
		return fmt.Errorf("replay operation payload is invalid or non-canonical")
	}
	return nil
}

func (r *Reducer) insertReady(record OperationRecord, fingerprint string) {
	ancestors := make(map[string]struct{})
	for _, parentID := range record.Parents {
		ancestors[parentID] = struct{}{}
		if parent := r.nodes[parentID]; parent != nil {
			for ancestorID := range parent.ancestors {
				ancestors[ancestorID] = struct{}{}
			}
		}
	}
	r.nodes[record.EventID] = &operationNode{record: cloneRecord(record), fingerprint: fingerprint, ancestors: ancestors}
}

func (r *Reducer) releasePending() {
	for {
		ready := make([]*pendingNode, 0)
		for _, candidate := range r.pending {
			if len(r.missingParents(candidate.record.Parents)) == 0 {
				ready = append(ready, candidate)
			}
		}
		if len(ready) == 0 {
			return
		}
		sort.Slice(ready, func(i, j int) bool { return recordLess(ready[i].record, ready[j].record) })
		for _, candidate := range ready {
			delete(r.pending, candidate.record.EventID)
			r.insertReady(candidate.record, candidate.fingerprint)
		}
	}
}

func (r *Reducer) recompute() {
	if len(r.nodes) == 0 {
		r.frontier, r.winner = nil, ""
		return
	}
	nonFrontier := make(map[string]struct{})
	for _, node := range r.nodes {
		for ancestorID := range node.ancestors {
			if r.nodes[ancestorID] != nil {
				nonFrontier[ancestorID] = struct{}{}
			}
		}
	}
	frontier := make([]string, 0)
	for eventID := range r.nodes {
		if _, excluded := nonFrontier[eventID]; !excluded {
			frontier = append(frontier, eventID)
		}
	}
	sort.Strings(frontier)
	r.frontier = frontier

	// Resolve the latest tombstone within the tombstone subgraph first. A
	// remember is eligible to recreate state only if it causally descends from
	// that winning forget. This prevents an older concurrent remember from
	// resurfacing after another branch explicitly recreates the memory.
	var maximalForgets []*operationNode
	for eventID, candidate := range r.nodes {
		if candidate.record.Payload.Action != protocol.MemoryActionForget {
			continue
		}
		ancestorOfForget := false
		for otherID, other := range r.nodes {
			if otherID == eventID || other.record.Payload.Action != protocol.MemoryActionForget {
				continue
			}
			if _, ancestor := other.ancestors[eventID]; ancestor {
				ancestorOfForget = true
				break
			}
		}
		if !ancestorOfForget {
			maximalForgets = append(maximalForgets, candidate)
		}
	}
	if len(maximalForgets) != 0 {
		sort.Slice(maximalForgets, func(i, j int) bool { return recordLess(maximalForgets[i].record, maximalForgets[j].record) })
		winningForget := maximalForgets[len(maximalForgets)-1]
		var recreations []*operationNode
		for _, eventID := range frontier {
			candidate := r.nodes[eventID]
			if candidate.record.Payload.Action != protocol.MemoryActionRemember {
				continue
			}
			if _, descends := candidate.ancestors[winningForget.record.EventID]; descends {
				recreations = append(recreations, candidate)
			}
		}
		if len(recreations) == 0 {
			r.winner = winningForget.record.EventID
			return
		}
		sort.Slice(recreations, func(i, j int) bool { return recordLess(recreations[i].record, recreations[j].record) })
		r.winner = recreations[len(recreations)-1].record.EventID
		return
	}
	candidates := make([]*operationNode, 0, len(frontier))
	for _, eventID := range frontier {
		candidates = append(candidates, r.nodes[eventID])
	}
	sort.Slice(candidates, func(i, j int) bool { return recordLess(candidates[i].record, candidates[j].record) })
	r.winner = candidates[len(candidates)-1].record.EventID
}

func (r *Reducer) missingParents(parents []string) []string {
	missing := make([]string, 0)
	for _, parentID := range parents {
		if r.nodes[parentID] == nil {
			missing = append(missing, parentID)
		}
	}
	sort.Strings(missing)
	return missing
}

func (r *Reducer) knownFingerprint(eventID string) (string, bool) {
	if node := r.nodes[eventID]; node != nil {
		return node.fingerprint, true
	}
	if node := r.pending[eventID]; node != nil {
		return node.fingerprint, true
	}
	return "", false
}

func (r *Reducer) wouldCreatePendingCycle(eventID string, parents []string) bool {
	seen := make(map[string]struct{})
	var reaches func(string) bool
	reaches = func(current string) bool {
		if current == eventID {
			return true
		}
		if _, ok := seen[current]; ok {
			return false
		}
		seen[current] = struct{}{}
		pending := r.pending[current]
		if pending == nil {
			return false
		}
		for _, parentID := range pending.record.Parents {
			if reaches(parentID) {
				return true
			}
		}
		return false
	}
	for _, parentID := range parents {
		if reaches(parentID) {
			return true
		}
	}
	return false
}

func (r *Reducer) projectionSignature() string {
	return r.winner + "|" + protocol.FrontierDigest(r.frontier)
}

func canonicalReplayBasis(basis ReplayBasis) (ReplayBasis, error) {
	basis.Operations = append([]OperationRecord(nil), basis.Operations...)
	for index := range basis.Operations {
		basis.Operations[index] = cloneRecord(basis.Operations[index])
	}
	sort.Slice(basis.Operations, func(i, j int) bool { return recordLess(basis.Operations[i], basis.Operations[j]) })
	seen := make(map[string]struct{}, len(basis.Operations))
	for _, operation := range basis.Operations {
		if _, duplicate := seen[operation.EventID]; duplicate {
			return ReplayBasis{}, fmt.Errorf("replay basis contains duplicate event ID %s", operation.EventID)
		}
		seen[operation.EventID] = struct{}{}
	}
	basis.Digest = ""
	raw, err := json.Marshal(basis)
	if err != nil {
		return ReplayBasis{}, fmt.Errorf("encode replay basis: %w", err)
	}
	digest := sha256.Sum256(raw)
	basis.Digest = hex.EncodeToString(digest[:])
	return basis, nil
}

func operationFingerprint(record OperationRecord) (string, error) {
	raw, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

func recordLess(left, right OperationRecord) bool {
	if left.CreatedAt != right.CreatedAt {
		return left.CreatedAt < right.CreatedAt
	}
	return left.EventID < right.EventID
}

func cloneRecord(record OperationRecord) OperationRecord {
	record.Parents = append([]string(nil), record.Parents...)
	record.Payload = clonePayload(record.Payload)
	return record
}

func clonePayload(payload protocol.MemoryAppendPayload) protocol.MemoryAppendPayload {
	payload.Tags = append([]string(nil), payload.Tags...)
	payload.SourceTaskIDs = append([]string(nil), payload.SourceTaskIDs...)
	payload.SourceEventIDs = append([]string(nil), payload.SourceEventIDs...)
	if payload.ExpiresAt != nil {
		expiresAt := *payload.ExpiresAt
		payload.ExpiresAt = &expiresAt
	}
	return payload
}

func cloneSnapshot(snapshot protocol.MemorySnapshotV1) protocol.MemorySnapshotV1 {
	if snapshot.Sealed != nil {
		sealed := *snapshot.Sealed
		snapshot.Sealed = &sealed
	}
	snapshot.Tags = append([]string(nil), snapshot.Tags...)
	snapshot.SourceTaskIDs = append([]string(nil), snapshot.SourceTaskIDs...)
	snapshot.SourceEventIDs = append([]string(nil), snapshot.SourceEventIDs...)
	snapshot.Frontier = append([]string(nil), snapshot.Frontier...)
	if snapshot.ExpiresAt != nil {
		expiresAt := *snapshot.ExpiresAt
		snapshot.ExpiresAt = &expiresAt
	}
	return snapshot
}

func lowerEventID(value string) bool {
	if len(value) != 64 || value != strings.ToLower(value) {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func repositoryOwner(repository string) string {
	parts := strings.SplitN(repository, ":", 3)
	if len(parts) != 3 || parts[0] != "30617" || parts[2] == "" || !lowerEventID(parts[1]) || strings.Trim(parts[1], "0") == "" {
		return ""
	}
	return parts[1]
}

func rejected(code string) ApplyResult {
	return ApplyResult{Status: ApplyRejected, RejectionCode: code}
}
