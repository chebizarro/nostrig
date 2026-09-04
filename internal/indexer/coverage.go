package indexer

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

// RepositoryCoverage is the evidence-qualified aggregate plus its source facts.
type RepositoryCoverage struct {
	Repository string                   `json:"repository"`
	State      indexstore.Completeness  `json:"state"`
	Reason     indexstore.ReasonCode    `json:"reason,omitempty"`
	Records    []indexstore.Coverage    `json:"records"`
	OpenGaps   []indexstore.CoverageGap `json:"open_gaps"`
}

// Coverage returns per-relay evidence and the conservative repository aggregate.
func (i *Indexer) Coverage(ctx context.Context, repository string) (RepositoryCoverage, error) {
	result := RepositoryCoverage{Repository: repository, State: indexstore.CompletenessStale}
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		result.Records, err = tx.Coverage(ctx, repository)
		if err != nil {
			return err
		}
		result.OpenGaps, err = tx.OpenGaps(ctx, repository)
		return err
	})
	if err != nil {
		return RepositoryCoverage{}, err
	}
	result.State, result.Reason = indexstore.AggregateCoverage(result.Records, result.OpenGaps)
	return result, nil
}

func coverageRank(value indexstore.Completeness) int {
	switch value {
	case indexstore.CompletenessBoundedIncomplete:
		return 4
	case indexstore.CompletenessPendingParents:
		return 3
	case indexstore.CompletenessStale:
		return 2
	case indexstore.CompletenessComplete:
		return 1
	default:
		return 4
	}
}

func semanticCoverage(gaps []indexstore.CoverageGap, key indexstore.CursorKey) (indexstore.Completeness, indexstore.ReasonCode) {
	state := indexstore.CompletenessComplete
	var reason indexstore.ReasonCode
	for _, gap := range gaps {
		if gap.Key.Repository != key.Repository || strings.HasPrefix(gap.ID, "scan-gap:") {
			continue
		}
		candidate := indexstore.CompletenessBoundedIncomplete
		if gap.Reason == indexstore.ReasonMissingParent {
			candidate = indexstore.CompletenessPendingParents
		}
		if coverageRank(candidate) > coverageRank(state) {
			state, reason = candidate, gap.Reason
		}
	}
	return state, reason
}

func sourceCursorKey(source SourceEnvelope, repository string) indexstore.CursorKey {
	return indexstore.CursorKey{
		Repository: repository, Relay: source.Relay, Stream: sourceStream(source), FilterDigest: source.FilterDigest,
	}
}

func eventGapID(eventID, kind string) string {
	return "event-gap:" + indexstore.DigestBytes([]byte(kind+"\n"+eventID))
}

func taskGapID(key indexstore.TaskKey, kind string) string {
	return "task-gap:" + indexstore.DigestBytes([]byte(kind+"\n"+key.Repository+"\n"+key.TaskID))
}

func eventGap(eventID, kind, repository string, source SourceEnvelope, reason indexstore.ReasonCode, message string) indexstore.CoverageGap {
	details, _ := json.Marshal(struct {
		EventID string `json:"event_id"`
		Message string `json:"message,omitempty"`
	}{eventID, message})
	return indexstore.CoverageGap{
		ID:     eventGapID(eventID, kind),
		Key:    sourceCursorKey(source, repository),
		Reason: reason, DetailsJSON: details, ScanGeneration: source.ScanGeneration, OpenedAt: receivedAt(source),
	}
}

func intakeGapID(subject, kind string) string {
	return "intake-gap:" + indexstore.DigestBytes([]byte(kind+"\n"+subject))
}

// intakeGap records that a retained intake input has not yet been folded into
// the projection that explains it.
//
// Retaining an input and deriving from it are two transactions -- the fold has
// to read the corpus the input is now part of -- so a process that stops
// between them leaves a signed request or decision stored with a projection
// that predates it. The gap is opened with the first transaction and closed
// after the second, which turns an invisible staleness into an open question a
// reader is told about and a refresh can answer.
func intakeGap(subject, kind, repository string, source SourceEnvelope, reason indexstore.ReasonCode, message string) indexstore.CoverageGap {
	details, _ := json.Marshal(struct {
		Subject string `json:"intake_subject"`
		Message string `json:"message,omitempty"`
	}{subject, message})
	return indexstore.CoverageGap{
		ID: intakeGapID(subject, kind), Key: sourceCursorKey(source, repository),
		Reason: reason, DetailsJSON: details, ScanGeneration: source.ScanGeneration, OpenedAt: receivedAt(source),
	}
}

func taskGap(key indexstore.TaskKey, kind string, source SourceEnvelope, reason indexstore.ReasonCode, message string) indexstore.CoverageGap {
	details, _ := json.Marshal(struct {
		Task    indexstore.TaskKey `json:"task"`
		Message string             `json:"message,omitempty"`
	}{key, message})
	return indexstore.CoverageGap{
		ID: taskGapID(key, kind), Key: sourceCursorKey(source, key.Repository),
		Reason: reason, DetailsJSON: details, ScanGeneration: source.ScanGeneration, OpenedAt: receivedAt(source),
	}
}

func scanGap(key indexstore.CursorKey, generation string, reason indexstore.ReasonCode, message string) indexstore.CoverageGap {
	details, _ := json.Marshal(struct {
		Message string `json:"message,omitempty"`
	}{message})
	return indexstore.CoverageGap{
		ID:  "scan-gap:" + indexstore.DigestBytes([]byte(fmt.Sprintf("%s\n%s\n%s\n%s\n%s", key.Repository, key.Relay, key.Stream, key.FilterDigest, generation))),
		Key: key, Reason: reason, DetailsJSON: details, ScanGeneration: generation, OpenedAt: time.Now().UTC(),
	}
}
