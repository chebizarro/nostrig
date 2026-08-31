package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

var ErrEpicEvidenceIncomplete = errors.New("epic hierarchy evidence incomplete")

type EpicCloseRequest struct {
	Repository                 string `json:"repository"`
	EpicTaskID                 string `json:"epic_task_id"`
	ExpectedGeneration         string `json:"expected_generation"`
	ExpectedHierarchyDigest    string `json:"expected_hierarchy_digest"`
	ExpectedProjectionRevision string `json:"expected_projection_revision"`
}

type EpicCloseEligibilityService interface {
	RecheckEpicClose(context.Context, EpicCloseRequest) (indexer.EpicEligibilityResult, error)
}

// IndexStoreEpicCloseService re-evaluates close eligibility from the active
// indexed generation immediately before the protected close compiler runs.
type IndexStoreEpicCloseService struct{ Store indexstore.Store }

func (s IndexStoreEpicCloseService) RecheckEpicClose(ctx context.Context, request EpicCloseRequest) (indexer.EpicEligibilityResult, error) {
	request.Repository = strings.TrimSpace(request.Repository)
	request.EpicTaskID = strings.TrimPrefix(strings.TrimSpace(request.EpicTaskID), "task:")
	request.ExpectedGeneration = strings.TrimSpace(request.ExpectedGeneration)
	request.ExpectedHierarchyDigest = strings.TrimSpace(request.ExpectedHierarchyDigest)
	request.ExpectedProjectionRevision = strings.TrimSpace(request.ExpectedProjectionRevision)
	if s.Store == nil || request.Repository == "" || request.EpicTaskID == "" || request.ExpectedGeneration == "" ||
		request.ExpectedHierarchyDigest == "" || request.ExpectedProjectionRevision == "" {
		return indexer.EpicEligibilityResult{}, fmt.Errorf("epic close store and exact hierarchy proof are required")
	}
	result, err := indexer.ReadEpicCloseEligibility(ctx, s.Store, indexer.EpicEligibilityQuery{
		Repository: request.Repository, RootTaskID: request.EpicTaskID,
	})
	if err != nil {
		return indexer.EpicEligibilityResult{}, err
	}
	if !result.Evidence.Authoritative {
		return result, fmt.Errorf("%w: coverage=%s completeness=%s", ErrEpicEvidenceIncomplete, result.Evidence.CoverageState, result.Evidence.Completeness)
	}
	if result.GenerationID != request.ExpectedGeneration {
		return result, &ConflictError{Resource: "epic", Reason: "generation_stale", ExpectedEventID: request.ExpectedGeneration, ActualEventID: result.GenerationID}
	}
	if result.Proof.HierarchyDigest != request.ExpectedHierarchyDigest {
		return result, &ConflictError{Resource: "epic", Reason: "hierarchy_stale", ExpectedEventID: request.ExpectedHierarchyDigest, ActualEventID: result.Proof.HierarchyDigest}
	}
	if result.Root.ProjectionRevision != request.ExpectedProjectionRevision {
		return result, &ConflictError{Resource: "epic", Reason: "projection_stale", ExpectedEventID: request.ExpectedProjectionRevision, ActualEventID: result.Root.ProjectionRevision}
	}
	if !result.Eligible {
		return result, fmt.Errorf("epic %s is not close eligible: %s", request.EpicTaskID, eligibilityReasonSummary(result.Reasons))
	}
	if strings.TrimSpace(result.Root.CompatibilityRevision) == "" {
		return result, fmt.Errorf("%w: epic compatibility revision is unavailable", ErrEpicEvidenceIncomplete)
	}
	return result, nil
}

func (h *Handler) prepareEpicCloseIntent(ctx context.Context, event *gonostr.Event, request cascontextvm.Request, params map[string]any, now time.Time) (*PreparedIntent, error) {
	if h == nil || h.EpicClose == nil {
		return nil, fmt.Errorf("epic close eligibility service is unavailable")
	}
	caller := event.PubKey.Hex()
	if err := h.authorize(ctx, event, request.Method, params, caller, now.UTC()); err != nil {
		return nil, err
	}
	repository := stringParam(params, "repo_addr")
	epicID := strings.TrimPrefix(taskResourceID(params), "task:")
	if err := h.authorizeRepo(ctx, ResourceTask, epicID, repository); err != nil {
		return nil, err
	}
	eligibility, err := h.EpicClose.RecheckEpicClose(ctx, EpicCloseRequest{
		Repository: repository, EpicTaskID: epicID,
		ExpectedGeneration:         stringParam(params, "expected_generation"),
		ExpectedHierarchyDigest:    stringParam(params, "expected_hierarchy_digest"),
		ExpectedProjectionRevision: stringParam(params, "expected_projection_revision"),
	})
	if err != nil {
		return nil, err
	}
	closeParams := map[string]any{
		"repo_addr": repository, "task_id": epicID, "base_event_id": eligibility.Root.CompatibilityRevision,
	}
	if value := stringParam(params, "close_reason"); value != "" {
		closeParams["close_reason"] = value
	}
	if values := cleanStrings(paramList(params, "acceptance_evidence_ids")); len(values) != 0 {
		closeParams["acceptance_evidence_ids"] = values
	}
	closeParamsJSON, err := json.Marshal(closeParams)
	if err != nil {
		return nil, err
	}
	closeRequest := request
	closeRequest.Method = "task/close"
	closeRequest.Params = closeParamsJSON
	closeContent, err := json.Marshal(closeRequest)
	if err != nil {
		return nil, err
	}
	closeEvent := cloneNostrEvent(*event)
	closeEvent.Content = string(closeContent)
	prepared, err := h.PrepareIntent(ctx, &closeEvent, now.UTC())
	if err != nil {
		return nil, err
	}
	var result map[string]any
	if err := json.Unmarshal(prepared.LegacyResult, &result); err != nil {
		return nil, fmt.Errorf("decode protected close result: %w", err)
	}
	result["eligibility"] = eligibility
	enriched, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	prepared.Command = cloneNostrEvent(*event)
	prepared.Request = request
	prepared.LegacyResult = append(json.RawMessage(nil), enriched...)
	if prepared.Bundle != nil {
		prepared.Bundle.LegacyResult = append(json.RawMessage(nil), enriched...)
	}
	for _, bundle := range prepared.Bundles {
		if bundle != nil {
			bundle.LegacyResult = append(json.RawMessage(nil), enriched...)
		}
	}
	return prepared, nil
}

func eligibilityReasonSummary(reasons []indexer.EpicEligibilityReason) string {
	parts := make([]string, 0, len(reasons))
	for _, reason := range reasons {
		parts = append(parts, string(reason.Code)+":"+reason.TaskID)
	}
	return strings.Join(parts, ",")
}
