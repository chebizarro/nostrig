package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestListTaskAuditInputsRejectsFlattenedIdentityDrift(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, ":memory:", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	key := indexstore.TaskKey{Repository: "repo", TaskID: "task-1"}
	eventID := strings.Repeat("a", 64)
	raw := []byte(`{"id":"` + eventID + `"}`)
	record := indexstore.ValidEventRecord{EventID: eventID, Kind: protocol.KindOperation, PubKey: strings.Repeat("b", 64),
		CreatedAt: 10, Repository: key.Repository, TaskID: key.TaskID, Raw: raw, RawDigest: indexstore.DigestBytes(raw),
		Encoding: indexstore.RawEncodingCanonicalNostrJSON, InputSequence: 1, FirstSeenAt: time.Unix(10, 0).UTC()}
	generation := indexstore.GenerationRecord{Repository: key.Repository, GenerationID: "generation", Status: indexstore.GenerationStaging,
		Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte("inputs")), StartedAt: time.Unix(10, 0).UTC()}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, generation); err != nil {
			return err
		}
		_, err := tx.PutValidEvent(ctx, record)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	corrupt := record
	corrupt.TaskID = "other-task"
	body, _ := json.Marshal(corrupt)
	if _, err := store.DB().ExecContext(ctx, `UPDATE valid_events SET record_json=? WHERE event_id=?`, body, eventID); err != nil {
		t.Fatal(err)
	}
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		_, err := tx.ListTaskAuditInputs(ctx, key, generation.GenerationID)
		return err
	}); !errors.Is(err, indexstore.ErrIntegrityViolation) {
		t.Fatalf("audit identity drift error = %v", err)
	}
}
