package cliapp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func openNotificationTestStore(t *testing.T) *indexsqlite.Store {
	t.Helper()
	dbPath := t.TempDir() + "/notification-test.db"
	store, err := indexsqlite.Open(context.Background(), dbPath, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func notificationTestRepository(t *testing.T, secret gonostr.SecretKey) (repository, policy, policyEventID string) {
	t.Helper()
	repository = "30617:" + secret.Public().Hex() + ":manifest"
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	return repository, "30910:" + secret.Public().Hex() + ":" + policyD, strings.Repeat("a", 64)
}

func notificationTestTeam(t *testing.T, repository string, teamID string) string {
	t.Helper()
	author := strings.SplitN(repository, ":", 3)[1]
	org, err := protocol.EntityCoordinate(protocol.EntityOrganization, author, repository, "notifications")
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.EntityCoordinate(protocol.EntityTeam, author, org, teamID)
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

func seedNotificationTaskRecord(repository, taskID, team string, completeness indexstore.Completeness) indexstore.TaskRecord {
	checkpoint, _ := json.Marshal(protocol.TaskCheckpointV3{
		Schema: protocol.SchemaTaskCheckpointV3, Repository: repository, ProtocolVersion: "3", MaterializerVersion: "test",
		Task: protocol.TaskStateV3{ID: taskID, Repository: repository, TeamID: team, Title: taskID},
	})
	record, _ := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
		Key: indexstore.TaskKey{Repository: repository, TaskID: taskID}, ProjectionGeneration: "gen-1",
		CheckpointJSON: checkpoint, MaterializerCompleteness: completeness,
		ProtocolVersion: "3", MaterializerVersion: "test",
	})
	return record
}

func seedRetentionPolicyProjection(t *testing.T, store *indexsqlite.Store, repository, pinPolicy string, eventID string) {
	t.Helper()
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		record, err := indexstore.CanonicalRetentionPolicyRecord(indexstore.RetentionPolicyRecord{
			Repository:           repository,
			ProjectionGeneration: "gen-1",
			EventID:              eventID,
			Author:               strings.SplitN(repository, ":", 3)[1],
			CreatedAt:            10,
			Completeness:         indexstore.CompletenessComplete,
			RetentionPolicy: protocol.RetentionPolicyV1{
				Schema:        protocol.SchemaRetentionPolicyV1,
				Repository:    repository,
				Policy:        pinPolicy,
				PolicyEventID: strings.Repeat("4", 64),
			},
		})
		if err != nil {
			return err
		}
		_, err = tx.ReplaceRetentionPolicyProjection(context.Background(), record, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func seedPolicyProjection(t *testing.T, store *indexsqlite.Store, repository, policyEventID string) {
	t.Helper()
	owner := strings.SplitN(repository, ":", 3)[1]
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		record, err := indexstore.CanonicalPolicyRecord(indexstore.PolicyRecord{
			Repository:           repository,
			ProjectionGeneration: "gen-1",
			EventID:              policyEventID,
			Author:               owner,
			CreatedAt:            10,
			Completeness:         indexstore.CompletenessComplete,
			Policy: protocol.RepositoryPolicy{
				Schema:  protocol.SchemaRepositoryPolicyV1,
				Writers: []string{}, CheckpointPublishers: []string{},
				Coordination: protocol.RepositoryCoordinationPolicy{
					Mode: protocol.CoordinationCoordinated, Authorities: []string{owner},
					DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
				},
			},
		})
		if err != nil {
			return err
		}
		_, err = tx.ReplacePolicyProjection(context.Background(), record, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func seedNotificationGrant(t *testing.T, store *indexsqlite.Store, repository, team, writer string) {
	t.Helper()
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		grant, err := indexstore.CanonicalRoleGrantRecord(indexstore.RoleGrantRecord{
			Key:                  indexstore.RoleGrantKey{Repository: repository, Team: team, Principal: writer},
			ProjectionGeneration: "gen-1", GrantID: strings.Repeat("3", 64),
			State: protocol.RoleGrantActive, Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember},
			RepositoryScopes: []string{repository}, DelegationDepth: 1, IssuedAt: 2,
			IssuedByEventID: strings.Repeat("3", 64), SecurityFrontier: []string{strings.Repeat("3", 64)},
			Policy: "policy", PolicyEventID: strings.Repeat("4", 64), Completeness: indexstore.CompletenessComplete,
		})
		if err != nil {
			return err
		}
		_, err = tx.ReplaceRoleGrantProjection(context.Background(), grant, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// T2 (yxib): ValidateNotificationPrefsCoordinator refuses a stale policy pointer
// by cross-checking the referenced event against the current projected revision.

func TestValidateCoordinatorRefusesStalePolicyPointer(t *testing.T) {
	var owner gonostr.SecretKey
	owner[31] = 91
	repository, policy, _ := notificationTestRepository(t, owner)
	var staleEventID string                             // the signed policy event the caller cites (stale)
	currentProjectionEventID := strings.Repeat("b", 64) // projection has BBB

	store := openNotificationTestStore(t)
	staleEventID = seedValidPolicyEvent(t, store, repository, owner, policy)

	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(context.Background(), indexstore.GenerationRecord{
			Repository: repository, GenerationID: "gen-1", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC(),
		}); err != nil {
			return err
		}
		return tx.ActivateGeneration(context.Background(), repository, "gen-1", "")
	}); err != nil {
		t.Fatal(err)
	}
	seedPolicyProjection(t, store, repository, currentProjectionEventID)

	err := ValidateNotificationPrefsCoordinator(context.Background(), store, repository, policy, staleEventID, owner.Public().Hex())
	if err == nil {
		t.Fatal("stale policy pointer was not refused")
	}
	if !strings.Contains(err.Error(), currentProjectionEventID) {
		t.Fatalf("error should mention current projected revision %s: %v", currentProjectionEventID, err)
	}
	kind, code, _, _, _ := ErrorMetadata(err)
	if kind != ErrorUsage || code != string(ReasonNotificationPrefsCoordinatorMismatch) {
		t.Fatalf("stale pointer kind=%s code=%s err=%v", kind, code, err)
	}
}

func TestValidateCoordinatorAcceptsCurrentPolicyPointer(t *testing.T) {
	var owner gonostr.SecretKey
	owner[31] = 91
	repository, policy, _ := notificationTestRepository(t, owner)
	var currentEventID string // the signed policy event (current)

	store := openNotificationTestStore(t)
	currentEventID = seedValidPolicyEvent(t, store, repository, owner, policy)

	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(context.Background(), indexstore.GenerationRecord{
			Repository: repository, GenerationID: "gen-1", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC(),
		}); err != nil {
			return err
		}
		return tx.ActivateGeneration(context.Background(), repository, "gen-1", "")
	}); err != nil {
		t.Fatal(err)
	}
	seedPolicyProjection(t, store, repository, currentEventID)

	err := ValidateNotificationPrefsCoordinator(context.Background(), store, repository, policy, currentEventID, owner.Public().Hex())
	if err != nil {
		t.Fatalf("current policy pointer was refused: %v", err)
	}
}

func TestValidateCoordinatorRefusesWhenProjectionAbsent(t *testing.T) {
	var owner gonostr.SecretKey
	owner[31] = 91
	repository, policy, _ := notificationTestRepository(t, owner)
	var policyEventID string

	store := openNotificationTestStore(t)
	policyEventID = seedValidPolicyEvent(t, store, repository, owner, policy)

	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(context.Background(), indexstore.GenerationRecord{
			Repository: repository, GenerationID: "gen-1", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC(),
		}); err != nil {
			return err
		}
		return tx.ActivateGeneration(context.Background(), repository, "gen-1", "")
	}); err != nil {
		t.Fatal(err)
	}
	// No repository policy projection seeded -- the check must refuse rather
	// than skip, because an unverifiable revision is not a current one.

	err := ValidateNotificationPrefsCoordinator(context.Background(), store, repository, policy, policyEventID, owner.Public().Hex())
	if err == nil {
		t.Fatal("absent policy projection was not refused")
	}
	if !strings.Contains(err.Error(), "unverifiable") {
		t.Fatalf("error should name the unverifiable revision: %v", err)
	}
	kind, code, _, _, _ := ErrorMetadata(err)
	if kind != ErrorUsage || code != string(ReasonNotificationPrefsCoordinatorMismatch) {
		t.Fatalf("absent projection kind=%s code=%s err=%v", kind, code, err)
	}
}

// Regression (nostrig-0hyz): a repository WITH a retention policy must still
// accept a valid coordinator seal. The buggy check compared the referenced
// policy event against the retention-policy projection -- a different entity --
// so once any retention policy existed every --coordinator seal and every
// local-secret daemon boot failed the freshness check.
func TestValidateCoordinatorAcceptsWithRetentionPolicyPresent(t *testing.T) {
	var owner gonostr.SecretKey
	owner[31] = 91
	repository, policy, _ := notificationTestRepository(t, owner)
	var policyEventID string

	store := openNotificationTestStore(t)
	policyEventID = seedValidPolicyEvent(t, store, repository, owner, policy)

	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(context.Background(), indexstore.GenerationRecord{
			Repository: repository, GenerationID: "gen-1", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC(),
		}); err != nil {
			return err
		}
		return tx.ActivateGeneration(context.Background(), repository, "gen-1", "")
	}); err != nil {
		t.Fatal(err)
	}
	// A retention policy exists, with a completely unrelated event ID.
	seedRetentionPolicyProjection(t, store, repository, policy, strings.Repeat("d", 64))
	seedPolicyProjection(t, store, repository, policyEventID)

	err := ValidateNotificationPrefsCoordinator(context.Background(), store, repository, policy, policyEventID, owner.Public().Hex())
	if err != nil {
		t.Fatalf("valid coordinator seal refused with a retention policy present: %v", err)
	}
}

// Regression (nostrig-0hyz): a stale policy revision must be refused even when
// a retention policy is present. The bug skipped the freshness check entirely
// in that case, so a writer could seal to a coordinator named by any historical
// revision it supplied.
func TestValidateCoordinatorRefusesStaleRevisionWithRetentionPolicyPresent(t *testing.T) {
	var owner gonostr.SecretKey
	owner[31] = 91
	repository, policy, _ := notificationTestRepository(t, owner)
	var staleEventID string
	currentProjectionEventID := strings.Repeat("e", 64)

	store := openNotificationTestStore(t)
	staleEventID = seedValidPolicyEvent(t, store, repository, owner, policy)

	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(context.Background(), indexstore.GenerationRecord{
			Repository: repository, GenerationID: "gen-1", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC(),
		}); err != nil {
			return err
		}
		return tx.ActivateGeneration(context.Background(), repository, "gen-1", "")
	}); err != nil {
		t.Fatal(err)
	}
	seedRetentionPolicyProjection(t, store, repository, policy, strings.Repeat("f", 64))
	seedPolicyProjection(t, store, repository, currentProjectionEventID)

	err := ValidateNotificationPrefsCoordinator(context.Background(), store, repository, policy, staleEventID, owner.Public().Hex())
	if err == nil {
		t.Fatal("stale policy revision was not refused")
	}
	if !strings.Contains(err.Error(), currentProjectionEventID) {
		t.Fatalf("error should name the current projected revision %s: %v", currentProjectionEventID, err)
	}
	kind, code, _, _, _ := ErrorMetadata(err)
	if kind != ErrorUsage || code != string(ReasonNotificationPrefsCoordinatorMismatch) {
		t.Fatalf("stale revision kind=%s code=%s err=%v", kind, code, err)
	}
}

// T3 (kwpf): Notification guard refuses incomplete task/project projections.

func TestValidateRefusesIncompleteTaskProjection(t *testing.T) {
	var owner gonostr.SecretKey
	owner[31] = 91
	repository, _, _ := notificationTestRepository(t, owner)
	taskID := "task-incomplete"
	team := notificationTestTeam(t, repository, "squad-a")

	store := openNotificationTestStore(t)
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(context.Background(), indexstore.GenerationRecord{
			Repository: repository, GenerationID: "gen-1", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC(),
		}); err != nil {
			return err
		}
		record := seedNotificationTaskRecord(repository, taskID, team, indexstore.CompletenessBoundedIncomplete)
		if _, err := tx.ReplaceTaskProjection(context.Background(), record, 0); err != nil {
			return err
		}
		return tx.ActivateGeneration(context.Background(), repository, "gen-1", "")
	}); err != nil {
		t.Fatal(err)
	}
	seedNotificationGrant(t, store, repository, team, owner.Public().Hex())

	err := ValidateNotificationTaskSubscriptions(context.Background(), store, repository, owner.Public().Hex(),
		[]string{taskID}, time.Now().UTC())
	if err == nil {
		t.Fatal("incomplete task projection was not refused")
	}
	if !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("error should mention incomplete projection: %v", err)
	}
	kind, code, _, _, _ := ErrorMetadata(err)
	if kind != ErrorRejected || code != string(ReasonNotificationSubscriptionUnauthorized) {
		t.Fatalf("incomplete task kind=%s code=%s err=%v", kind, code, err)
	}
}

func TestValidateAcceptsCompleteTaskProjection(t *testing.T) {
	var owner gonostr.SecretKey
	owner[31] = 91
	repository, _, _ := notificationTestRepository(t, owner)
	taskID := "task-ok"
	team := notificationTestTeam(t, repository, "squad-a")

	store := openNotificationTestStore(t)
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(context.Background(), indexstore.GenerationRecord{
			Repository: repository, GenerationID: "gen-1", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC(),
		}); err != nil {
			return err
		}
		record := seedNotificationTaskRecord(repository, taskID, team, indexstore.CompletenessComplete)
		if _, err := tx.ReplaceTaskProjection(context.Background(), record, 0); err != nil {
			return err
		}
		return tx.ActivateGeneration(context.Background(), repository, "gen-1", "")
	}); err != nil {
		t.Fatal(err)
	}
	seedNotificationGrant(t, store, repository, team, owner.Public().Hex())

	err := ValidateNotificationTaskSubscriptions(context.Background(), store, repository, owner.Public().Hex(),
		[]string{taskID}, time.Now().UTC())
	if err != nil {
		t.Fatalf("complete task projection was refused: %v", err)
	}
}

// seedValidPolicyEvent writes a signed RepositoryPolicy entity event into the
// store so the ValidEvent lookup in ValidateNotificationPrefsCoordinator succeeds.

func seedValidPolicyEvent(t *testing.T, store *indexsqlite.Store, repository string, owner gonostr.SecretKey, policy string) string {
	t.Helper()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(protocol.RepositoryPolicy{
		Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
		Coordination: protocol.RepositoryCoordinationPolicy{
			Mode: protocol.CoordinationCoordinated, Authorities: []string{owner.Public().Hex()},
			DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	content, err := json.Marshal(protocol.CollaborationEntity{
		Schema: protocol.SchemaCollaborationEntityV1, Type: protocol.EntityPolicy,
		Scope: repository, ID: "current", Data: data,
	})
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{
		Kind: gonostr.Kind(protocol.KindCollaborationEntity), CreatedAt: gonostr.Timestamp(5), Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaCollaborationEntityV1},
			{protocol.TagD, policyD},
			{protocol.TagAddress, repository},
			{protocol.TagTopic, protocol.EntityPolicy.Topic()},
		},
	}
	if err := event.Sign(owner); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		_, err := tx.PutValidEvent(context.Background(), indexstore.ValidEventRecord{
			EventID: event.ID.Hex(), Kind: int(event.Kind), PubKey: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt),
			Repository: repository, EntityType: protocol.EntityPolicy, Raw: raw, RawDigest: indexstore.DigestBytes(raw),
			Encoding: indexstore.RawEncodingCanonicalNostrJSON, InputSequence: 3, FirstSeenAt: time.Unix(5, 0).UTC(),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return event.ID.Hex()
}
