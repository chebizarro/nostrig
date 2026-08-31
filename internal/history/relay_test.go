package history

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

var relayDiffRepository = "30617:" + strings.Repeat("d", 64) + ":manifest/relay-diff"

const relayDiffTaskID = "relay-diff-task"

func TestDiffActiveWithRelayIsolatedAuthoritativeAndIncompleteModes(t *testing.T) {
	ctx := context.Background()
	title := relayDiffOperation(t, 10, protocol.Operation{Op: protocol.OpFieldSet, Field: "title", Value: json.RawMessage(`"relay title"`)})
	lifecycleValue, _ := json.Marshal(materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted})
	lifecycle := relayDiffOperation(t, 20, protocol.Operation{Op: protocol.OpLifecycleTransition, Value: lifecycleValue, Parents: []string{title.ID.Hex()}})
	description := relayDiffOperation(t, 30, protocol.Operation{Op: protocol.OpFieldSet, Field: "description", Value: json.RawMessage(`"local description"`), Parents: []string{lifecycle.ID.Hex()}})
	localEvents := []*gonostr.Event{title, lifecycle, description}

	path := t.TempDir() + "/local.db"
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	filters, err := indexer.OperationFilters(relayDiffRepository, indexer.QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	stream := indexer.RepositoryStream{Repository: relayDiffRepository, Relay: "wss://relay.example", Query: filters, LowerBound: 1, UpperBound: 100, ScanGeneration: "local-scan"}
	local, err := indexer.New(store, relayAllowAuthorizer{}, &relayEventSource{events: localEvents}, indexer.Options{Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "relay-diff-test"}})
	if err != nil {
		t.Fatal(err)
	}
	if scan, err := local.BackfillStream(ctx, stream); err != nil || scan.Coverage.NetworkState != indexstore.CompletenessComplete {
		t.Fatalf("local scan=%#v err=%v", scan, err)
	}
	service := Service{Store: store}
	request := RelayDiffRequest{Repository: relayDiffRepository, TaskID: relayDiffTaskID, Streams: []indexer.RepositoryStream{stream}, UpperBound: time.Unix(100, 0).UTC(), MaxEvents: 100}

	before := readRelayStoreBytes(t, path)
	identical, evidence, err := service.DiffActiveWithRelay(ctx, request, &relayEventSource{events: localEvents})
	if err != nil || len(identical.Diffs) != 0 || !evidence.Authoritative || len(evidence.UnknownAuthorization) != 0 {
		t.Fatalf("identical diff=%#v evidence=%#v err=%v", identical, evidence, err)
	}
	assertRelayStoreBytes(t, path, before)

	missingSource := &relayEventSource{events: []*gonostr.Event{title, lifecycle}}
	missing, evidence, err := service.DiffActiveWithRelay(ctx, request, missingSource)
	if err != nil || !evidence.Authoritative || !hasRelayDiffPath(missing.Diffs, "/task/description") {
		t.Fatalf("missing diff=%#v evidence=%#v err=%v", missing, evidence, err)
	}
	missingAgain, _, err := service.DiffActiveWithRelay(ctx, request, missingSource)
	leftJSON, _ := json.Marshal(missing)
	rightJSON, _ := json.Marshal(missingAgain)
	if err != nil || !bytes.Equal(leftJSON, rightJSON) {
		t.Fatalf("relay diff is not deterministic:\n%s\n%s\nerr=%v", leftJSON, rightJSON, err)
	}
	assertRelayStoreBytes(t, path, before)

	unseen := relayDiffOperation(t, 40, protocol.Operation{Op: protocol.OpFieldSet, Field: "notes", Value: json.RawMessage(`"unseen"`), Parents: []string{description.ID.Hex()}})
	_, evidence, err = service.DiffActiveWithRelay(ctx, request, &relayEventSource{events: append(append([]*gonostr.Event(nil), localEvents...), unseen)})
	if !errors.Is(err, indexstore.ErrHistoryIncomplete) || evidence.Authoritative || len(evidence.UnknownAuthorization) != 1 || evidence.UnknownAuthorization[0] != unseen.ID.Hex() {
		t.Fatalf("unseen evidence=%#v err=%v", evidence, err)
	}
	allow := request
	allow.AllowIncomplete = true
	allowed, evidence, err := service.DiffActiveWithRelay(ctx, allow, &relayEventSource{events: append(append([]*gonostr.Event(nil), localEvents...), unseen)})
	if err != nil || evidence.Authoritative || len(allowed.Diffs) != 0 {
		t.Fatalf("allowed incomplete diff=%#v evidence=%#v err=%v", allowed, evidence, err)
	}
	assertRelayStoreBytes(t, path, before)

	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, _, err = service.DiffActiveWithRelay(cancelCtx, request, &relayEventSource{block: true})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled comparison error=%v", err)
	}
	assertRelayStoreBytes(t, path, before)
}

type relayAllowAuthorizer struct{}

func (relayAllowAuthorizer) result() indexer.AuthorizationResult {
	return indexer.AuthorizationResult{Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow, Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation}}}
}
func (a relayAllowAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.result(), nil
}
func (a relayAllowAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.result(), nil
}

type relayEventSource struct {
	events []*gonostr.Event
	block  bool
}

func (s *relayEventSource) Backfill(ctx context.Context, request indexer.BackfillRequest) (indexer.BackfillResult, error) {
	session := indexer.RelaySessionResult{Relay: request.Relay, Repository: request.Repository, Stream: request.Query.Stream,
		FilterDigest: request.Query.Digest, ScanGeneration: request.ScanGeneration, LowerBound: request.LowerBound, UpperBound: request.UpperBound}
	if s.block {
		<-ctx.Done()
		session.Err, session.CompletedAt = ctx.Err(), time.Now().UTC()
		return indexer.BackfillResult{Session: session}, ctx.Err()
	}
	result := indexer.BackfillResult{Events: []indexer.SourceEnvelope{}, Session: session}
	for _, event := range s.events {
		if int64(event.CreatedAt) < request.LowerBound || request.UpperBound != 0 && int64(event.CreatedAt) > request.UpperBound {
			continue
		}
		raw, err := json.Marshal(event)
		if err != nil {
			return result, err
		}
		copyEvent := *event
		result.Events = append(result.Events, indexer.SourceEnvelope{Relay: request.Relay, Event: &copyEvent, Raw: raw,
			Encoding: indexstore.RawEncodingCanonicalNostrJSON, Stream: request.Query.Stream, FilterDigest: request.Query.Digest,
			ScanGeneration: request.ScanGeneration, ReceivedAt: time.Unix(200, 0).UTC()})
	}
	result.Session.CompletedAt = time.Unix(200, 0).UTC()
	return result, nil
}

func (*relayEventSource) Subscribe(context.Context, indexer.SubscribeRequest) (indexer.RelaySubscription, error) {
	return nil, fmt.Errorf("subscriptions are not used by relay diff tests")
}

func relayDiffOperation(t *testing.T, createdAt int64, operation protocol.Operation) *gonostr.Event {
	t.Helper()
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, relayDiffRepository, "current")
	if err != nil {
		t.Fatal(err)
	}
	operation.Schema = protocol.SchemaOperationV1
	if operation.Domain == "" {
		operation.Domain = protocol.DomainTask
	}
	operation.Repository, operation.TaskID = relayDiffRepository, relayDiffTaskID
	operation.Policy = "30910:" + strings.Repeat("e", 64) + ":" + policyD
	operation.PolicyEventID = strings.Repeat("f", 64)
	sort.Strings(operation.Parents)
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{CreatedAt: gonostr.Timestamp(createdAt), Kind: gonostr.Kind(protocol.KindOperation), Content: string(content), Tags: gonostr.Tags{
		{protocol.TagSchema, operation.Schema}, {protocol.TagTopic, operation.Domain.Topic()}, {protocol.TagOp, string(operation.Op)},
		{protocol.TagAddress, operation.Repository}, {protocol.TagAddress, operation.Policy},
	}}
	secret := [32]byte{9}
	if err := event.Sign(secret); err != nil {
		t.Fatal(err)
	}
	return event
}

type relayStoreBytes struct {
	database []byte
	wal      []byte
}

func readRelayStoreBytes(t *testing.T, path string) relayStoreBytes {
	t.Helper()
	database, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wal, err := os.ReadFile(path + "-wal")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return relayStoreBytes{database: database, wal: wal}
}

func assertRelayStoreBytes(t *testing.T, path string, before relayStoreBytes) {
	t.Helper()
	after := readRelayStoreBytes(t, path)
	if !bytes.Equal(before.database, after.database) || !bytes.Equal(before.wal, after.wal) {
		t.Fatal("relay comparison mutated the local SQLite database or WAL")
	}
}

func hasRelayDiffPath(diffs []FieldDiff, path string) bool {
	for _, diff := range diffs {
		if diff.Path == path {
			return true
		}
	}
	return false
}

var _ indexer.RelaySource = (*relayEventSource)(nil)
