package indexer

import (
	"fmt"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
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

// Every project-health operation the protocol defines must be one this indexer
// asks relays for.
//
// A project's health is an append-only stream, so an unfetched update is not a
// stale field but a missing entry: the fold would settle on an older winner and
// report it as current with no evidence that anything was missing.
func TestEveryProjectHealthOperationIsFetchedByTheIndexer(t *testing.T) {
	selected := map[protocol.OperationName]bool{}
	for _, name := range projectHealthOperations() {
		if domain, ok := name.Domain(); !ok || domain != protocol.DomainProjectHealth {
			t.Errorf("selector %q is not a project-health operation", name)
		}
		if selected[name] {
			t.Errorf("selector %q is listed twice", name)
		}
		selected[name] = true
	}
	for _, name := range protocol.DomainOperations(protocol.DomainProjectHealth) {
		if !selected[name] {
			t.Errorf("project-health operation %q is never fetched, so nothing a relay holds of it is ever read", name)
		}
	}
	set, err := OperationFilters(testRepository, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	for _, filter := range set.Filters {
		for _, topic := range filter.Tags[protocol.TagTopic] {
			if topic == protocol.DomainProjectHealth.Topic() {
				return
			}
		}
	}
	t.Fatal("the operation query has no project-health filter, so no health update ever reaches a workspace")
}

// The project-family entity types must be fetched at the repository anchor
// their builder writes into the `a` tag. Projects and initiatives are
// repository-anchored precisely so a fresh workspace can find them without
// knowing any project coordinate first.
func TestProjectFamilyEntitiesAreFetchedAtTheRepositoryAnchor(t *testing.T) {
	plan, err := EntityQueryPlan(testRepository, EntityScopes{}, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	topics := map[string]bool{}
	for _, set := range plan {
		for _, filter := range set.Filters {
			addresses := filter.Tags[protocol.TagAddress]
			if len(addresses) != 1 || addresses[0] != testRepository {
				continue
			}
			for _, topic := range filter.Tags[protocol.TagTopic] {
				topics[topic] = true
			}
		}
	}
	for _, entity := range []protocol.EntityType{protocol.EntityProject, protocol.EntityInitiative} {
		if !topics[entity.Topic()] {
			t.Errorf("entity family %q is never fetched at the repository anchor", entity.Topic())
		}
	}
}

// projectedEntityFamilies is every collaboration entity family Ingest routes to
// a typed projection, paired with the anchor family its `a` tag carries. The
// pairing is the whole point: a family fetched at the wrong anchor is fetched
// at no anchor, because a relay matches the tag exactly.
//
// This map used to be hand-maintained, and being hand-maintained is what let
// the same defect land three times. A family added to verify.go's routing
// switch and forgotten here was a family this rule then declined to check, so
// the rule reported healthy about a question it had never been asked: it held
// 12 of the 27 families the indexer actually projects when nostrig-o447 counted
// them. TestProjectedEntityFamiliesAreDerivedFromTheRoutingSwitch now reads the
// routing switch itself and fails if this map is not exactly it, so the anchor
// beside each entry is the only thing left to state by hand.
var projectedEntityFamilies = map[protocol.EntityType]string{
	protocol.EntityMemorySnapshot:        "repository",
	protocol.EntityFormula:               "repository",
	protocol.EntityMoleculeRun:           "repository",
	protocol.EntityOrganization:          "repository",
	protocol.EntityTeam:                  "organization",
	protocol.EntityRoleGrantSnapshot:     "team",
	protocol.EntityWorkflowConfiguration: "repository+team",
	// A template is anchored at its scope token, exactly as a workflow
	// configuration is: the repository for a repository template, the team
	// coordinate for a team one. Both anchors have to be asked for, or one whole
	// scope of templates is fetched from nowhere.
	protocol.EntityTemplate: "repository+team",
	// A saved view is anchored at its scope token: the repository for personal
	// and repository views, the team coordinate for team views. Both anchors
	// have to be asked for, or one whole scope of views is fetched from nowhere.
	protocol.EntitySavedView: "repository+team",
	// A per-user intent is repository-anchored in every case, including intents
	// about team views: it belongs to a principal, not to a team.
	protocol.EntityViewUserIntent: "repository",
	// The identity families are repository-anchored: an authority's scope is the
	// repository with entity id "current", and a binding's is the repository with
	// the subject hash as its id. They belong in this map because Ingest routes
	// both to typed projections, and because nostrig-psoq found them fetched at no
	// anchor at all -- the exact failure this rule exists to catch. Nothing else
	// writes those projections, so the omission made `manifest identity list`
	// answer "none" for a configured repository and `manifest identity daemon`
	// refuse to start.
	protocol.EntityIdentityAuthority: "repository",
	protocol.EntityIdentityBinding:   "repository",
	// A project-family entity is repository-anchored even when it names a team:
	// the team is planning metadata a project may change, and a coordinate that
	// moved with it would break every task already pointing at the project.
	protocol.EntityProject:    "repository",
	protocol.EntityInitiative: "repository",
	// The customer/triage tables are repository-wide replaceable lineages.
	protocol.EntityCustomer:            "repository",
	protocol.EntityConversationOrigins: "repository",
	protocol.EntitySLAPolicy:           "repository",
	protocol.EntityRoutingRules:        "repository",
	// The two enforcement tables, repository-wide with a fixed entity id. They
	// are here because nostrig-o447 found them fetched at no anchor at all --
	// the identical failure nostrig-psoq found in identity, in the identical
	// place, surviving the identical rule because this map did not name them.
	// A signed ceiling that is never observed refuses nothing, and a retention
	// window that is never observed makes compaction refuse forever.
	protocol.EntityAbuseBudget:     "repository",
	protocol.EntityRetentionPolicy: "repository",
	// The repository policy is the anchor every other authorization decides
	// against. It is repository-anchored with the fixed entity id "current", so
	// a workspace that knows only its repository can ask for it.
	protocol.EntityPolicy: "repository",
	// A cycle is anchored at whichever scope it is planned in, exactly as a
	// workflow configuration is, and a dashboard follows the saved-view rule.
	// Both anchors have to be asked for or one whole scope is fetched from
	// nowhere.
	protocol.EntityCycle:     "repository+team",
	protocol.EntityDashboard: "repository+team",
	// Repository-wide owner-signed state about who may integrate: there is no
	// team or personal app.
	protocol.EntityAppRegistration: "repository",
	// An intake request is repository-anchored and carries no team: the
	// requester is asking which team should own it.
	protocol.EntityIntake:              "repository",
	protocol.EntityIntakeConfiguration: "repository",
	// Owner-keyed notification state belongs to a principal, never to a team,
	// even when what it mutes is a team's.
	protocol.EntityNotificationPreferences: "repository",
	protocol.EntityInboxState:              "repository",
}

// Every entity family the indexer projects must be one the entity query plan
// asks relays for, at the anchor coordinate the family's own builder writes
// into its `a` tag.
//
// This is the rule nostrig-cog broke. The team-policy query filtered on the
// repository while a team entity is anchored at its organization and a role
// grant at its team, so a relay holding signed grant evidence matched nothing:
// the coordinator published it, the relay stored it, and every read-side
// resolver decided as though no team policy existed.
func TestEntityQueryPlanFetchesEveryProjectedFamilyAtItsAnchor(t *testing.T) {
	scopes := EntityScopes{Organizations: []string{ruleOrganization(t)}, Teams: []string{ruleTeam(t)}}
	plan, err := EntityQueryPlan(testRepository, scopes, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	// anchorsByTopic records which anchor family each topic was asked for at.
	anchorsByTopic := map[string]map[string]bool{}
	for _, set := range plan {
		if set.Stream != indexstore.RelayStreamEntities {
			t.Fatalf("entity plan produced stream %q", set.Stream)
		}
		if len(set.Filters) != 1 {
			t.Fatalf("plan entry has %d filters, want 1", len(set.Filters))
		}
		addresses := set.Filters[0].Tags[protocol.TagAddress]
		if len(addresses) != 1 {
			t.Fatalf("plan entry names %d scopes, want exactly 1 so its digest is stable", len(addresses))
		}
		anchor := ruleAnchorFamily(t, addresses[0], scopes)
		for _, topic := range set.Filters[0].Tags[protocol.TagTopic] {
			if anchorsByTopic[topic] == nil {
				anchorsByTopic[topic] = map[string]bool{}
			}
			anchorsByTopic[topic][anchor] = true
		}
	}
	for entity, wantAnchors := range projectedEntityFamilies {
		got := anchorsByTopic[entity.Topic()]
		if len(got) == 0 {
			t.Errorf("entity family %q is never fetched, so nothing a relay holds of it is ever read", entity.Topic())
			continue
		}
		for _, want := range strings.Split(wantAnchors, "+") {
			if !got[want] {
				t.Errorf("entity family %q is never fetched at its %s anchor", entity.Topic(), want)
			}
		}
	}
}

// A fresh workspace knows only its repository, so the plan it can run before
// discovering anything must ask only repository-anchored questions -- and must
// include organizations, because they are the one team-policy family anchored
// at the repository and therefore the only entry point into the rest.
func TestEntityQueryPlanWithoutDiscoveryIsRepositoryAnchoredAndReachesOrganizations(t *testing.T) {
	plan, err := EntityQueryPlan(testRepository, EntityScopes{}, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	// Every query a fresh workspace can run must be answerable with no prior
	// knowledge, which means every one of them is anchored at the repository.
	// How many there are is a layering decision -- notification state is a
	// separate set so the landed round's digest, and therefore its cursor, does
	// not move -- but the anchor rule is not.
	topics := map[string]bool{}
	for _, set := range plan {
		addresses := set.Filters[0].Tags[protocol.TagAddress]
		if len(addresses) != 1 || addresses[0] != testRepository {
			t.Fatalf("undiscovered plan anchors at %v", addresses)
		}
		for _, topic := range set.Filters[0].Tags[protocol.TagTopic] {
			topics[topic] = true
		}
	}
	if !topics[protocol.EntityOrganization.Topic()] {
		t.Fatal("the undiscovered plan omits organizations, so discovery can never start")
	}
	if topics[protocol.EntityTeam.Topic()] || topics[protocol.EntityRoleGrantSnapshot.Topic()] {
		t.Fatal("the undiscovered plan asks for scope-anchored families at the repository, which matches nothing")
	}
}

// Discovering one more team must not disturb the queries already running for
// the teams before it: a FilterSet's digest is its cursor and coverage
// identity, and nothing prunes a superseded digest's evidence.
func TestEntityQueryPlanKeepsDiscoveredScopeDigestsStable(t *testing.T) {
	first, err := EntityQueryPlan(testRepository, EntityScopes{Teams: []string{ruleTeam(t)}}, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := EntityQueryPlan(testRepository, EntityScopes{Teams: []string{ruleTeam(t), ruleSecondTeam(t)}}, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	// Each discovered team contributes its own per-anchor sets: the mixed
	// team-anchored round, plus the template-only round, which is separate
	// precisely so that adding templates could not change any landed round's
	// digest.
	if len(second) != len(first)+2 {
		t.Fatalf("plan grew from %d to %d queries", len(first), len(second))
	}
	digests := map[string]bool{}
	for _, set := range second {
		digests[set.Digest] = true
	}
	for _, set := range first {
		if !digests[set.Digest] {
			t.Fatalf("digest %s was discarded when a second team was discovered", set.Digest)
		}
	}
}

// A coordinate that does not parse as its family is refused rather than sent to
// a relay: it can only match nothing, and silently matching nothing is the
// defect being fixed.
func TestEntityQueryPlanRefusesUnparseableScopes(t *testing.T) {
	if _, err := EntityQueryPlan(testRepository, EntityScopes{Teams: []string{testRepository}}, QueryBounds{}); err == nil {
		t.Fatal("a repository coordinate was accepted as a team scope")
	}
	if _, err := EntityQueryPlan(testRepository, EntityScopes{Organizations: []string{"not-a-coordinate"}}, QueryBounds{}); err == nil {
		t.Fatal("a malformed organization coordinate was accepted")
	}
	overflow := make([]string, 0, MaxEntityScopesPerFamily+1)
	for index := 0; index <= MaxEntityScopesPerFamily; index++ {
		coordinate, err := protocol.EntityCoordinate(protocol.EntityOrganization, ruleOwner, testRepository, fmt.Sprintf("org%d", index))
		if err != nil {
			t.Fatal(err)
		}
		overflow = append(overflow, coordinate)
	}
	if _, err := EntityQueryPlan(testRepository, EntityScopes{Organizations: overflow}, QueryBounds{}); err == nil {
		t.Fatalf("%d organization scopes were accepted without refusal", len(overflow))
	}
}

// A notification delivery must never be requested from a relay by repository.
//
// It exists only inside a NIP-59 gift wrap, so a public filter for it could
// only ever surface a contract violation -- and worse, asking for one would
// tell the relay that this repository has notifications worth fetching. This is
// the same rule that excludes security/key-distribute, one domain over.
func TestNotificationDeliveryIsNeverRequestedPublicly(t *testing.T) {
	set, err := OperationFilters(testRepository, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	for _, filter := range set.Filters {
		for _, topic := range filter.Tags[protocol.TagTopic] {
			if topic == protocol.DomainNotification.Topic() {
				t.Fatal("the public operation query asks for the notification domain")
			}
		}
		for _, selector := range filter.Tags[protocol.TagOp] {
			if selector == string(protocol.OpNotificationDeliver) {
				t.Fatal("the public operation query asks for notification/deliver")
			}
		}
	}
}

// The recipient's own gift-wrap query names nothing but the recipient.
//
// Every other tag would be a fact about what this person is being told: a
// repository says which project they work on, a topic or an operation says a
// notification is what they are fetching, a rule or a channel says what kind.
// The wrap exists so a relay learns only that somebody is collecting their own
// mail.
func TestNotificationGiftWrapQueryLeaksNothingButTheRecipient(t *testing.T) {
	recipient := ruleOwner
	set, err := NotificationGiftWrapFilters(recipient, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	if set.Stream != indexstore.RelayStreamPrivateNotifications {
		t.Fatalf("gift wrap stream = %q", set.Stream)
	}
	if len(set.Filters) != 1 {
		t.Fatalf("gift wrap query has %d filters, want 1", len(set.Filters))
	}
	filter := set.Filters[0]
	if len(filter.Kinds) != 1 || int(filter.Kinds[0]) != protocol.KindGiftWrap {
		t.Fatalf("gift wrap kinds = %v", filter.Kinds)
	}
	if len(filter.Tags) != 1 {
		t.Fatalf("gift wrap query carries %d tag families, want only the recipient", len(filter.Tags))
	}
	recipients := filter.Tags[protocol.TagPubKey]
	if len(recipients) != 1 || recipients[0] != recipient {
		t.Fatalf("gift wrap recipients = %v", recipients)
	}
	for _, forbidden := range []string{protocol.TagAddress, protocol.TagTopic, protocol.TagOp, protocol.TagD, protocol.TagSchema} {
		if values, present := filter.Tags[forbidden]; present {
			t.Fatalf("gift wrap query carries a %q tag: %v", forbidden, values)
		}
	}
	if _, err := NotificationGiftWrapFilters("not-a-key", QueryBounds{}); err == nil {
		t.Fatal("a malformed recipient was accepted into a relay query")
	}
}

// Owner-keyed notification state is fetched at the repository anchor, and in a
// query of its own.
//
// The separation is the load-bearing part. A FilterSet's digest is its cursor
// and coverage identity, so folding these topics into the landed
// repository-anchored set would change that identity, discard the resumption
// evidence of everything already fetched through it, and strand the superseded
// digest's coverage row as a permanently open incompleteness.
func TestNotificationStateIsFetchedAtTheRepositoryAnchorInItsOwnSet(t *testing.T) {
	landed, err := CollaborationEntityFilters(testRepository, RepositoryAnchoredEntities(), QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := EntityQueryPlan(testRepository, EntityScopes{}, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	if plan[0].Digest != landed.Digest {
		t.Fatal("adding notification state moved the landed repository round's digest, discarding its cursor")
	}

	found := map[string]bool{}
	for _, set := range plan {
		addresses := set.Filters[0].Tags[protocol.TagAddress]
		for _, topic := range set.Filters[0].Tags[protocol.TagTopic] {
			if topic != protocol.EntityNotificationPreferences.Topic() && topic != protocol.EntityInboxState.Topic() {
				continue
			}
			if len(addresses) != 1 || addresses[0] != testRepository {
				t.Fatalf("notification state is fetched at %v, not the repository", addresses)
			}
			if set.Digest == landed.Digest {
				t.Fatal("notification state was folded into the landed repository round")
			}
			found[topic] = true
		}
	}
	for _, entity := range NotificationStateRepositoryAnchoredEntities() {
		if !found[entity.Topic()] {
			t.Errorf("entity family %q is never fetched, so nothing a relay holds of it is ever read", entity.Topic())
		}
	}

	// Discovering a team must not disturb either repository-anchored digest.
	discovered, err := EntityQueryPlan(testRepository, EntityScopes{
		Organizations: []string{ruleOrganization(t)}, Teams: []string{ruleTeam(t)},
	}, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	digests := map[string]bool{}
	for _, set := range discovered {
		digests[set.Digest] = true
	}
	for _, set := range plan {
		if !digests[set.Digest] {
			t.Fatalf("digest %s was discarded when a team was discovered", set.Digest)
		}
	}
}

const ruleOwner = "aa11bb22cc33dd44ee55ff6600112233445566778899aabbccddeeff00112233"

func ruleOrganization(t *testing.T) string {
	t.Helper()
	coordinate, err := protocol.EntityCoordinate(protocol.EntityOrganization, ruleOwner, testRepository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

func ruleTeam(t *testing.T) string {
	t.Helper()
	coordinate, err := protocol.EntityCoordinate(protocol.EntityTeam, ruleOwner, ruleOrganization(t), "fleet")
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

func ruleSecondTeam(t *testing.T) string {
	t.Helper()
	coordinate, err := protocol.EntityCoordinate(protocol.EntityTeam, ruleOwner, ruleOrganization(t), "boats")
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}

func ruleAnchorFamily(t *testing.T, coordinate string, scopes EntityScopes) string {
	t.Helper()
	if coordinate == testRepository {
		return "repository"
	}
	for _, organization := range scopes.Organizations {
		if coordinate == organization {
			return "organization"
		}
	}
	for _, team := range scopes.Teams {
		if coordinate == team {
			return "team"
		}
	}
	t.Fatalf("query anchored at %q, which is neither the repository nor a discovered scope", coordinate)
	return ""
}
