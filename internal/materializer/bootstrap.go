package materializer

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// RestoreTask validates an authorized kind-30911 checkpoint and restores either
// exact reducer provenance (with basis) or a bounded checkpoint-only seed.
func RestoreTask(config Config, checkpointEvent *gonostr.Event, basis *ReplayBasis, authority AuthorizationDecision) (*TaskMaterializer, error) {
	checkpoint, err := protocol.ValidateTaskCheckpointEvent(checkpointEvent)
	if err != nil {
		return nil, materializerError(CodeInvalidEvent, fmt.Sprintf("validate checkpoint: %v", err))
	}
	if checkpointEvent.ID.Hex() == strings.Repeat("0", 64) || checkpointEvent.PubKey.Hex() == strings.Repeat("0", 64) {
		return nil, materializerError(CodeInvalidEvent, "verified checkpoint ID and signer are required")
	}
	if rejection := validateAuthorization(&protocol.Operation{Op: protocol.OpFieldSet}, authority); rejection != nil {
		return nil, materializerError(rejection.Code, rejection.Message)
	}
	if checkpoint.ProtocolVersion != config.ProtocolVersion || checkpoint.MaterializerVersion != config.MaterializerVersion {
		return nil, materializerError(CodeInvalidValue, "checkpoint versions do not match materializer config")
	}
	coordinate := TaskCoordinate{Repository: checkpoint.Repository, TaskID: checkpoint.Task.ID}
	m, err := NewTask(coordinate, config)
	if err != nil {
		return nil, err
	}
	m.basePolicy, m.basePolicyID = checkpoint.Policy, checkpoint.PolicyEventID
	if basis == nil {
		return restoreCheckpointOnly(m, checkpoint)
	}
	if err := validateReplayBasis(*basis, checkpoint); err != nil {
		return nil, err
	}
	if err := restoreExactBasis(m, *basis); err != nil {
		return nil, err
	}
	checkpointCount := int32(0)
	if checkpoint.Task.CommentCount != nil {
		checkpointCount = *checkpoint.Task.CommentCount
	}
	derivedCount := liveCommentCount(m.comments)
	if checkpointCount < derivedCount {
		return nil, materializerError(CodeInvalidValue, "replay basis derives more live comments than its paired checkpoint")
	}
	m.legacyCommentBaseline = checkpointCount - derivedCount
	rebuilt, err := m.Snapshot()
	if err != nil {
		return nil, err
	}
	want, _ := json.Marshal(checkpoint)
	got, _ := json.Marshal(rebuilt)
	if !bytes.Equal(got, want) {
		return nil, materializerError(CodeInvalidValue, "replay basis does not reconstruct its paired checkpoint")
	}
	return m, nil
}

func restoreCheckpointOnly(m *TaskMaterializer, checkpoint *protocol.TaskCheckpointV3) (*TaskMaterializer, error) {
	base, err := cloneTaskState(checkpoint.Task)
	if err != nil {
		return nil, materializerError(CodeInvalidValue, err.Error())
	}
	// Checkpoint-only legacy seeds may carry only the V2 epic mirror. Promote it
	// once into the authoritative scalar, then keep the compatibility mirror in
	// lockstep. Exact replay bases retain their historical operation semantics.
	if base.ParentID == "" {
		base.ParentID = base.Epic
	}
	base.Epic = base.ParentID
	m.baseTask = &base
	if checkpoint.Task.CommentCount != nil {
		m.legacyCommentBaseline = *checkpoint.Task.CommentCount
	}
	m.baseConflicts = cloneProtocolConflicts(checkpoint.Conflicts)
	m.frontier = append([]string(nil), checkpoint.Frontier...)
	m.seedAnchors = make(map[string]struct{}, len(checkpoint.Frontier))
	for _, eventID := range checkpoint.Frontier {
		m.seedAnchors[eventID] = struct{}{}
	}
	m.boundedRestore = true
	return m, nil
}

func validateReplayBasis(basis ReplayBasis, checkpoint *protocol.TaskCheckpointV3) error {
	if basis.Version != ReplayBasisVersion {
		return materializerError(CodeInvalidValue, fmt.Sprintf("unsupported replay basis version %q", basis.Version))
	}
	digest, err := replayBasisDigest(basis)
	if err != nil {
		return materializerError(CodeInvalidValue, err.Error())
	}
	if basis.Digest == "" || digest != basis.Digest {
		return materializerError(CodeInvalidValue, "replay basis digest mismatch")
	}
	if basis.Coordinate.Repository != checkpoint.Repository || basis.Coordinate.TaskID != checkpoint.Task.ID {
		return materializerError(CodeCoordinateMismatch, "replay basis coordinate does not match checkpoint")
	}
	if !reflect.DeepEqual(basis.CheckpointFrontier, checkpoint.Frontier) ||
		basis.CheckpointDigest != checkpoint.FrontierDigest ||
		basis.CheckpointDigest != protocol.FrontierDigest(basis.CheckpointFrontier) {
		return materializerError(CodeInvalidValue, "replay basis frontier does not match checkpoint")
	}
	if basis.CompatibilityRevision != checkpoint.CompatibilityRevision {
		return materializerError(CodeInvalidValue, "replay basis compatibility revision does not match checkpoint")
	}
	for i := 1; i < len(basis.Nodes); i++ {
		if compareVersion(versionRef(basis.Nodes[i-1].Context), versionRef(basis.Nodes[i].Context)) > 0 {
			return materializerError(CodeInvalidValue, "replay basis nodes are not canonically sorted")
		}
	}
	for i := 1; i < len(basis.Rejected); i++ {
		if basis.Rejected[i-1].EventID >= basis.Rejected[i].EventID {
			return materializerError(CodeInvalidValue, "replay basis rejections are not canonically sorted")
		}
	}
	return nil
}

func restoreExactBasis(m *TaskMaterializer, basis ReplayBasis) error {
	remaining := make(map[string]ReplayNode, len(basis.Nodes))
	for _, record := range basis.Nodes {
		if err := validateReplayNode(record, m.coordinate); err != nil {
			return err
		}
		if _, duplicate := remaining[record.Context.EventID]; duplicate {
			return materializerError(CodeInvalidValue, "duplicate replay node "+record.Context.EventID)
		}
		remaining[record.Context.EventID] = record
	}
	for len(remaining) != 0 {
		ready := make([]ReplayNode, 0)
		for _, record := range remaining {
			if len(m.missingReferences(record.Context.Operation)) == 0 {
				ready = append(ready, record)
			}
		}
		if len(ready) == 0 {
			return materializerError(CodeInvalidCausalReference, "replay basis contains missing references or a causal cycle")
		}
		sort.Slice(ready, func(i, j int) bool {
			return compareVersion(versionRef(ready[i].Context), versionRef(ready[j].Context)) < 0
		})
		for _, record := range ready {
			if rejection := m.applyPrepared(record.Context, record.Fingerprint, AuthorizationDecision{}, true); rejection != nil {
				return materializerError(rejection.Code, fmt.Sprintf("restore operation %s: %s", record.Context.EventID, rejection.Message))
			}
			delete(remaining, record.Context.EventID)
		}
	}
	if !reflect.DeepEqual(m.frontier, basis.CheckpointFrontier) {
		return materializerError(CodeInvalidValue, "reconstructed frontier does not match replay basis")
	}
	for _, record := range basis.Rejected {
		if !validEventHex(record.EventID) || record.Rejection.Code == "" {
			return materializerError(CodeInvalidValue, "malformed replay rejection")
		}
		if _, exists := m.nodes[record.EventID]; exists {
			return materializerError(CodeEventIDCollision, "rejected event duplicates an applied replay node")
		}
		m.rejected[record.EventID] = rejectedRecord{fingerprint: record.Fingerprint, rejection: record.Rejection}
	}
	for _, record := range basis.Pending {
		var event gonostr.Event
		if err := json.Unmarshal(record.Event, &event); err != nil {
			return materializerError(CodeInvalidEvent, fmt.Sprintf("decode pending replay event: %v", err))
		}
		fingerprint, err := eventFingerprint(&event)
		if err != nil || fingerprint != record.Fingerprint || event.ID.Hex() != record.Context.EventID {
			return materializerError(CodeInvalidEvent, "pending replay event does not match its context/fingerprint")
		}
		if _, exists := m.nodes[record.Context.EventID]; exists || m.pending[record.Context.EventID] != nil {
			return materializerError(CodeEventIDCollision, "pending replay event duplicates another record")
		}
		m.pending[record.Context.EventID] = &pendingRecord{
			event: cloneEvent(&event), context: cloneContext(record.Context),
			authority: cloneAuthorization(record.Authorization), fingerprint: record.Fingerprint,
		}
	}
	return nil
}

func validateReplayNode(record ReplayNode, coordinate TaskCoordinate) error {
	context := record.Context
	if !validEventHex(context.EventID) || !validEventHex(context.Signer) || !validEventHex(record.Fingerprint) {
		return materializerError(CodeInvalidValue, "replay node identity/fingerprint is malformed")
	}
	operation := context.Operation
	if !operation.Op.Valid() || (operation.Domain != protocol.DomainTask && operation.Domain != protocol.DomainComment && operation.Domain != protocol.DomainGate) {
		return materializerError(CodeWrongMaterializerScope, "replay node has unsupported operation scope")
	}
	if operation.Repository != coordinate.Repository || operation.TaskID != coordinate.TaskID {
		return materializerError(CodeCoordinateMismatch, "replay node coordinate mismatch")
	}
	if !sort.StringsAreSorted(operation.Parents) {
		return materializerError(CodeInvalidCausalReference, "replay node parents are not sorted")
	}
	return nil
}

func validEventHex(value string) bool {
	if len(value) != 64 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func cloneProtocolConflicts(input []protocol.FieldConflict) []protocol.FieldConflict {
	if len(input) == 0 {
		return nil
	}
	output := make([]protocol.FieldConflict, len(input))
	copy(output, input)
	for i := range output {
		output[i].WinnerValue = cloneRaw(input[i].WinnerValue)
		output[i].LoserValue = cloneRaw(input[i].LoserValue)
	}
	return output
}
