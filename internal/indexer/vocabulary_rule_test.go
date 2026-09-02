package indexer

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// Every task-domain operation the protocol defines must be one this indexer
// asks relays for.
//
// The selector list is what a query fetches, so an operation missing from it is
// an operation no reader ever sees: the coordinator publishes it, the relay
// stores it, and every projection is built as though it were never written.
// That is the same silence as a parameter no method reads, one layer down, and
// it is how a newly added family (agent sessions, quality requirements --
// nostrig-i6q) would go unnoticed while looking entirely healthy.
func TestEveryTaskOperationIsFetchedByTheIndexer(t *testing.T) {
	selected := make(map[protocol.OperationName]bool, len(taskOperations))
	for _, name := range taskOperations {
		if domain, ok := name.Domain(); !ok || domain != protocol.DomainTask {
			t.Errorf("selector %q is not a task-domain operation", name)
		}
		if selected[name] {
			t.Errorf("selector %q is listed twice", name)
		}
		selected[name] = true
	}
	for _, name := range protocol.TaskDomainOperations() {
		if !selected[name] {
			t.Errorf("task operation %q is never fetched, so nothing a relay holds of it is ever read", name)
		}
	}
}

// The materialized selectors are the task vocabulary plus the two domains the
// per-task materializer also consumes.
func TestMaterializedSelectorsCoverTheTaskVocabulary(t *testing.T) {
	selected := make(map[protocol.OperationName]bool)
	for _, name := range MaterializedOperationSelectors() {
		selected[name] = true
	}
	for _, name := range append(protocol.TaskDomainOperations(),
		protocol.OpCommentAppend, protocol.OpGateRespond) {
		if !selected[name] {
			t.Errorf("materialized selectors omit %q", name)
		}
	}
}

// Every publishable security-domain operation the protocol defines must be one
// this indexer asks relays for.
//
// A security operation missing from the query is one no reader ever sees: the
// coordination authority signs it, the relay stores it, and every grant
// projection is built as though the revocation or rotation never happened.
// Key distribution is the one deliberate exclusion — it exists only inside
// NIP-59 delivery, so querying for it could only ever surface a violation.
func TestEverySecurityOperationIsFetchedByTheIndexer(t *testing.T) {
	selected := make(map[protocol.OperationName]bool)
	for _, name := range securityOperations() {
		if domain, ok := name.Domain(); !ok || domain != protocol.DomainSecurity {
			t.Errorf("selector %q is not a security-domain operation", name)
		}
		if selected[name] {
			t.Errorf("selector %q is listed twice", name)
		}
		selected[name] = true
	}
	if selected[protocol.OpSecurityKeyDistribute] {
		t.Error("security/key-distribute must never be requested from a relay")
	}
	for _, name := range protocol.DomainOperations(protocol.DomainSecurity) {
		if name == protocol.OpSecurityKeyDistribute {
			continue
		}
		if !selected[name] {
			t.Errorf("security operation %q is never fetched, so nothing a relay holds of it is ever read", name)
		}
	}
}

// The team-policy entity query must cover every entity type the team-policy
// projection consumes, for the same reason.
func TestTeamPolicyEntityFiltersCoverEveryProjectedEntity(t *testing.T) {
	set, err := TeamPolicyEntityFilters(testRepository, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	if len(set.Filters) != 1 {
		t.Fatalf("got %d filters, want 1", len(set.Filters))
	}
	topics := map[string]bool{}
	for _, topic := range set.Filters[0].Tags[protocol.TagTopic] {
		topics[topic] = true
	}
	for _, entity := range []protocol.EntityType{protocol.EntityOrganization, protocol.EntityTeam, protocol.EntityRoleGrantSnapshot} {
		if !topics[entity.Topic()] {
			t.Errorf("team policy query omits %q", entity.Topic())
		}
	}
}
