package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
)

const (
	// SchemaCompactionRecordV1 is the signed statement that a compaction
	// happened: which retained events its owner authorized deleting, which
	// checkpoints made deleting them safe, and which repository projection the
	// deletion preserved.
	//
	// It exists because deletion is the one operation in this system that leaves
	// no evidence of itself. Every other change is recoverable by folding the
	// corpus again; a pruned event is simply absent, and an absent event and an
	// event that was never published are indistinguishable to a later reader.
	// The record is what makes them distinguishable, and it is signed for the
	// same reason the retention policy is: an unsigned local note that history
	// was removed is a claim no verifier can check against anybody's authority.
	SchemaCompactionRecordV1 = "manifest.compaction-record.v1"

	// MaxCompactionPrunedEvents bounds one record's deletion set.
	//
	// The bound is a wire constraint before it is a policy: an operation event is
	// capped at MaxOperationBytes, and 512 event IDs plus their basis checkpoints
	// is the largest set that fits with room for the envelope. A compaction whose
	// plan exceeds it prunes its oldest 512 events and leaves the rest for the
	// next run, which is preferable to either refusing (the feature would stop
	// working at exactly the corpus size that needs it) or splitting one proof
	// across several records (each record would then name a set no single
	// verification covered).
	MaxCompactionPrunedEvents = 512
	// MaxCompactionBasisCheckpoints bounds the checkpoint set a record cites.
	// Every pruned event names one basis checkpoint, so the checkpoint set is a
	// subset of the pruned set and never larger than it in practice.
	MaxCompactionBasisCheckpoints = 128
)

// CompactionRecordV1 is the payload of a `retention/compact` operation.
//
// It is a record of something already done and already proved, not an
// instruction. A reader that folds one learns that the owner authorized
// removing these events and that the compacting node reached ProjectionDigest
// without them; it does not learn that removing them is safe HERE, which is a
// question only this reader's own corpus can answer and which it re-asks before
// it deletes anything.
type CompactionRecordV1 struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	// RetentionPolicyEventID is the exact retention-policy revision whose
	// windows admitted these events.
	//
	// It is deliberately NOT called policy_event_id. The operation envelope
	// already carries a field by that name meaning the repository policy
	// revision the operation was authorized under, and the two are different
	// documents with different authors' reasons for existing. Reusing the name
	// inside the payload would produce a record with two `policy_event_id`s at
	// different nesting levels meaning different things, which is how a reader
	// comes to check the wrong one.
	RetentionPolicyEventID string `json:"retention_policy_event_id"`
	// BasisCheckpoints are the checkpoint events whose replay bases already
	// incorporated the pruned events. They are recorded because they are the
	// reason the deletion was safe: a reader can check that each is still
	// retained, and a record citing a checkpoint this workspace does not hold is
	// a record it cannot honour.
	BasisCheckpoints []string `json:"basis_checkpoints"`
	// PrunedEvents is the sorted, unique deletion set.
	PrunedEvents []string `json:"pruned_events"`
	// ProjectionDigest is the repository projection the compacting node computed
	// WITHOUT the pruned events. It is what makes a restore checkable rather
	// than trusting: a reader that replays this record and lands somewhere else
	// has found a real divergence, and says so instead of serving it.
	ProjectionDigest string `json:"projection_digest"`
	// CompactedAt is the instant the retention windows were measured against.
	CompactedAt int64 `json:"compacted_at"`
	// EntityFamily is set when the record is an entity-revision sweep. It
	// declares which retention family governed this record and separates
	// entity-revision compactions from task-operation ones at the wire level
	// without touching the event-ID-based PrunedEvents set.
	EntityFamily RetentionFamily `json:"entity_family,omitempty"`
	// EntityTypes is the non-empty set of entity types this sweep covered. An
	// entity-revision record without entity_types is refused: a reader needs to
	// know which types were swept to verify that the policy's per-type windows
	// admitted them.
	EntityTypes []EntityType `json:"entity_types,omitempty"`
	// SupersededBy maps each pruned entity-revision event to the winning
	// revision whose fold projection proves it was superseded. The winning
	// revision is always RETAINED — a sweep that prunes the winner would leave
	// no current projection from which the fold could be re-derived.
	SupersededBy map[string]string `json:"superseded_by,omitempty"`
}

// CanonicalCompactionRecordV1 validates one record and returns it in canonical
// form. Both event-ID sets are required to be sorted and unique on the wire
// rather than sorted here, so that two encodings of the same record are the same
// bytes and a digest over them means something.
func CanonicalCompactionRecordV1(input CompactionRecordV1) (CompactionRecordV1, error) {
	out := input
	if out.Schema != SchemaCompactionRecordV1 {
		return CompactionRecordV1{}, fmt.Errorf("compaction record schema must be %s", SchemaCompactionRecordV1)
	}
	if err := validateRepositoryCoordinate(out.Repository); err != nil {
		return CompactionRecordV1{}, fmt.Errorf("repository: %w", err)
	}
	if !lowerHexID(out.RetentionPolicyEventID) {
		return CompactionRecordV1{}, fmt.Errorf("retention_policy_event_id must be a lowercase event ID")
	}
	if !lowerHexID(out.ProjectionDigest) {
		return CompactionRecordV1{}, fmt.Errorf("projection_digest must be a lowercase sha-256 digest")
	}
	if out.CompactedAt <= 0 {
		return CompactionRecordV1{}, fmt.Errorf("compacted_at must be positive")
	}
	if len(out.PrunedEvents) == 0 {
		return CompactionRecordV1{}, fmt.Errorf("compaction record must name at least one pruned event")
	}
	if len(out.PrunedEvents) > MaxCompactionPrunedEvents {
		return CompactionRecordV1{}, fmt.Errorf("compaction record must name at most %d pruned events", MaxCompactionPrunedEvents)
	}
	if !sortedUniqueHexIDs(out.PrunedEvents) {
		return CompactionRecordV1{}, fmt.Errorf("pruned_events must be sorted unique event IDs")
	}

	pruned := make(map[string]struct{}, len(out.PrunedEvents))
	for _, id := range out.PrunedEvents {
		pruned[id] = struct{}{}
	}

	hasEntityField := out.EntityFamily != "" || len(out.EntityTypes) > 0 || len(out.SupersededBy) > 0
	if hasEntityField {
		if out.EntityFamily != RetentionFamilyEntityRevision {
			return CompactionRecordV1{}, fmt.Errorf("compaction record entity family must be %s", RetentionFamilyEntityRevision)
		}
		if len(out.BasisCheckpoints) > 0 {
			return CompactionRecordV1{}, fmt.Errorf("compaction record entity-revision sweep must not declare basis checkpoints")
		}
		if len(out.EntityTypes) == 0 {
			return CompactionRecordV1{}, fmt.Errorf("compaction record entity_types must name at least one entity type")
		}
		for _, et := range out.EntityTypes {
			if !et.Valid() {
				return CompactionRecordV1{}, fmt.Errorf("compaction record entity type %q is not in the closed vocabulary", et)
			}
		}
		if len(out.SupersededBy) == 0 {
			return CompactionRecordV1{}, fmt.Errorf("compaction record superseded_by must be non-empty for entity-revision records")
		}
		for prunedID, winnerID := range out.SupersededBy {
			if !lowerHexID(prunedID) || !lowerHexID(winnerID) {
				return CompactionRecordV1{}, fmt.Errorf("compaction record superseded_by key and value must be lowercase event IDs")
			}
			if _, isPruned := pruned[prunedID]; !isPruned {
				return CompactionRecordV1{}, fmt.Errorf("compaction record superseded_by key %s is not in pruned_events", prunedID)
			}
			if _, isPruned := pruned[winnerID]; isPruned {
				return CompactionRecordV1{}, fmt.Errorf("compaction record superseded_by winner %s is also pruned", winnerID)
			}
		}
	} else {
		if len(out.BasisCheckpoints) == 0 {
			return CompactionRecordV1{}, fmt.Errorf("compaction record must cite at least one basis checkpoint")
		}
		if len(out.BasisCheckpoints) > MaxCompactionBasisCheckpoints {
			return CompactionRecordV1{}, fmt.Errorf("compaction record must cite at most %d basis checkpoints", MaxCompactionBasisCheckpoints)
		}
		if !sortedUniqueHexIDs(out.BasisCheckpoints) {
			return CompactionRecordV1{}, fmt.Errorf("basis_checkpoints must be sorted unique event IDs")
		}
		for _, checkpoint := range out.BasisCheckpoints {
			if _, collides := pruned[checkpoint]; collides {
				return CompactionRecordV1{}, fmt.Errorf("compaction record prunes basis checkpoint %s", checkpoint)
			}
		}
	}
	return out, nil
}

// ValidateCompactionRecord refuses a record that is not already canonical.
func ValidateCompactionRecord(payload CompactionRecordV1) error {
	canonical, err := CanonicalCompactionRecordV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("compaction record is not in canonical form")
	}
	return nil
}

// CanonicalCompactionRecordPayload decodes and canonicalizes the payload of a
// `retention/compact` operation, returning the canonical encoding the validator
// writes back onto the operation.
func CanonicalCompactionRecordPayload(operation *Operation) (CompactionRecordV1, json.RawMessage, error) {
	if operation == nil {
		return CompactionRecordV1{}, nil, fmt.Errorf("operation is required")
	}
	if operation.Domain != DomainRetention {
		return CompactionRecordV1{}, nil, fmt.Errorf("operation domain %q is not %q", operation.Domain, DomainRetention)
	}
	if operation.Op != OpRetentionCompact {
		return CompactionRecordV1{}, nil, fmt.Errorf("operation %q is not %q", operation.Op, OpRetentionCompact)
	}
	// A compaction record is about a repository, never a task. A task_id here
	// would suggest the record's authority is scoped to that task, which it is
	// not: the deletion set routinely spans every task a window admitted.
	if operation.TaskID != "" {
		return CompactionRecordV1{}, nil, fmt.Errorf("retention/compact must not name a task")
	}
	var payload CompactionRecordV1
	if err := strictFormulaDecode(operation.Value, &payload); err != nil {
		return CompactionRecordV1{}, nil, fmt.Errorf("decode compaction record: %w", err)
	}
	canonical, err := CanonicalCompactionRecordV1(payload)
	if err != nil {
		return CompactionRecordV1{}, nil, err
	}
	if canonical.Repository != operation.Repository {
		return CompactionRecordV1{}, nil, fmt.Errorf("compaction record repository does not match its operation")
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return CompactionRecordV1{}, nil, err
	}
	return canonical, encoded, nil
}

// DecodeCompactionRecord reads the payload of an already-validated operation.
func DecodeCompactionRecord(operation Operation) (CompactionRecordV1, error) {
	payload, _, err := CanonicalCompactionRecordPayload(&operation)
	return payload, err
}

// BuildCompactionRecordOperation assembles the operation envelope for one
// compaction record. Signing belongs to the caller, on the same terms as every
// other operation: the service never authors a statement that history was
// destroyed.
func BuildCompactionRecordOperation(record CompactionRecordV1, policy, policyEventID string) (Operation, error) {
	canonical, err := CanonicalCompactionRecordV1(record)
	if err != nil {
		return Operation{}, err
	}
	value, err := json.Marshal(canonical)
	if err != nil {
		return Operation{}, err
	}
	return Operation{
		Schema:        SchemaOperationV1,
		Domain:        DomainRetention,
		Op:            OpRetentionCompact,
		Repository:    canonical.Repository,
		Policy:        policy,
		PolicyEventID: policyEventID,
		Value:         value,
	}, nil
}

// CompactionRecordDigest is the stable identity of a record's content, used to
// compare two records without comparing their signatures.
func CompactionRecordDigest(payload CompactionRecordV1) (string, error) {
	canonical, err := CanonicalCompactionRecordV1(payload)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:]), nil
}
