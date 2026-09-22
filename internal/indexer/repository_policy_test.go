package indexer

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (a *testAuthorizer) DecidePolicy(context.Context, AuthorizedEvent, protocol.RepositoryPolicy) (AuthorizationResult, error) {
	return a.decide()
}

func signedRepositoryPolicyEvent(t *testing.T, repository string, secret gonostr.SecretKey, createdAt int64, authority string) *gonostr.Event {
	t.Helper()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(protocol.RepositoryPolicy{
		Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
		Coordination: protocol.RepositoryCoordinationPolicy{
			Mode: protocol.CoordinationCoordinated, Authorities: []string{authority},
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
		Kind: gonostr.Kind(protocol.KindCollaborationEntity), CreatedAt: gonostr.Timestamp(createdAt), Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaCollaborationEntityV1},
			{protocol.TagD, policyD},
			{protocol.TagAddress, repository},
			{protocol.TagTopic, protocol.EntityPolicy.Topic()},
		},
	}
	if err := event.Sign(secret); err != nil {
		t.Fatal(err)
	}
	return event
}

func policyEnvelope(t *testing.T, event *gonostr.Event) SourceEnvelope {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return SourceEnvelope{
		Relay: "wss://policy.example", Event: event, Raw: raw, Encoding: indexstore.RawEncodingCanonicalNostrJSON,
		Stream: indexstore.RelayStreamEntities, FilterDigest: indexstore.DigestBytes([]byte("policy-filter")),
		ScanGeneration: "scan-policy", ReceivedAt: time.Unix(1000, 0).UTC(),
	}
}

func readPolicyProjection(t *testing.T, store indexstore.Store, repository string) (indexstore.PolicyRecord, bool) {
	t.Helper()
	var record indexstore.PolicyRecord
	var found bool
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(context.Background(), repository)
		if err != nil || !ok {
			return err
		}
		var e error
		record, found, e = tx.Policy(context.Background(), repository, generation)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	return record, found
}

func readPolicyFloor(t *testing.T, store indexstore.Store, repository string) (indexstore.PolicyRevisionFloorRecord, bool) {
	t.Helper()
	var record indexstore.PolicyRevisionFloorRecord
	var found bool
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		var e error
		record, found, e = tx.PolicyRevisionFloor(context.Background(), repository)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	return record, found
}

// TestRepositoryPolicyProjectionAcceptsNewerRevision proves the EntityPolicy
// projection folds newest-revision-wins and advances the durable floor.
func TestRepositoryPolicyProjectionAcceptsNewerRevision(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	indexer, store := newTestIndexer(t, authorizer, nil, nil)

	var owner gonostr.SecretKey
	owner[31] = 41
	var authority gonostr.SecretKey
	authority[31] = 42
	repository := "30617:" + owner.Public().Hex() + ":manifest"

	v1 := signedRepositoryPolicyEvent(t, repository, owner, 10, authority.Public().Hex())
	v2 := signedRepositoryPolicyEvent(t, repository, owner, 20, authority.Public().Hex())

	first, err := indexer.Ingest(context.Background(), policyEnvelope(t, v1))
	if err != nil || first.Status != IngestApplied {
		t.Fatalf("v1 ingest: status=%s err=%v", first.Status, err)
	}
	second, err := indexer.Ingest(context.Background(), policyEnvelope(t, v2))
	if err != nil || second.Status != IngestApplied {
		t.Fatalf("v2 ingest: status=%s err=%v", second.Status, err)
	}

	projection, found := readPolicyProjection(t, store, repository)
	if !found || projection.EventID != v2.ID.Hex() {
		t.Fatalf("projection event = %q found=%v, want %s", projection.EventID, found, v2.ID.Hex())
	}
	if len(projection.Policy.Coordination.Authorities) != 1 || projection.Policy.Coordination.Authorities[0] != authority.Public().Hex() {
		t.Fatalf("projection authorities = %v, want %s", projection.Policy.Coordination.Authorities, authority.Public().Hex())
	}
	floor, found := readPolicyFloor(t, store, repository)
	if !found || floor.EventID != v2.ID.Hex() || floor.CreatedAt != 20 {
		t.Fatalf("floor = %+v found=%v, want (%s,20)", floor, found, v2.ID.Hex())
	}
}

// TestRepositoryPolicyFloorHoldsAcrossRestart proves the durable floor refuses
// an older winner that a rebuilt fold could otherwise select, and that it
// survives closing and reopening the index.
func TestRepositoryPolicyFloorHoldsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy-floor.db")
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}

	var owner gonostr.SecretKey
	owner[31] = 43
	var authority gonostr.SecretKey
	authority[31] = 44
	repository := "30617:" + owner.Public().Hex() + ":manifest"

	var newer gonostr.SecretKey
	newer[31] = 45
	floorEvent := signedRepositoryPolicyEvent(t, repository, owner, 20, newer.Public().Hex())
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		_, err := tx.AdvancePolicyRevisionFloor(context.Background(), indexstore.PolicyRevisionFloorRecord{
			Repository: repository, CreatedAt: 20, EventID: floorEvent.ID.Hex(),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err = indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	authorizer := &testAuthorizer{result: allowAuthorization()}
	indexer, err := New(store, authorizer, nil, Options{Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "indexer-test"}})
	if err != nil {
		t.Fatal(err)
	}

	floor, found := readPolicyFloor(t, store, repository)
	if !found || floor.EventID != floorEvent.ID.Hex() {
		t.Fatalf("floor after restart = %+v found=%v, want %s", floor, found, floorEvent.ID.Hex())
	}

	older := signedRepositoryPolicyEvent(t, repository, owner, 5, authority.Public().Hex())
	result, err := indexer.Ingest(context.Background(), policyEnvelope(t, older))
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestRejected || result.Reason != indexstore.ReasonPolicyBelowFloor {
		t.Fatalf("older revision result = %+v, want rejected/policy_below_floor", result)
	}
	if _, found := readPolicyProjection(t, store, repository); found {
		t.Fatal("older revision was projected despite the floor")
	}
	// The refused revision never lowers the floor.
	after, found := readPolicyFloor(t, store, repository)
	if !found || after.EventID != floorEvent.ID.Hex() || after.CreatedAt != 20 {
		t.Fatalf("floor after refusal = %+v, want %s", after, floorEvent.ID.Hex())
	}
}

// TestVerifiedIngestionRejectsMalformedPolicyEntity guards the collapsed ingest
// switch (nostrig-pmib). EntityPolicy, EntityIdentityAuthority and
// EntityIdentityBinding used to be decoded only on the dispatch pass, which
// discarded the decode error -- so a structurally valid collaboration-entity
// envelope carrying policy data that DecodeRepositoryPolicy rejects was fed to
// processPolicy as a zero-value RepositoryPolicy instead of being refused. With
// one checked switch, a malformed policy entity is rejected as malformed
// protocol before any projection sees it.
func TestVerifiedIngestionRejectsMalformedPolicyEntity(t *testing.T) {
	authorizer := &testAuthorizer{result: allowAuthorization()}
	indexer, store := newTestIndexer(t, authorizer, nil, nil)

	var owner gonostr.SecretKey
	owner[31] = 43
	repository := "30617:" + owner.Public().Hex() + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	// A well-formed policy envelope, but the inner policy data is empty and so
	// fails DecodeRepositoryPolicy's schema validation.
	content, err := json.Marshal(protocol.CollaborationEntity{
		Schema: protocol.SchemaCollaborationEntityV1, Type: protocol.EntityPolicy,
		Scope: repository, ID: "current", Data: json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{
		Kind: gonostr.Kind(protocol.KindCollaborationEntity), CreatedAt: 10, Content: string(content),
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

	result, err := indexer.Ingest(context.Background(), policyEnvelope(t, event))
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestRejected || result.Reason != indexstore.ReasonMalformedProtocol {
		t.Fatalf("malformed policy entity: got status=%s reason=%s, want rejected/%s", result.Status, result.Reason, indexstore.ReasonMalformedProtocol)
	}
	if _, found := readPolicyProjection(t, store, repository); found {
		t.Fatal("malformed policy entity was projected")
	}
	if err := store.View(context.Background(), func(tx indexstore.ReadTx) error {
		_, found, err := tx.RejectedInput(context.Background(), result.RawDigest)
		if err == nil && !found {
			t.Errorf("rejected input was not persisted")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
