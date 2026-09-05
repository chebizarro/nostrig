package developmentautomation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/integrationsdk"
)

type BoundForgeWriter struct {
	Provider          string
	RepositoryBinding string
	Writer            ForgeWriter
}

func (w *Watcher) runForgeWrites(ctx context.Context, now time.Time) error {
	if len(w.ForgeWriters) == 0 {
		return nil
	}
	actions, err := w.Store.ListActions(ctx)
	if err != nil {
		return err
	}
	observations, err := w.Store.AllObservations(ctx)
	if err != nil {
		return err
	}
	for _, action := range actions {
		if action.State != ActionMaterialized || action.MaterializedEventID == "" || (action.Action.Method != "task/close" && action.Action.Method != "task/update") {
			continue
		}
		observation, ok := forgeActionObservation(action.Action.Source, observations)
		if !ok {
			continue
		}
		var landing LandingObservation
		if json.Unmarshal(observation.Payload, &landing) != nil || landing.PullRequest == nil || landing.PullRequest.Deleted || !landing.PullRequest.Merged {
			continue
		}
		provider := strings.TrimSpace(landing.PullRequest.Provider)
		if provider == "" {
			provider = strings.TrimSpace(landing.Provider)
		}
		writer := w.forgeWriter(provider, landing.RepositoryBinding)
		if writer == nil {
			continue
		}
		taskID, ok := action.Action.Params["task_id"].(string)
		taskID = strings.TrimSpace(taskID)
		if !ok || taskID == "" {
			continue
		}
		base := integrationsdk.ForgeWritePayload{TaskID: taskID, OperationID: action.MaterializedEventID}
		if strings.HasPrefix(action.Action.ActionKey, "magic:") {
			comment := base
			comment.Kind = integrationsdk.ForgeWriteComment
			comment.Number = landing.PullRequest.Number
			if err := w.ensureForgeWrite(ctx, action, provider, landing.RepositoryBinding, comment, now); err != nil {
				return err
			}
		}
		status := base
		status.Kind = integrationsdk.ForgeWriteStatus
		status.CommitSHA = landing.CommitSHA
		status.State = "success"
		if err := w.ensureForgeWrite(ctx, action, provider, landing.RepositoryBinding, status, now); err != nil {
			return err
		}
	}
	pending, err := w.Store.PendingForgeWrites(ctx)
	if err != nil {
		return err
	}
	for _, record := range pending {
		writer := w.forgeWriter(record.Provider, record.RepositoryBinding)
		if writer == nil {
			continue
		}
		receipt, writeErr := writer.Write(ctx, record.Write)
		if writeErr != nil {
			if err := w.Store.MarkForgeWriteRetryable(ctx, record.WriteKey, now); err != nil {
				return err
			}
			continue
		}
		if err := w.Store.MarkForgeWriteApplied(ctx, record.WriteKey, receipt, now); err != nil {
			return err
		}
	}
	return nil
}

func forgeActionObservation(reference SourceReference, observations []Observation) (Observation, bool) {
	for _, observation := range observations {
		if observation.Reference.Binding == reference.Binding && observation.Reference.ExternalID == reference.ExternalID {
			return observation, true
		}
	}
	return Observation{}, false
}

func (w *Watcher) forgeWriter(provider, binding string) ForgeWriter {
	for _, candidate := range w.ForgeWriters {
		if candidate.Provider == provider && candidate.RepositoryBinding == binding {
			return candidate.Writer
		}
	}
	return nil
}

func (w *Watcher) ensureForgeWrite(ctx context.Context, action ActionRecord, provider, binding string, payload integrationsdk.ForgeWritePayload, now time.Time) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	write := ForgeWrite{IdempotencyKey: action.Action.ActionKey, OriginMarker: integrationsdk.OriginMarker(action.Action.ActionKey), Payload: raw}
	writeKey := "forge:" + framedDigest(action.Action.ActionKey, action.MaterializedEventID, provider, binding, payload.Kind)
	_, _, err = w.Store.PutForgeWrite(ctx, ForgeWriteRecord{WriteKey: writeKey, ManifestActionKey: action.Action.ActionKey, MaterializedEventID: action.MaterializedEventID, RepositoryBinding: binding, Provider: provider, Kind: payload.Kind, Write: write}, now)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("forge write materialized action missing: %w", err)
	}
	return err
}
