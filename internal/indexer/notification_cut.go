package indexer

import (
	"encoding/json"
	"fmt"
	"sort"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// TaskProjectionAtNotificationCut re-materializes one task from retained
// authorized inputs at an exact notification source boundary. Before excludes
// the source tuple; after includes it. Late-arriving older events deliberately
// join both sides: the worker's dirty watermark rewinds precisely so an old
// semantic cut can be re-derived from the now-complete retained history.
func TaskProjectionAtNotificationCut(key indexstore.TaskKey, generation string, config materializer.Config,
	inputs []indexstore.ReplayInput, cut indexstore.NotificationSourceCursor, inclusive bool,
) (indexstore.TaskRecord, bool, error) {
	engine, err := materializer.NewTask(materializer.TaskCoordinate{Repository: key.Repository, TaskID: key.TaskID}, config)
	if err != nil {
		return indexstore.TaskRecord{}, false, err
	}
	seen := false
	for _, input := range inputs {
		if input.Event.Kind != protocol.KindOperation || input.Event.TaskID != key.TaskID || !effectiveAllow(input.Authorization) {
			continue
		}
		position := indexstore.NotificationSourceCursor{CreatedAt: input.Event.CreatedAt, EventID: input.Event.EventID}
		if cut.Before(position) || position == cut && !inclusive {
			continue
		}
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return indexstore.TaskRecord{}, false, fmt.Errorf("%w: decode task event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
		}
		engine.Apply(&event, input.Authorization.Decision)
		seen = true
	}
	if !seen {
		return indexstore.TaskRecord{}, false, nil
	}
	record, available, err := buildTaskRecord(key, generation, engine, config)
	if err != nil {
		return indexstore.TaskRecord{}, false, err
	}
	if !available {
		// Early task operations legitimately precede the title/status/category
		// required for a queryable checkpoint. Such a task is absent from the
		// view's observable universe at this side of the cut; the operation that
		// first completes it can therefore produce an entered transition.
		return indexstore.TaskRecord{}, false, nil
	}
	return record, true, nil
}

// TeamSecurityAtNotificationCut reduces one team's retained security inputs at
// the same strict/inclusive boundary used for task facts.
func TeamSecurityAtNotificationCut(team string, inputs []indexstore.ReplayInput,
	cut indexstore.NotificationSourceCursor, inclusive bool,
) (teampolicy.Projection, error) {
	filtered := make([]indexstore.ReplayInput, 0, len(inputs))
	for _, input := range inputs {
		position := indexstore.NotificationSourceCursor{CreatedAt: input.Event.CreatedAt, EventID: input.Event.EventID}
		if cut.Before(position) || position == cut && !inclusive {
			continue
		}
		filtered = append(filtered, input)
	}
	return foldSecurityInputs(team, filtered, nil)
}

// ViewUserIntentsAtNotificationCut folds every retained intent lineage through
// one source boundary and returns the exact winners active at that instant.
func ViewUserIntentsAtNotificationCut(revisions []indexstore.ViewUserIntentRecord,
	cut indexstore.NotificationSourceCursor,
) ([]indexstore.ViewUserIntentRecord, error) {
	byKey := map[indexstore.ViewUserIntentKey][]indexstore.ViewUserIntentRecord{}
	for _, revision := range revisions {
		position := indexstore.NotificationSourceCursor{CreatedAt: revision.CreatedAt, EventID: revision.EventID}
		if cut.Before(position) {
			continue
		}
		byKey[revision.Key] = append(byKey[revision.Key], revision)
	}
	out := make([]indexstore.ViewUserIntentRecord, 0, len(byKey))
	for _, lineage := range byKey {
		fold := foldViewUserIntentLineage(lineage, indexstore.ViewUserIntentRecord{})
		if !fold.hasWinner {
			continue
		}
		if fold.winner.Completeness != indexstore.CompletenessComplete {
			return nil, fmt.Errorf("view intent %s is incomplete at notification cut", fold.winner.EventID)
		}
		out = append(out, fold.winner)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Key.Owner != out[j].Key.Owner {
			return out[i].Key.Owner < out[j].Key.Owner
		}
		return out[i].Key.IntentID < out[j].Key.IntentID
	})
	return out, nil
}
