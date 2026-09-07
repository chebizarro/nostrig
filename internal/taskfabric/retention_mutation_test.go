package taskfabric

import (
	"context"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type retentionStateStub struct {
	record   indexstore.RetentionPolicyRecord
	found    bool
	frontier CompactionFrontier
}

func (s *retentionStateStub) LoadRetentionPolicy(context.Context, string) (indexstore.RetentionPolicyRecord, bool, error) {
	return s.record, s.found, nil
}

func (s *retentionStateStub) LoadCompactionFrontier(context.Context, string) (CompactionFrontier, error) {
	if s.frontier.PrunedEvents == nil {
		s.frontier.PrunedEvents = map[string]bool{}
	}
	return s.frontier, nil
}

func retentionFixture(t *testing.T) (gonostr.SecretKey, string, string, string) {
	t.Helper()
	var key gonostr.SecretKey
	key[31] = 91
	author := key.Public().Hex()
	repository := "30617:" + author + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	return key, author, repository, "30910:" + author + ":" + policyD
}

func TestRetentionPolicySetCASAndIdempotentRepublish(t *testing.T) {
	ctx := context.Background()
	key, author, repository, policy := retentionFixture(t)
	payload := protocol.RetentionPolicyV1{
		Schema: protocol.SchemaRetentionPolicyV1, Repository: repository,
		Policy: policy, PolicyEventID: strings.Repeat("a", 64),
		Windows: []protocol.RetentionWindowV1{{Family: protocol.RetentionFamilyTaskOperation, RetainDays: 90}},
	}
	event, err := manifestnostr.BuildRetentionPolicyEntityEvent(payload, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	state := &retentionStateStub{}
	preparer := &RetentionMutationPreparer{State: state}
	request := func(expected string) RetentionPolicyPublishRequest {
		return RetentionPolicyPublishRequest{Repository: repository, ExpectedEventID: expected, SignedEntity: *event, CommandID: "command-1", CommandSigner: author}
	}
	bundle, err := preparer.PrepareRetentionPolicySet(ctx, request(""))
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceKind != ResourceKindRetentionPolicy || bundle.EntityEvent == nil || bundle.EntityEvent.ID != event.ID {
		t.Fatalf("bundle=%#v", bundle)
	}
	state.found = true
	state.record = indexstore.RetentionPolicyRecord{
		Repository: repository, RetentionPolicy: payload, EventID: strings.Repeat("b", 64),
		CreatedAt: 1_700_000_500, Completeness: indexstore.CompletenessComplete,
	}
	if _, err := preparer.PrepareRetentionPolicySet(ctx, request("")); conflictReason(t, err) != "stale_projection" {
		t.Fatalf("stale err=%v", err)
	}
	state.record.EventID = event.ID.Hex()
	republished, err := preparer.PrepareRetentionPolicySet(ctx, request(""))
	if err != nil || !republished.Unchanged {
		t.Fatalf("republish bundle=%#v err=%v", republished, err)
	}
}

// signCompactionRecordForRegistry builds one signed retention/compact operation.
func signCompactionRecordForRegistry(t *testing.T, key gonostr.SecretKey, record protocol.CompactionRecordV1, policy, policyEventID string) *gonostr.Event {
	t.Helper()
	operation, err := protocol.BuildCompactionRecordOperation(record, policy, policyEventID)
	if err != nil {
		t.Fatal(err)
	}
	event, err := manifestnostr.BuildManifestOperationEvent(operation, time.Unix(1_700_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event
}

// A compaction record is refused unless it was planned against the retention
// policy that is current now, and unless the caller had seen every compaction
// that has already landed.
//
// Both are CAS over a stream nobody can undo. A record planned under windows the
// owner has since replaced names events the current policy may not admit, and a
// record published without seeing an intervening compaction can name events that
// one already pruned -- which would have a reader count one deletion twice.
func TestCompactionRecordRefusesStalePolicyAndStaleFrontier(t *testing.T) {
	ctx := context.Background()
	key, author, repository, policy := retentionFixture(t)
	retentionEventID := strings.Repeat("c", 64)
	record := protocol.CompactionRecordV1{
		Schema: protocol.SchemaCompactionRecordV1, Repository: repository,
		RetentionPolicyEventID: retentionEventID,
		BasisCheckpoints:       []string{strings.Repeat("d", 64)},
		PrunedEvents:           []string{strings.Repeat("e", 64)},
		ProjectionDigest:       strings.Repeat("f", 64),
		CompactedAt:            1_700_000_000,
	}
	event := signCompactionRecordForRegistry(t, key, record, policy, strings.Repeat("a", 64))

	state := &retentionStateStub{}
	preparer := &RetentionMutationPreparer{State: state}
	request := func(frontier string) CompactionRecordPublishRequest {
		return CompactionRecordPublishRequest{
			Repository: repository, ExpectedFrontierDigest: frontier,
			SignedOperation: *event, CommandID: "command-1", CommandSigner: author,
		}
	}

	// No policy at all: refused loudly rather than accepted as a record of
	// something nobody authorized.
	if _, err := preparer.PrepareCompactionRecord(ctx, request("")); conflictReason(t, err) != RetentionConflictNoPolicy {
		t.Fatalf("absent policy err=%v", err)
	}

	state.found = true
	state.record = indexstore.RetentionPolicyRecord{
		Repository: repository, EventID: strings.Repeat("9", 64),
		CreatedAt: 1_700_000_500, Completeness: indexstore.CompletenessComplete,
	}
	if _, err := preparer.PrepareCompactionRecord(ctx, request("")); conflictReason(t, err) != RetentionConflictStalePolicy {
		t.Fatalf("stale policy err=%v", err)
	}

	state.record.EventID = retentionEventID
	if _, err := preparer.PrepareCompactionRecord(ctx, request(strings.Repeat("7", 64))); conflictReason(t, err) != RetentionConflictStaleFrontier {
		t.Fatalf("stale frontier err=%v", err)
	}

	// An event an accepted record already pruned cannot be pruned again.
	state.frontier = CompactionFrontier{
		RecordEventIDs: []string{strings.Repeat("8", 64)},
		PrunedEvents:   map[string]bool{strings.Repeat("e", 64): true},
	}
	if _, err := preparer.PrepareCompactionRecord(ctx, request("")); conflictReason(t, err) != RetentionConflictAlreadyPruned {
		t.Fatalf("already pruned err=%v", err)
	}

	state.frontier = CompactionFrontier{PrunedEvents: map[string]bool{}}
	bundle, err := preparer.PrepareCompactionRecord(ctx, request(""))
	if err != nil {
		t.Fatal(err)
	}
	// The record travels as an OPERATION, not an entity. If it ever became an
	// entity the archive would carry only the latest one and a restore would
	// reproduce only the latest pruning.
	if bundle.ResourceKind != ResourceKindCompaction || len(bundle.Operations) != 1 || bundle.EntityEvent != nil {
		t.Fatalf("bundle=%#v", bundle)
	}
	if bundle.Operations[0].Event.ID != event.ID {
		t.Fatal("the coordinator did not republish the caller's exact signed record")
	}
}

// The registry parameters for the retention domain, pinned in both directions.
func TestRetentionRegistryParametersAreExact(t *testing.T) {
	expectations := map[string][]string{
		"retention-policy/set": {"repo_addr", "retention_policy_event", "expected_event_id"},
		"retention-policy/get": {"repo_addr"},
		"retention/compact":    {"repo_addr", "compaction_event", "expected_frontier_digest"},
	}
	for name, want := range expectations {
		descriptor, ok := methodDescriptor(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		declared := append(append([]string(nil), descriptor.Parameters.Required...), descriptor.Parameters.Optional...)
		if strings.Join(declared, ",") != strings.Join(want, ",") {
			t.Fatalf("%s parameters=%v want %v", name, declared, want)
		}
		if descriptor.OfflineQueue != OfflineQueueNever {
			t.Fatalf("%s must never queue offline: a deletion authority held on a laptop is one nobody can audit", name)
		}
		switch name {
		case "retention-policy/set":
			if descriptor.Handler != handleRetentionPolicyPublish || descriptor.Mutation != MutationRetentionPolicy || descriptor.Resource != ResourceRetentionPolicy {
				t.Fatalf("%s descriptor=%#v", name, descriptor)
			}
		case "retention-policy/get":
			if descriptor.Handler != handleRetentionPolicyQuery || descriptor.Mutation != "" || descriptor.Resource != ResourceRetentionPolicy {
				t.Fatalf("%s descriptor=%#v", name, descriptor)
			}
		case "retention/compact":
			if descriptor.Handler != handleCompactionPublish || descriptor.Mutation != MutationCompaction || descriptor.Resource != ResourceCompaction {
				t.Fatalf("%s descriptor=%#v", name, descriptor)
			}
		}
	}
}

// Both retention mutations are owner-only on the registry surface, matching the
// rule the indexer authorizer enforces independently on every retained event.
//
// The two halves are asserted together because either alone is a hole: a
// registry that admitted a delegate would let one publish through the
// coordinator and be denied at the index, and an index that admitted one would
// honour a record no coordinator ever authorized.
func TestRetentionMutationsAreOwnerOnlyOnBothSurfaces(t *testing.T) {
	owner := projectOwnerRoles()
	for _, name := range []string{"retention-policy/set", "retention/compact"} {
		descriptor, ok := methodDescriptor(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		if len(descriptor.AllowedRoles) != len(owner) {
			t.Fatalf("%s roles=%v, want the owner-only set %v", name, descriptor.AllowedRoles, owner)
		}
		for index, role := range descriptor.AllowedRoles {
			if role != owner[index] {
				t.Fatalf("%s roles=%v, want the owner-only set %v", name, descriptor.AllowedRoles, owner)
			}
		}
	}
}

// coordination named retention-policy/set from the day the retention policy
// landed, and nothing registered it (nostrig-jifg). The entity could be folded
// and could never be published, so the whole feature was reachable only from
// tests that hand-built events. This pins the method's presence so the gap
// cannot silently reopen.
func TestEveryRetentionMethodCoordinationNamesIsRegistered(t *testing.T) {
	for _, name := range []string{"retention-policy/set", "retention-policy/get", "retention/compact"} {
		if _, ok := methodDescriptor(name); !ok {
			t.Fatalf("%s is named by the coordination layer but registered nowhere, so no caller can reach it", name)
		}
	}
}
