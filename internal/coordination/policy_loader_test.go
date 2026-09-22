package coordination

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type policyFetchCall struct {
	relays []string
	filter gonostr.Filter
}

type fakePolicyFetcher struct {
	events map[string][]*gonostr.Event
	errors map[string]error
	calls  []policyFetchCall
}

func (f *fakePolicyFetcher) Fetch(_ context.Context, relays []string, filter gonostr.Filter) ([]*gonostr.Event, error) {
	f.calls = append(f.calls, policyFetchCall{relays: append([]string(nil), relays...), filter: filter})
	relay := relays[0]
	if err := f.errors[relay]; err != nil {
		return nil, err
	}
	return append([]*gonostr.Event(nil), f.events[relay]...), nil
}

func TestPolicyLoaderSelectsDeterministicallyAcrossRelayPermutations(t *testing.T) {
	owner := gonostr.Generate()
	repository := nip34.RepoAddress(owner.Public().Hex(), "repo")
	first := signedPolicyEvent(t, owner, repository, 100, coordinatedPolicy(gonostr.Generate().Public().Hex()))
	second := signedPolicyEvent(t, owner, repository, 100, coordinatedPolicy(gonostr.Generate().Public().Hex()))
	// NIP-01 replaceable tie-break on an equal created_at: the LOWEST event ID
	// wins, matching indexer.replaceableEntityWins and web supersedes().
	want := first
	if second.ID.Hex() < first.ID.Hex() {
		want = second
	}

	for _, relays := range [][]string{{"wss://b", "wss://a"}, {"wss://a", "wss://b"}} {
		fetcher := &fakePolicyFetcher{events: map[string][]*gonostr.Event{
			"wss://a": {second, first, second},
			"wss://b": {first, second},
		}}
		loader := NewPolicyLoader(PolicyLoaderOptions{Fetcher: fetcher, Relays: relays, CurrentTTL: time.Minute})
		resolved, err := loader.ResolveCurrent(context.Background(), repository)
		if err != nil {
			t.Fatal(err)
		}
		if resolved.EventID != want.ID.Hex() {
			t.Fatalf("winner = %s, want %s", resolved.EventID, want.ID.Hex())
		}
		assertExactPolicyQueries(t, fetcher.calls, repository, owner.Public())
	}
}

func TestPolicyLoaderRejectsUntrustedAndMalformedCandidatesIndividually(t *testing.T) {
	owner, attacker := gonostr.Generate(), gonostr.Generate()
	repository := nip34.RepoAddress(owner.Public().Hex(), "repo")
	valid := signedPolicyEvent(t, owner, repository, 10, coordinatedPolicy(gonostr.Generate().Public().Hex()))
	nonOwner := signedPolicyEvent(t, attacker, repository, 30, coordinatedPolicy(gonostr.Generate().Public().Hex()))
	tampered := *signedPolicyEvent(t, owner, repository, 40, coordinatedPolicy(gonostr.Generate().Public().Hex()))
	tampered.Content += " "
	malformed := malformedPolicyEnvelope(t, owner, repository, 50)

	fetcher := &fakePolicyFetcher{events: map[string][]*gonostr.Event{"wss://relay": {nonOwner, &tampered, malformed, valid}}}
	loader := NewPolicyLoader(PolicyLoaderOptions{Fetcher: fetcher, Relays: []string{"wss://relay"}})
	resolved, err := loader.ResolveCurrent(context.Background(), repository)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.EventID != valid.ID.Hex() || resolved.RepositoryOwner != owner.Public().Hex() {
		t.Fatalf("resolved = %#v", resolved)
	}

	fetcher = &fakePolicyFetcher{events: map[string][]*gonostr.Event{"wss://relay": {nonOwner, &tampered, malformed}}}
	loader = NewPolicyLoader(PolicyLoaderOptions{Fetcher: fetcher, Relays: []string{"wss://relay"}})
	if _, err := loader.ResolveCurrent(context.Background(), repository); !errors.Is(err, ErrPolicyUnresolved) {
		t.Fatalf("untrusted-only error = %v", err)
	}
}

func TestPolicyLoaderResolvesAndCachesExactHistoricalRevision(t *testing.T) {
	owner := gonostr.Generate()
	repository := nip34.RepoAddress(owner.Public().Hex(), "repo")
	old := signedPolicyEvent(t, owner, repository, 10, coordinatedPolicy(gonostr.Generate().Public().Hex()))
	newer := signedPolicyEvent(t, owner, repository, 20, coordinatedPolicy(gonostr.Generate().Public().Hex()))
	fetcher := &fakePolicyFetcher{events: map[string][]*gonostr.Event{"wss://relay": {newer, old}}}
	loader := NewPolicyLoader(PolicyLoaderOptions{Fetcher: fetcher, Relays: []string{"wss://relay"}})

	resolved, err := loader.ResolveRevision(context.Background(), repository, old.ID.Hex())
	if err != nil {
		t.Fatal(err)
	}
	if resolved.EventID != old.ID.Hex() {
		t.Fatalf("historical revision = %s", resolved.EventID)
	}
	if len(fetcher.calls) != 1 || len(fetcher.calls[0].filter.IDs) != 1 || fetcher.calls[0].filter.IDs[0].Hex() != old.ID.Hex() {
		t.Fatalf("historical filter = %#v", fetcher.calls)
	}
	fetcher.errors = map[string]error{"wss://relay": errors.New("offline")}
	resolved.Policy.Coordination.Authorities[0] = gonostr.Generate().Public().Hex()
	cached, err := loader.ResolveRevision(context.Background(), repository, old.ID.Hex())
	if err != nil {
		t.Fatal(err)
	}
	if len(fetcher.calls) != 1 || reflect.DeepEqual(cached.Policy, resolved.Policy) {
		t.Fatal("immutable revision cache was fetched again or was not defensively copied")
	}
}

func TestPolicyLoaderCurrentCacheExpiresButFailureNeverAllows(t *testing.T) {
	owner := gonostr.Generate()
	repository := nip34.RepoAddress(owner.Public().Hex(), "repo")
	event := signedPolicyEvent(t, owner, repository, 10, coordinatedPolicy(gonostr.Generate().Public().Hex()))
	now := time.Unix(100, 0)
	fetcher := &fakePolicyFetcher{events: map[string][]*gonostr.Event{"wss://relay": {event}}}
	loader := NewPolicyLoader(PolicyLoaderOptions{Fetcher: fetcher, Relays: []string{"wss://relay"}, CurrentTTL: time.Second, Now: func() time.Time { return now }})
	if _, err := loader.ResolveCurrent(context.Background(), repository); err != nil {
		t.Fatal(err)
	}
	fetcher.errors = map[string]error{"wss://relay": errors.New("offline")}
	if _, err := loader.ResolveCurrent(context.Background(), repository); err != nil {
		t.Fatalf("live current cache failed: %v", err)
	}
	now = now.Add(time.Second)
	if _, err := loader.ResolveCurrent(context.Background(), repository); !errors.Is(err, ErrPolicyUnresolved) {
		t.Fatalf("expired current failure = %v", err)
	}
}

func TestPolicyLoaderNetworkFailureIsUnresolved(t *testing.T) {
	owner := gonostr.Generate()
	repository := nip34.RepoAddress(owner.Public().Hex(), "repo")
	fetcher := &fakePolicyFetcher{errors: map[string]error{"wss://a": errors.New("offline"), "wss://b": errors.New("timeout")}}
	loader := NewPolicyLoader(PolicyLoaderOptions{Fetcher: fetcher, Relays: []string{"wss://b", "wss://a"}})
	if _, err := loader.ResolveCurrent(context.Background(), repository); !errors.Is(err, ErrPolicyUnresolved) {
		t.Fatalf("network failure = %v", err)
	}

	// A valid candidate cannot become current while another configured relay is
	// unavailable and may contain a newer restrictive revision.
	event := signedPolicyEvent(t, owner, repository, 10, coordinatedPolicy(gonostr.Generate().Public().Hex()))
	fetcher = &fakePolicyFetcher{
		events: map[string][]*gonostr.Event{"wss://a": {event}},
		errors: map[string]error{"wss://b": errors.New("offline")},
	}
	loader = NewPolicyLoader(PolicyLoaderOptions{Fetcher: fetcher, Relays: []string{"wss://a", "wss://b"}})
	if _, err := loader.ResolveCurrent(context.Background(), repository); !errors.Is(err, ErrPolicyUnresolved) {
		t.Fatalf("partial current evidence = %v", err)
	}
	// Exact immutable evidence is sufficient even if another relay is down.
	resolved, err := loader.ResolveRevision(context.Background(), repository, event.ID.Hex())
	if err != nil || resolved.EventID != event.ID.Hex() {
		t.Fatalf("exact revision with partial relay availability = %#v, %v", resolved, err)
	}
}

// fakePolicyFloor is an in-memory PolicyFloorStore that mirrors the durable
// index semantics: an advance only ever raises the floor.
type fakePolicyFloor struct {
	records map[string]indexstore.PolicyRevisionFloorRecord
}

func (f *fakePolicyFloor) PolicyRevisionFloor(_ context.Context, repository string) (indexstore.PolicyRevisionFloorRecord, bool, error) {
	record, found := f.records[repository]
	return record, found, nil
}

func (f *fakePolicyFloor) AdvancePolicyRevisionFloor(_ context.Context, candidate indexstore.PolicyRevisionFloorRecord) (indexstore.PolicyRevisionFloorRecord, error) {
	if f.records == nil {
		f.records = map[string]indexstore.PolicyRevisionFloorRecord{}
	}
	current, found := f.records[candidate.Repository]
	// Mirror the real sqlcore floor ratchet: hold the floor when it is already at
	// or above the candidate under the NIP-01 rule (lowest event id on an equal
	// created_at), i.e. when the candidate does not supersede it. The old fake
	// ratcheted on the higher id and masked the tie-break bug.
	if found && !indexstore.ReplaceableEntityWins(current.CreatedAt, current.EventID, candidate.CreatedAt, candidate.EventID) {
		return current, nil
	}
	f.records[candidate.Repository] = candidate
	return candidate, nil
}

// TestPolicyLoaderRefusesToRegressBelowThePersistedFloor proves that once a
// newer policy has been resolved, a relay set that withholds it cannot move
// "current policy" backwards after the TTL expires.
func TestPolicyLoaderRefusesToRegressBelowThePersistedFloor(t *testing.T) {
	owner := gonostr.Generate()
	repository := nip34.RepoAddress(owner.Public().Hex(), "repo")
	older := signedPolicyEvent(t, owner, repository, 10, coordinatedPolicy(gonostr.Generate().Public().Hex()))
	newer := signedPolicyEvent(t, owner, repository, 20, coordinatedPolicy(gonostr.Generate().Public().Hex()))

	now := time.Unix(100, 0)
	floor := &fakePolicyFloor{}
	fetcher := &fakePolicyFetcher{events: map[string][]*gonostr.Event{"wss://relay": {older, newer}}}
	loader := NewPolicyLoader(PolicyLoaderOptions{
		Fetcher: fetcher, Relays: []string{"wss://relay"}, CurrentTTL: time.Second,
		Now: func() time.Time { return now }, Floor: floor,
	})
	resolved, err := loader.ResolveCurrent(context.Background(), repository)
	if err != nil || resolved.EventID != newer.ID.Hex() {
		t.Fatalf("newer resolution = %#v, %v", resolved, err)
	}
	if stored, found := floor.records[repository]; !found || stored.EventID != newer.ID.Hex() {
		t.Fatalf("floor = %+v found=%v, want %s", stored, found, newer.ID.Hex())
	}

	now = now.Add(time.Second)
	fetcher.events = map[string][]*gonostr.Event{"wss://relay": {older}}
	if _, err := loader.ResolveCurrent(context.Background(), repository); !errors.Is(err, ErrPolicyBelowFloor) || !errors.Is(err, ErrPolicyUnresolved) {
		t.Fatalf("regression error = %v, want ErrPolicyBelowFloor", err)
	}
	if stored, _ := floor.records[repository]; stored.EventID != newer.ID.Hex() {
		t.Fatalf("floor regressed to %+v", stored)
	}
}

func assertExactPolicyQueries(t *testing.T, calls []policyFetchCall, repository string, owner gonostr.PubKey) {
	t.Helper()
	if len(calls) != 2 {
		t.Fatalf("relay calls = %d, want 2", len(calls))
	}
	d, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range calls {
		if len(call.relays) != 1 || !reflect.DeepEqual(call.filter.Kinds, []gonostr.Kind{gonostr.Kind(protocol.KindCollaborationEntity)}) ||
			!reflect.DeepEqual(call.filter.Authors, []gonostr.PubKey{owner}) ||
			!reflect.DeepEqual(call.filter.Tags[protocol.TagD], []string{d}) ||
			!reflect.DeepEqual(call.filter.Tags[protocol.TagAddress], []string{repository}) ||
			!reflect.DeepEqual(call.filter.Tags[protocol.TagTopic], []string{protocol.EntityPolicy.Topic()}) {
			t.Fatalf("inexact policy query = %#v", call)
		}
	}
}

func signedPolicyEvent(t *testing.T, signer gonostr.SecretKey, repository string, createdAt int64, policy protocol.RepositoryPolicy) *gonostr.Event {
	t.Helper()
	data, err := json.Marshal(policy)
	if err != nil {
		t.Fatal(err)
	}
	entity := protocol.CollaborationEntity{
		Schema: protocol.SchemaCollaborationEntityV1, Type: protocol.EntityPolicy,
		Scope: repository, ID: "current", Data: data,
	}
	content, err := json.Marshal(entity)
	if err != nil {
		t.Fatal(err)
	}
	d, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{
		Kind: gonostr.Kind(protocol.KindCollaborationEntity), CreatedAt: gonostr.Timestamp(createdAt), Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaCollaborationEntityV1},
			{protocol.TagD, d},
			{protocol.TagAddress, repository},
			{protocol.TagTopic, protocol.EntityPolicy.Topic()},
		},
	}
	if err := event.Sign(signer); err != nil {
		t.Fatal(err)
	}
	return event
}

func malformedPolicyEnvelope(t *testing.T, signer gonostr.SecretKey, repository string, createdAt int64) *gonostr.Event {
	t.Helper()
	event := signedPolicyEvent(t, signer, repository, createdAt, coordinatedPolicy(gonostr.Generate().Public().Hex()))
	var object map[string]any
	if err := json.Unmarshal([]byte(event.Content), &object); err != nil {
		t.Fatal(err)
	}
	object["unknown"] = true
	content, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	event.Content = string(content)
	if err := event.Sign(signer); err != nil {
		t.Fatal(err)
	}
	return event
}

func coordinatedPolicy(authority string) protocol.RepositoryPolicy {
	values := []string{authority}
	sort.Strings(values)
	return protocol.RepositoryPolicy{
		Schema:  protocol.SchemaRepositoryPolicyV1,
		Writers: []string{}, CheckpointPublishers: []string{},
		Coordination: protocol.RepositoryCoordinationPolicy{
			Mode: protocol.CoordinationCoordinated, Authorities: values,
			DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
		},
	}
}
