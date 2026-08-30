package materializer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
)

// ExportReplayBasis returns a deterministic exact-replay companion paired to
// the materializer's current canonical checkpoint.
func (m *TaskMaterializer) ExportReplayBasis() (ReplayBasis, error) {
	if m == nil {
		return ReplayBasis{}, materializerError(CodeInvalidEvent, "materializer is nil")
	}
	if m.boundedRestore {
		return ReplayBasis{}, materializerError(CodeMissingSeedProvenance, "checkpoint-only state cannot export an exact replay basis")
	}
	checkpoint, err := m.Snapshot()
	if err != nil {
		return ReplayBasis{}, err
	}
	basis := ReplayBasis{
		Version: ReplayBasisVersion, Coordinate: m.coordinate,
		CheckpointFrontier:    append([]string(nil), checkpoint.Frontier...),
		CheckpointDigest:      checkpoint.FrontierDigest,
		CompatibilityRevision: checkpoint.CompatibilityRevision,
	}
	basis.Nodes = make([]ReplayNode, 0, len(m.nodes))
	for _, node := range m.nodes {
		basis.Nodes = append(basis.Nodes, ReplayNode{Context: cloneContext(node.context), Fingerprint: node.fingerprint})
	}
	sort.Slice(basis.Nodes, func(i, j int) bool {
		return compareVersion(versionRef(basis.Nodes[i].Context), versionRef(basis.Nodes[j].Context)) < 0
	})
	pending := make([]*pendingRecord, 0, len(m.pending))
	for _, record := range m.pending {
		pending = append(pending, record)
	}
	sortPending(pending)
	for _, record := range pending {
		raw, marshalErr := json.Marshal(record.event)
		if marshalErr != nil {
			return ReplayBasis{}, materializerError(CodeInvalidValue, fmt.Sprintf("encode pending event: %v", marshalErr))
		}
		basis.Pending = append(basis.Pending, ReplayPending{
			Event: raw, Context: cloneContext(record.context),
			Authorization: cloneAuthorization(record.authority), Fingerprint: record.fingerprint,
		})
	}
	rejectedIDs := make([]string, 0, len(m.rejected))
	for eventID := range m.rejected {
		rejectedIDs = append(rejectedIDs, eventID)
	}
	sort.Strings(rejectedIDs)
	for _, eventID := range rejectedIDs {
		record := m.rejected[eventID]
		basis.Rejected = append(basis.Rejected, ReplayRejected{EventID: eventID, Fingerprint: record.fingerprint, Rejection: record.rejection})
	}
	basis.Digest, err = replayBasisDigest(basis)
	if err != nil {
		return ReplayBasis{}, materializerError(CodeInvalidValue, err.Error())
	}
	return basis, nil
}

func replayBasisDigest(basis ReplayBasis) (string, error) {
	basis.Digest = ""
	raw, err := json.Marshal(basis)
	if err != nil {
		return "", fmt.Errorf("encode replay basis: %w", err)
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}
