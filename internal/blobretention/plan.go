package blobretention

import (
	"fmt"
	"sort"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type Candidate struct {
	Digest    string
	CitedBy   []string
	Signal    string
	RetiredAt int64
}

type Plan struct {
	Repository                  string
	RepositoryPolicy            string
	RepositoryPolicyEventID     string
	Generation                  string
	CorpusInputSetDigest        string
	Candidates                  []Candidate
	EvaluatedAt                 time.Time
	SkippedPartiallyRetired     int
	SkippedInGrace              int
	SkippedIncompleteProjection bool
	Truncated                   int
}

type citation struct {
	eventID    string
	createdAt  int64
	taskID     string
	expiresAt  int64
	pruned     bool
	taskPurged bool
}

type InputEvent struct {
	EventID    string
	CreatedAt  int64
	TaskID     string
	Payload    any
	Pruned     bool
	TaskPurged bool
}

var ErrNoRetentionPolicy = fmt.Errorf("no signed retention policy")
var ErrNoRelatedEvents = fmt.Errorf("no sweepable blobs found")

func PlanSweep(inputs []InputEvent, policy *protocol.RetentionPolicyV1, completeness indexstore.Completeness, generation string, corpusInputSetDigest string) (Plan, error) {
	plan := Plan{
		Generation:           generation,
		CorpusInputSetDigest: corpusInputSetDigest,
		EvaluatedAt:          time.Now().UTC(),
	}

	if completeness != indexstore.CompletenessComplete {
		plan.SkippedIncompleteProjection = true
		return plan, nil
	}

	if policy == nil {
		return plan, ErrNoRetentionPolicy
	}
	plan.Repository = policy.Repository
	plan.RepositoryPolicy = policy.Policy
	plan.RepositoryPolicyEventID = policy.PolicyEventID

	window, hasWindow := protocol.RetentionWindow(*policy, protocol.RetentionFamilyBlob)
	if !hasWindow {
		return plan, nil
	}

	cited := make(map[string][]citation)
	for _, input := range inputs {
		if input.EventID == "" {
			continue
		}
		if input.Payload == nil {
			continue
		}
		artifacts := citedArtifacts(input.Payload)
		for _, artifact := range artifacts {
			cited[artifact.digest] = append(cited[artifact.digest], citation{
				eventID:    input.EventID,
				createdAt:  input.CreatedAt,
				taskID:     input.TaskID,
				expiresAt:  artifact.expiresAt,
				pruned:     input.Pruned,
				taskPurged: input.TaskPurged,
			})
		}
	}

	now := time.Now().UTC()
	boundary := now.Add(-time.Duration(window.RetainDays) * 24 * time.Hour).Unix()
	graceBoundary := now.Add(-time.Duration(protocol.MinBlobSweepGraceSeconds) * time.Second).Unix()

	candidates := make([]Candidate, 0, len(cited))
	skippedPartially := 0
	skippedGrace := 0

	for digest, citations := range cited {
		if len(citations) == 0 {
			continue
		}
		sort.Slice(citations, func(i, j int) bool { return citations[i].eventID < citations[j].eventID })

		allPruned := true
		allPurged := true
		allExpired := len(citations) > 0
		liveCount := 0
		for _, c := range citations {
			if !c.pruned {
				allPruned = false
				liveCount++
				if c.expiresAt == 0 || c.expiresAt > now.Unix() {
					allExpired = false
				}
			}
			if !c.taskPurged {
				allPurged = false
			}
		}

		if liveCount > 0 && !allExpired && !allPurged {
			skippedPartially++
			continue
		}

		var signal string
		switch {
		case allPurged:
			signal = "purged"
		case liveCount > 0 && allExpired:
			signal = "expired"
		case allPruned:
			signal = "orphaned"
		default:
			skippedPartially++
			continue
		}

		citedBy := make([]string, len(citations))
		youngest := int64(0)
		maxExpiresAt := int64(0)
		for i, c := range citations {
			citedBy[i] = c.eventID
			if c.createdAt > youngest {
				youngest = c.createdAt
			}
			if c.expiresAt > maxExpiresAt {
				maxExpiresAt = c.expiresAt
			}
		}

		if youngest > boundary {
			continue
		}

		var retiredAt int64
		switch signal {
		case "purged", "orphaned":
			retiredAt = youngest
		case "expired":
			retiredAt = maxExpiresAt
		}

		if retiredAt > graceBoundary {
			skippedGrace++
			continue
		}

		candidates = append(candidates, Candidate{
			Digest:    digest,
			CitedBy:   citedBy,
			Signal:    signal,
			RetiredAt: retiredAt,
		})
	}

	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].RetiredAt != candidates[j].RetiredAt {
			return candidates[i].RetiredAt < candidates[j].RetiredAt
		}
		return candidates[i].Digest < candidates[j].Digest
	})

	plan.SkippedPartiallyRetired = skippedPartially
	plan.SkippedInGrace = skippedGrace

	if len(candidates) > protocol.MaxSweptBlobs {
		plan.Truncated = len(candidates) - protocol.MaxSweptBlobs
		candidates = candidates[:protocol.MaxSweptBlobs]
	}
	plan.Candidates = candidates
	if len(plan.Candidates) == 0 {
		return plan, ErrNoRelatedEvents
	}
	return plan, nil
}
