package indexer

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type customerAuthorizer struct{ teamPolicyAuthorizer }

func (a *customerAuthorizer) DecideCustomer(context.Context, AuthorizedEvent, protocol.CustomerV1) (AuthorizationResult, error) {
	return a.decide()
}

func TestCustomerLinksReplayAndPermutationToIdenticalProjection(t *testing.T) {
	var key gonostr.SecretKey
	key[31] = 71
	author := key.Public().Hex()
	repository := "30617:" + author + ":manifest"
	at := time.Unix(1700000000, 0).UTC()
	policyD, _ := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	coordinate, _ := protocol.CustomerCoordinate(author, repository, "acme")
	intakeD, _ := protocol.EntityDValue(protocol.EntityIntake, repository, strings.Repeat("d", 64))
	intake := "30910:" + author + ":" + intakeD
	root := protocol.CustomerV1{Schema: protocol.SchemaCustomerV1, ID: "acme", CustomerCoordinate: coordinate, Repository: repository, Policy: "30910:" + author + ":" + policyD, PolicyEventID: strings.Repeat("a", 64), Action: protocol.CustomerActionCreate, Name: "Acme", Tier: "strategic"}
	sign := func(payload protocol.CustomerV1, when time.Time) *gonostr.Event {
		event, err := manifestnostr.BuildCustomerEntityEvent(payload, when)
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		return event
	}
	events := []*gonostr.Event{sign(root, at)}
	taskLink := root
	taskLink.Action = protocol.CustomerActionLinkRequest
	taskLink.PreviousEventID = events[0].ID.Hex()
	taskLink.RequestLinks = []protocol.CustomerRequestLinkV1{{Kind: protocol.CustomerRequestTask, Ref: "task-1"}}
	events = append(events, sign(taskLink, at.Add(time.Minute)))
	intakeLink := taskLink
	intakeLink.PreviousEventID = events[1].ID.Hex()
	intakeLink.RequestLinks = append(intakeLink.RequestLinks, protocol.CustomerRequestLinkV1{Kind: protocol.CustomerRequestIntake, Ref: intake})
	events = append(events, sign(intakeLink, at.Add(2*time.Minute)))
	fingerprint := func(path string, input []*gonostr.Event) string {
		store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		auth := &customerAuthorizer{teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}}
		idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
		if err != nil {
			t.Fatal(err)
		}
		ingestAll(t, idx, input)
		readProjection := func() string {
			var lines []string
			err = store.View(context.Background(), func(tx indexstore.ReadTx) error {
				generation, ok, e := tx.ActiveGeneration(context.Background(), repository)
				if e != nil || !ok {
					return e
				}
				records, e := tx.ListCustomers(context.Background(), generation, indexstore.CustomerQuery{Repository: repository, IncludeArchived: true})
				if e != nil {
					return e
				}
				for _, record := range records {
					body, _ := json.Marshal(record.Customer.RequestLinks)
					lines = append(lines, record.EventID+":"+record.ProjectionDigest+":"+string(body))
				}
				for _, query := range []indexstore.CustomerQuery{
					{Repository: repository, RequestKind: protocol.CustomerRequestTask, RequestRef: "task-1", IncludeArchived: true},
					{Repository: repository, RequestKind: protocol.CustomerRequestIntake, RequestRef: intake, IncludeArchived: true},
				} {
					linked, queryErr := tx.ListCustomers(context.Background(), generation, query)
					if queryErr != nil {
						return queryErr
					}
					if len(linked) != 1 || linked[0].Coordinate != coordinate {
						return fmt.Errorf("reverse customer lookup for %#v returned %#v; current %#v", query, linked, records)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			sort.Strings(lines)
			body, _ := json.Marshal(lines)
			return string(body)
		}
		before := readProjection()
		result, err := idx.RebuildRepository(context.Background(), repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Activated {
			t.Fatalf("customer rebuild did not activate: %#v", result)
		}
		if after := readProjection(); after != before {
			t.Fatalf("customer rebuild changed projection: got %s want %s", after, before)
		}
		return before
	}
	want := fingerprint(filepath.Join(t.TempDir(), "canonical.db"), events)
	for n, permutation := range permuteEvents(events) {
		if got := fingerprint(filepath.Join(t.TempDir(), "permutation.db"), permutation); got != want {
			t.Fatalf("permutation %d diverged: got %s want %s", n, got, want)
		}
	}
}
