package indexer

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type entityCompactionAuthorizer struct {
	teamPolicyAuthorizer
}

func (a *entityCompactionAuthorizer) DecideNotificationPreferences(context.Context, AuthorizedEvent, protocol.NotificationPreferencesV1) (AuthorizationResult, error) {
	return a.decide()
}

func (a *entityCompactionAuthorizer) DecideRetentionPolicy(context.Context, AuthorizedEvent, protocol.RetentionPolicyV1) (AuthorizationResult, error) {
	return a.decide()
}

func (a *entityCompactionAuthorizer) DecideCompactionRecord(context.Context, AuthorizedEvent, protocol.Operation, protocol.CompactionRecordV1) (AuthorizationResult, error) {
	return a.decide()
}

func newEntityCompactionIndexer(t *testing.T) (*Indexer, *indexsqlite.Store) {
	t.Helper()
	store, err := indexsqlite.Open(context.Background(), filepath.Join(t.TempDir(), "entity-compact.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	auth := &entityCompactionAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
	engine, err := New(store, auth, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "entity-compaction-test"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return engine, store
}

func installEntityRetentionPolicy(t *testing.T, store indexstore.Store, repository, generation string, days int64) string {
	t.Helper()
	ctx := context.Background()
	eventID := "dd" + repeatHex(62)
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	owner, err := protocol.RepositoryCoordinateOwner(repository)
	if err != nil {
		t.Fatal(err)
	}
	policyCoordinate := "30910:" + owner + ":" + policyD
	record, err := indexstore.CanonicalRetentionPolicyRecord(indexstore.RetentionPolicyRecord{
		Repository: repository, ProjectionGeneration: generation,
		RetentionPolicy: protocol.RetentionPolicyV1{
			Schema: protocol.SchemaRetentionPolicyV1, Repository: repository,
			Policy: policyCoordinate, PolicyEventID: "ac" + repeatHex(62),
			Windows: []protocol.RetentionWindowV1{
				{Family: protocol.RetentionFamilyTaskOperation, RetainDays: days},
				{Family: protocol.RetentionFamilyEntityRevision, RetainDays: days, EntityTypes: []protocol.EntityType{protocol.EntityNotificationPreferences}},
			},
		},
		EventID: eventID, Author: "ee" + repeatHex(62), CreatedAt: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.PutRetentionPolicyRevision(ctx, record); err != nil {
			return err
		}
		_, err := tx.ReplaceRetentionPolicyProjection(ctx, record, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return eventID
}

func seedNotificationPreferenceRevision(t *testing.T, engine *Indexer, owner gonostr.SecretKey, repository, previousEventID string, createdAt int64) *gonostr.Event {
	t.Helper()
	ownerHex := owner.Public().Hex()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := "30910:" + ownerHex + ":" + policyD
	payload := protocol.NotificationPreferencesV1{
		Schema:          protocol.SchemaNotificationPreferencesV1,
		Repository:      repository,
		Owner:           ownerHex,
		Action:          protocol.NotificationPreferenceActionSet,
		Policy:          policy,
		PolicyEventID:   "ab" + strings.Repeat("a", 62),
		PreviousEventID: previousEventID,
		Enabled:         true,
		Routes: []protocol.NotificationRouteV1{{
			Channel:  protocol.NotificationChannelInbox,
			Enabled:  true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate},
		}},
	}
	at := time.Unix(createdAt, 0).UTC()
	event, err := nostrig.BuildNotificationPreferencesEntityEvent(payload, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(owner); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Ingest(context.Background(), envelope(t, event, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}
	return event
}

func TestEntityRevisionCompactionSweepsSupersededPastWindow(t *testing.T) {
	ctx := context.Background()
	engine, store := newEntityCompactionIndexer(t)

	var owner gonostr.SecretKey
	owner[31] = 91

	rev1 := seedNotificationPreferenceRevision(t, engine, owner, testRepository, "", 100)
	rev2 := seedNotificationPreferenceRevision(t, engine, owner, testRepository, rev1.ID.Hex(), 200)
	rev3 := seedNotificationPreferenceRevision(t, engine, owner, testRepository, rev2.ID.Hex(), 300)

	generation := compactionActiveGeneration(t, store, testRepository)
	installEntityRetentionPolicy(t, store, testRepository, generation, protocol.MinRetentionDays)

	future := func() time.Time { return time.Unix(300, 0).UTC().Add(4000 * 24 * time.Hour) }
	result, err := engine.CompactRepository(ctx, testRepository, CompactionOptions{DryRun: true, Now: future})
	if err != nil {
		t.Fatalf("compaction refused: %v", err)
	}
	if !result.Verified {
		t.Fatal("entity-revision compaction must verify as safe")
	}

	candidateIDs := make(map[string]bool)
	for _, c := range result.Plan.Candidates {
		candidateIDs[c.EventID] = true
		if c.Family != protocol.RetentionFamilyEntityRevision {
			t.Fatalf("candidate %s has wrong family: %s", c.EventID, c.Family)
		}
		if c.SupersededBy != rev3.ID.Hex() {
			t.Fatalf("candidate %s superseded_by %s, want %s", c.EventID, c.SupersededBy, rev3.ID.Hex())
		}
	}

	if !candidateIDs[rev1.ID.Hex()] {
		t.Fatal("rev1 should be a candidate: superseded by rev2 and rev3")
	}
	if !candidateIDs[rev2.ID.Hex()] {
		t.Fatal("rev2 should be a candidate: superseded by rev3")
	}
	if candidateIDs[rev3.ID.Hex()] {
		t.Fatal("rev3 is the current revision and must never be a candidate")
	}
	if result.Plan.EntityFamily != protocol.RetentionFamilyEntityRevision {
		t.Fatalf("entity family not set on plan: %q", result.Plan.EntityFamily)
	}
	if len(result.Plan.EntityTypes) != 1 || result.Plan.EntityTypes[0] != protocol.EntityNotificationPreferences {
		t.Fatalf("entity types not set correctly: %v", result.Plan.EntityTypes)
	}
	if len(result.Plan.SupersededBy) != 2 {
		t.Fatalf("superseded_by should have 2 entries, got %d", len(result.Plan.SupersededBy))
	}
}

func TestEntityRevisionWithoutWindowIsNotSwept(t *testing.T) {
	ctx := context.Background()
	engine, store := newEntityCompactionIndexer(t)

	var owner gonostr.SecretKey
	owner[31] = 92

	rev1 := seedNotificationPreferenceRevision(t, engine, owner, testRepository, "", 100)
	seedNotificationPreferenceRevision(t, engine, owner, testRepository, rev1.ID.Hex(), 200)

	generation := compactionActiveGeneration(t, store, testRepository)
	installRetentionPolicy(t, store, testRepository, generation, protocol.MinRetentionDays)

	future := func() time.Time { return time.Unix(200, 0).UTC().Add(4000 * 24 * time.Hour) }
	result, err := engine.CompactRepository(ctx, testRepository, CompactionOptions{DryRun: true, Now: future})
	if err != nil {
		t.Fatalf("compaction refused: %v", err)
	}
	for _, c := range result.Plan.Candidates {
		if c.EntityType == protocol.EntityNotificationPreferences {
			t.Fatalf("entity %s was a candidate despite no entity-revision window", c.EventID)
		}
	}
}

func TestEntityRevisionSingleRevisionNeverSwept(t *testing.T) {
	ctx := context.Background()
	engine, store := newEntityCompactionIndexer(t)

	var owner gonostr.SecretKey
	owner[31] = 93

	seedNotificationPreferenceRevision(t, engine, owner, testRepository, "", 100)

	generation := compactionActiveGeneration(t, store, testRepository)
	installEntityRetentionPolicy(t, store, testRepository, generation, protocol.MinRetentionDays)

	future := func() time.Time { return time.Unix(100, 0).UTC().Add(4000 * 24 * time.Hour) }
	result, err := engine.CompactRepository(ctx, testRepository, CompactionOptions{DryRun: true, Now: future})
	if err != nil {
		t.Fatalf("compaction refused: %v", err)
	}
	for _, c := range result.Plan.Candidates {
		if c.EntityType == protocol.EntityNotificationPreferences {
			t.Fatalf("single revision %s should never be a candidate", c.EventID)
		}
	}
}

func TestEntityRevisionCompactionPolicyPinMismatch(t *testing.T) {
	ctx := context.Background()
	engine, store := newEntityCompactionIndexer(t)

	var owner gonostr.SecretKey
	owner[31] = 94

	rev1 := seedNotificationPreferenceRevision(t, engine, owner, testRepository, "", 100)
	seedNotificationPreferenceRevision(t, engine, owner, testRepository, rev1.ID.Hex(), 200)

	generation := compactionActiveGeneration(t, store, testRepository)
	installEntityRetentionPolicy(t, store, testRepository, generation, protocol.MinRetentionDays)

	future := func() time.Time { return time.Unix(200, 0).UTC().Add(4000 * 24 * time.Hour) }
	planned, err := engine.CompactRepository(ctx, testRepository, CompactionOptions{DryRun: true, Now: future})
	if err != nil {
		t.Fatalf("compaction refused: %v", err)
	}
	if !planned.Verified || len(planned.Plan.Candidates) == 0 {
		t.Fatalf("expected verified plan with candidates, got verified=%v candidates=%d", planned.Verified, len(planned.Plan.Candidates))
	}

	record, err := CompactionRecord(planned, 1_700_000_000)
	if err != nil {
		t.Fatal(err)
	}
	record.RetentionPolicyEventID = strings.Repeat("f", 64)
	signed := signedCompactionRecord(t, 40, record)

	if _, err := engine.Ingest(ctx, envelope(t, signed, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}

	if _, err := engine.ApplyCompactionRecords(ctx, testRepository, CompactionOptions{DryRun: true}); !errors.Is(err, ErrCompactionPolicyStale) {
		t.Fatalf("err=%v, want policy-pin mismatch refusal", err)
	}
}

func TestEntityRevisionCompactionValidApply(t *testing.T) {
	ctx := context.Background()
	engine, store := newEntityCompactionIndexer(t)

	var owner gonostr.SecretKey
	owner[31] = 95

	rev1 := seedNotificationPreferenceRevision(t, engine, owner, testRepository, "", 100)
	seedNotificationPreferenceRevision(t, engine, owner, testRepository, rev1.ID.Hex(), 200)

	generation := compactionActiveGeneration(t, store, testRepository)
	installEntityRetentionPolicy(t, store, testRepository, generation, protocol.MinRetentionDays)

	future := func() time.Time { return time.Unix(200, 0).UTC().Add(4000 * 24 * time.Hour) }
	planned, err := engine.CompactRepository(ctx, testRepository, CompactionOptions{DryRun: true, Now: future})
	if err != nil {
		t.Fatalf("compaction refused: %v", err)
	}
	if !planned.Verified || len(planned.Plan.Candidates) == 0 {
		t.Fatal("expected verified plan with entity-revision candidates")
	}

	record, err := CompactionRecord(planned, 1_700_000_000)
	if err != nil {
		t.Fatal(err)
	}
	signed := signedCompactionRecord(t, 50, record)
	if _, err := engine.Ingest(ctx, envelope(t, signed, "wss://relay.example")); err != nil {
		t.Fatal(err)
	}

	applied, err := engine.ApplyCompactionRecords(ctx, testRepository, CompactionOptions{})
	if err != nil {
		t.Fatalf("apply with matching policy pin was refused: %v", err)
	}
	if applied.Deleted == 0 {
		t.Fatal("expected deletions after valid apply")
	}
}
