package developmentautomation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/chebizarro/nostrig/internal/integrationsdk"
	"github.com/chebizarro/nostrig/internal/reconcile"
)

type LogicalKey = integrationsdk.LogicalKey
type ObservationOrigin = integrationsdk.ObservationOrigin

func LogicalCommitKey(binding, commitSHA string) LogicalKey {
	return logicalKey("commit", strings.TrimSpace(binding), strings.ToLower(strings.TrimSpace(commitSHA)))
}

func LogicalMergeKey(binding string, prNumber int64, mergeSHA string) LogicalKey {
	return logicalKey("merge", strings.TrimSpace(binding), strconv.FormatInt(prNumber, 10), strings.ToLower(strings.TrimSpace(mergeSHA)))
}

func logicalKey(parts ...string) LogicalKey {
	h := sha256.New()
	for _, part := range parts {
		_, _ = fmt.Fprintf(h, "%d:", len(part))
		_, _ = h.Write([]byte(part))
	}
	return LogicalKey(parts[0] + ":" + hex.EncodeToString(h.Sum(nil)))
}

func validateLogicalCommit(binding, sha string) error {
	if strings.TrimSpace(binding) == "" {
		return errors.New("repository binding is required")
	}
	sha = strings.TrimSpace(sha)
	if len(sha) < 7 {
		return errors.New("commit SHA is required")
	}
	for _, r := range sha {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
			return errors.New("commit SHA must be hexadecimal")
		}
	}
	return nil
}

// observationRevision uses the repository reconciliation vocabulary rather
// than defining a second origin-revision encoding.
func observationRevision(value any) (string, json.RawMessage, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", nil, err
	}
	return reconcile.OriginRevision(value), raw, nil
}

func newerOrigin(createdA int64, idA string, createdB int64, idB string) bool {
	return reconcile.CompareOriginRevision(createdA, idA, createdB, idB) > 0
}

func mergeObservations(left, right Observation) (Observation, error) {
	if left.LogicalKey != right.LogicalKey {
		return Observation{}, errors.New("cannot merge different logical observations")
	}
	var a, b LandingObservation
	if err := json.Unmarshal(left.Payload, &a); err != nil {
		return Observation{}, err
	}
	if err := json.Unmarshal(right.Payload, &b); err != nil {
		return Observation{}, err
	}
	if a.RepositoryBinding != b.RepositoryBinding || a.CommitSHA != b.CommitSHA || a.Repository != "" && b.Repository != "" && a.Repository != b.Repository {
		return Observation{}, errors.New("logical observation payload identity mismatch")
	}
	if a.Repository == "" {
		a.Repository = b.Repository
	}
	if a.Provider == "" || b.Provider == "gitea" {
		a.Provider = b.Provider
	}
	if a.DefaultBranch == "" {
		a.DefaultBranch = b.DefaultBranch
	} else if b.DefaultBranch != "" && a.DefaultBranch != b.DefaultBranch {
		return Observation{}, errors.New("logical observation default branch mismatch")
	}
	a.DefaultBranchLanded = a.DefaultBranchLanded || b.DefaultBranchLanded
	if a.CommitMessage == "" {
		a.CommitMessage = b.CommitMessage
	}
	if b.PullRequest != nil && b.PullRequest.Deleted {
		if a.PullRequest == nil || a.PullRequest.Provider == "" || a.PullRequest.Provider == b.PullRequest.Provider {
			a.PullRequest = b.PullRequest
		}
	} else {
		if a.PullRequest != nil && b.PullRequest != nil && a.PullRequest.HeadBranch != "" && b.PullRequest.HeadBranch != "" && a.PullRequest.HeadBranch != b.PullRequest.HeadBranch {
			return Observation{}, errors.New("logical observation pull-request branch collision")
		}
		if b.PullRequest != nil && (a.PullRequest == nil || a.PullRequest.Deleted || b.PullRequest.UpdatedAt.After(a.PullRequest.UpdatedAt)) {
			a.PullRequest = b.PullRequest
		}
	}
	statusByKey := map[string]ForgeCommitStatus{}
	for _, status := range a.Statuses {
		statusByKey[status.Context+"\x00"+strconv.FormatInt(status.ID, 10)] = status
	}
	for _, status := range b.Statuses {
		k := status.Context + "\x00" + strconv.FormatInt(status.ID, 10)
		old, ok := statusByKey[k]
		if !ok || status.UpdatedAt.After(old.UpdatedAt) {
			statusByKey[k] = status
		}
	}
	a.Statuses = a.Statuses[:0]
	for _, status := range statusByKey {
		a.Statuses = append(a.Statuses, status)
	}
	sort.Slice(a.Statuses, func(i, j int) bool {
		if a.Statuses[i].Context != a.Statuses[j].Context {
			return a.Statuses[i].Context < a.Statuses[j].Context
		}
		return a.Statuses[i].ID < a.Statuses[j].ID
	})
	ciByContent := map[string]CIObservation{}
	for _, value := range append(append([]CIObservation(nil), a.CI...), b.CI...) {
		raw, _ := json.Marshal(value)
		key := value.Context + "\x00" + value.Provider + "\x00" + value.ProviderRevision + "\x00" + string(raw)
		ciByContent[key] = value
	}
	a.CI = a.CI[:0]
	for _, value := range ciByContent {
		a.CI = append(a.CI, value)
	}
	sortCIObservations(a.CI)
	if b.NIP34 != nil {
		if a.NIP34 != nil && a.NIP34.AssociationTrusted && b.NIP34.AssociationTrusted && (a.NIP34.Body != b.NIP34.Body || a.NIP34.BranchName != b.NIP34.BranchName) {
			a.NIP34.AssociationCollision = true
		}
		fresh := a.NIP34 == nil || a.NIP34.ObservedAt.IsZero() || !b.NIP34.ObservedAt.Before(a.NIP34.ObservedAt)
		if a.NIP34 == nil {
			a.NIP34 = &NIP34Landing{}
		}
		if b.NIP34.RootEventID != "" && (fresh || a.NIP34.RootEventID == "") {
			a.NIP34.RootEventID = b.NIP34.RootEventID
		}
		if b.NIP34.StatusEventID != "" && (fresh || a.NIP34.StatusEventID == "") {
			a.NIP34.StatusEventID = b.NIP34.StatusEventID
		}
		if b.NIP34.StateEventID != "" && (fresh || a.NIP34.StateEventID == "") {
			a.NIP34.StateEventID = b.NIP34.StateEventID
		}
		if b.NIP34.AssociationTrusted && b.NIP34.Body != "" && (fresh || a.NIP34.Body == "") {
			a.NIP34.Body = b.NIP34.Body
		}
		if b.NIP34.AssociationTrusted && b.NIP34.BranchName != "" && (fresh || a.NIP34.BranchName == "") {
			a.NIP34.BranchName = b.NIP34.BranchName
		}
		a.NIP34.PullRequest = a.NIP34.PullRequest || b.NIP34.PullRequest
		a.NIP34.Merged = a.NIP34.Merged || b.NIP34.Merged
		a.NIP34.AssociationTrusted = a.NIP34.AssociationTrusted || b.NIP34.AssociationTrusted
		a.NIP34.AssociationCollision = a.NIP34.AssociationCollision || b.NIP34.AssociationCollision
		if fresh && !b.NIP34.ObservedAt.IsZero() {
			a.NIP34.ObservedAt = b.NIP34.ObservedAt
		}
	}
	revision, payload, err := observationRevision(a)
	if err != nil {
		return Observation{}, err
	}
	left.Payload = payload
	left.Reference.Revision = revision
	left.Reference.Digest = revision
	left.Origins = dedupeOrigins(append(left.Origins, right.Origins...))
	if right.ObservedAt.After(left.ObservedAt) {
		left.ObservedAt = right.ObservedAt
	}
	return left, nil
}
