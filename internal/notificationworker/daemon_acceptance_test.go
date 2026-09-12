package notificationworker_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrcrypto "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/notificationauthority"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func completeDaemonGrantProjection(t *testing.T, store indexstore.Store, f acceptanceFixture, organization, team string, grantEvent *gonostr.Event) {
	t.Helper()
	organizationRecord, err := indexstore.CanonicalOrganizationRecord(indexstore.OrganizationRecord{
		Key: indexstore.OrganizationKey{Repository: f.repository, Coordinate: organization}, ProjectionGeneration: "live-v1",
		Organization: protocol.OrganizationTeamV1{
			Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
			AuthorityRepository: f.repository, Visibility: protocol.VisibilityPublic,
			RepositoryScopes: []string{f.repository}, Policy: f.policy, PolicyEventID: f.policyEvent,
		},
		EventID: strings.Repeat("1", 64), Author: f.actorKey.Public().Hex(), CreatedAt: f.at.Unix() - 10,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	teamRecord, err := indexstore.CanonicalTeamRecord(indexstore.TeamRecord{
		Key: indexstore.TeamKey{Repository: f.repository, Coordinate: team}, ProjectionGeneration: "live-v1",
		Team: protocol.OrganizationTeamV1{
			Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
			AuthorityRepository: f.repository, Organization: organization, Parent: organization,
			Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{f.repository},
			Policy: f.policy, PolicyEventID: f.policyEvent,
		},
		HierarchyDepth: 1, EventID: strings.Repeat("2", 64), Author: f.actorKey.Public().Hex(),
		CreatedAt: f.at.Unix() - 9, Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	grantRecord, err := indexstore.CanonicalRoleGrantRecord(indexstore.RoleGrantRecord{
		Key:                  indexstore.RoleGrantKey{Repository: f.repository, Team: team, Principal: f.recipientID},
		ProjectionGeneration: "live-v1", GrantID: grantEvent.ID.Hex(), State: protocol.RoleGrantActive,
		Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
		DelegationDepth: 1, IssuedAt: int64(grantEvent.CreatedAt), IssuedByEventID: grantEvent.ID.Hex(),
		SecurityFrontier: []string{grantEvent.ID.Hex()}, Policy: f.policy, PolicyEventID: f.policyEvent,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	securityRecord, err := indexstore.CanonicalTeamSecurityRecord(indexstore.TeamSecurityRecord{
		Key: indexstore.TeamSecurityKey{Repository: f.repository, Team: team}, ProjectionGeneration: "live-v1",
		Frontier: []string{grantEvent.ID.Hex()}, AppliedEventIDs: []string{grantEvent.ID.Hex()}, Epoch: 1,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	var grantRevision, securityRevision uint64
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		current, found, err := tx.RoleGrant(context.Background(), grantRecord.Key, "live-v1")
		if err != nil {
			return err
		}
		if found {
			grantRevision = current.RowRevision
		}
		currentSecurity, found, err := tx.TeamSecurity(context.Background(), securityRecord.Key, "live-v1")
		if err != nil {
			return err
		}
		if found {
			securityRevision = currentSecurity.RowRevision
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		if _, err := tx.ReplaceOrganizationProjection(context.Background(), organizationRecord, 0); err != nil {
			return err
		}
		if _, err := tx.ReplaceTeamProjection(context.Background(), teamRecord, 0); err != nil {
			return err
		}
		if _, err := tx.ReplaceRoleGrantProjection(context.Background(), grantRecord, grantRevision); err != nil {
			return err
		}
		_, err := tx.ReplaceTeamSecurityProjection(context.Background(), securityRecord, securityRevision)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// completeDaemonTaskProjection writes a task checkpoint projection directly so
// the coordinator's membership validation finds a complete task with the correct
// team membership.
func completeDaemonTaskProjection(t *testing.T, store indexstore.Store, f acceptanceFixture, taskID, team string) {
	t.Helper()
	checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{
		Schema: protocol.SchemaTaskCheckpointV3, Repository: f.repository,
		ProtocolVersion: "3", MaterializerVersion: "daemon-test", Task: protocol.TaskStateV3{
			ID: taskID, Repository: f.repository, Title: taskID, Status: "open",
			StatusCategory: protocol.StatusUnstarted, TeamID: team,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
		Key:                  indexstore.TaskKey{Repository: f.repository, TaskID: taskID},
		ProjectionGeneration: "live-v1", CheckpointJSON: checkpoint,
		MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion:          "3", MaterializerVersion: "daemon-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	var revision uint64
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		current, found, err := tx.Task(context.Background(), record.Key, "live-v1")
		if err != nil {
			return err
		}
		if found {
			revision = current.RowRevision
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		_, err := tx.ReplaceTaskProjection(context.Background(), record, revision)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationDaemonSpoolsGrantNotificationFromSealedPreferences(t *testing.T) {
	ctx := context.Background()
	f := newAcceptanceFixture(t)
	index, store := newAcceptanceIndexer(t, filepath.Join(t.TempDir(), "daemon-index.db"))
	coordinator := gonostr.Generate()

	preferences, err := protocol.CanonicalNotificationPreferencesV1(protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: f.repository, Owner: f.recipientID,
		Action: protocol.NotificationPreferenceActionSet, Policy: f.policy, PolicyEventID: f.policyEvent, Enabled: true,
		Routes: []protocol.NotificationRouteV1{{
			Channel: protocol.NotificationChannelInbox, Enabled: true,
			Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate},
		}},
		TaskSubscriptions: []string{"task-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	binding := nostrcrypto.NotificationPreferencesBinding{
		Owner: f.recipientID, Repository: f.repository, Recipient: coordinator.Public().Hex(),
	}
	sealed, err := nostrcrypto.SealNotificationInterests(f.recipient, coordinator.Public().Hex(), binding, preferences)
	if err != nil {
		t.Fatal(err)
	}
	preferenceEvent, err := nostrcrypto.BuildNotificationPreferencesEntityEvent(sealed, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := preferenceEvent.Sign(f.recipient); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, preferenceEvent)

	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, f.actorKey.Public().Hex(), f.repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	team, err := protocol.EntityCoordinate(protocol.EntityTeam, f.actorKey.Public().Hex(), organization, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	grantEvent, err := nostrcrypto.BuildSecurityOperationEvent(nostrcrypto.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: team,
		Payload: protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: team, Principal: f.recipientID,
			Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
		},
	}, f.at.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := grantEvent.Sign(f.actorKey); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, grantEvent)
	completeDaemonGrantProjection(t, store, f, organization, team, grantEvent)

	// The sealed subscription names task-1, which must exist and belong to the
	// granted team for the coordinator's membership validation to accept it.
	completeDaemonTaskProjection(t, store, f, "task-1", team)

	outbox, err := nostrcrypto.OpenOutbox(filepath.Join(t.TempDir(), "outbox.json"))
	if err != nil {
		t.Fatal(err)
	}
	workerSigner, err := nostrcrypto.NewPrivateKeySigner(f.workerKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := nostrcrypto.NewNotificationDeliveryWrapper(workerSigner)
	if err != nil {
		t.Fatal(err)
	}
	timers, err := notificationworker.OpenSQLiteTimerStore(ctx, filepath.Join(t.TempDir(), "timers.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer timers.Close()
	authority := notificationauthority.New(store)
	facts := notificationworker.IndexFactRepository{
		Store: store, Authority: authority, Roots: authority,
		Decrypter: nostrcrypto.NewLocalCoordinatorDecrypter(coordinator), RequireDecrypterForSealed: true,
	}
	feed := notificationworker.IndexSourceFeed{Store: store}
	generation, source := notificationSourceForEvent(t, store, f.repository, grantEvent.ID.Hex())
	input, err := facts.BuildEvaluationInput(ctx, notificationworker.FactRequest{
		Repository: f.repository, Generation: generation, Source: source,
		Policy:      notification.PolicyPin{Coordinate: f.policy, EventID: f.policyEvent},
		EvaluatedAt: f.at.Add(time.Minute).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(input.Facts.Recipients) != 1 || input.Facts.Recipients[0].OpenedPreferences == nil ||
		len(input.Facts.Recipients[0].OpenedPreferences.TaskSubscriptions) != 1 {
		t.Fatalf("sealed preferences were not opened: %#v", input.Facts.Recipients)
	}
	worker := &notificationworker.Worker{
		Feed: feed, Facts: facts, Timers: timers, TimerFacts: facts,
		Submitter: &notificationworker.SigningSubmitter{
			Signer: workerSigner, Wrapper: wrapper,
			Publisher: &notificationworker.OutboxWrapPublisher{Store: outbox, Relays: []string{"wss://notify.example"}},
			Policy:    f.policy, WorkerIdentity: "fleet-notify-1", GrantEventID: strings.Repeat("a", 64),
		},
	}
	registry, err := notificationworker.NewAdapterRegistry()
	if err != nil {
		t.Fatal(err)
	}
	spooled := make(chan struct{})
	var once sync.Once
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	daemon := &notificationworker.Daemon{
		Runner: worker, Feed: feed, Registry: registry,
		Config: notificationworker.DaemonConfig{
			Repository: f.repository, WorkerIdentity: "fleet-notify-1",
			Policy:    notification.PolicyPin{Coordinate: f.policy, EventID: f.policyEvent},
			MaxEvents: 100, SourceInterval: time.Hour, TimerInterval: time.Hour,
			AdapterInterval: time.Hour, ShutdownTimeout: time.Second,
			Now: func() time.Time { return f.at.Add(time.Minute) },
			Log: func(event notificationworker.DaemonEvent) {
				if event.Lane == "source" && event.Status == "ok" && event.Sources != nil && event.Sources.Submitted == 1 {
					once.Do(func() { close(spooled) })
				}
			},
		},
	}
	go func() { done <- daemon.Run(runCtx) }()
	select {
	case <-spooled:
	case <-time.After(2 * time.Second):
		cancel()
		var pending []indexstore.NotificationPendingDerivation
		_ = store.View(context.Background(), func(tx indexstore.ReadTx) error {
			pending, _ = tx.ListNotificationPendingDerivations(context.Background(), "live-v1", indexstore.NotificationPendingQuery{Repository: f.repository})
			return nil
		})
		t.Fatalf("daemon did not spool a notification; pending=%#v", pending)
	}
	entries, err := outbox.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || int(entries[0].Event.Kind) != protocol.KindGiftWrap ||
		len(entries[0].Event.Tags) != 1 || entries[0].Event.Tags[0][1] != f.recipientID {
		t.Fatalf("outbox entries = %#v", entries)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
