package taskfabric

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// These entity families all execute through OrderedBundlePublisher in
// production. Keeping the real ReliablePublisher at this boundary prevents a
// fake publisher from accepting a producer shape that the outbox rejects.
func TestOperationlessEntityFamiliesEnterTheStagedOutbox(t *testing.T) {
	ctx := context.Background()

	t.Run("workflow configuration", func(t *testing.T) {
		f := newWorkflowFixture(t)
		configuration := f.configuration("", "")
		event := f.signedEvent(t, configuration, f.ownerKey, f.at)
		bundle, err := f.preparer().PrepareWorkflowPublish(ctx, f.request(event, ""))
		if err != nil {
			t.Fatal(err)
		}
		publisher := unreachablePublisher(t, filepath.Join(t.TempDir(), "outbox.json"))
		defer publisher.Close()
		enqueueStagedBundles(t, ctx, publisher, []*MutationBundle{bundle})
	})

	t.Run("customer", func(t *testing.T) {
		var key gonostr.SecretKey
		key[31] = 23
		author := key.Public().Hex()
		repository := "30617:" + author + ":manifest"
		policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
		if err != nil {
			t.Fatal(err)
		}
		coordinate, err := protocol.CustomerCoordinate(author, repository, "acme")
		if err != nil {
			t.Fatal(err)
		}
		payload := protocol.CustomerV1{Schema: protocol.SchemaCustomerV1, ID: "acme", CustomerCoordinate: coordinate, Repository: repository, Policy: "30910:" + author + ":" + policyD, PolicyEventID: strings.Repeat("a", 64), Action: protocol.CustomerActionCreate, Name: "Acme", Tier: "standard"}
		event, err := manifestnostr.BuildCustomerEntityEvent(payload, time.Unix(1700000000, 0))
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		bundle := &MutationBundle{BundleID: "customer-staged", Repository: repository, ResourceKind: ResourceKindCustomer, ResourceID: coordinate, EntityEvent: event}
		publisher := unreachablePublisher(t, filepath.Join(t.TempDir(), "outbox.json"))
		defer publisher.Close()
		enqueueStagedBundles(t, ctx, publisher, []*MutationBundle{bundle})
	})

	t.Run("conversation origins", func(t *testing.T) {
		var key gonostr.SecretKey
		key[31] = 24
		author := key.Public().Hex()
		repository := "30617:" + author + ":manifest"
		policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
		if err != nil {
			t.Fatal(err)
		}
		payload := protocol.ConversationOriginsV1{Schema: protocol.SchemaConversationOriginsV1, Repository: repository, Policy: "30910:" + author + ":" + policyD, PolicyEventID: strings.Repeat("a", 64), Origins: []string{"https://support.slack.com"}}
		event, err := manifestnostr.BuildConversationOriginsEntityEvent(payload, time.Unix(1700000000, 0))
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		bundle := &MutationBundle{BundleID: "conversation-origins-staged", Repository: repository, ResourceKind: ResourceKindConversationOrigins, ResourceID: repository, EntityEvent: event}
		publisher := unreachablePublisher(t, filepath.Join(t.TempDir(), "outbox.json"))
		defer publisher.Close()
		enqueueStagedBundles(t, ctx, publisher, []*MutationBundle{bundle})
	})

	t.Run("sla policy", func(t *testing.T) {
		var key gonostr.SecretKey
		key[31] = 25
		author := key.Public().Hex()
		repository := "30617:" + author + ":manifest"
		policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
		if err != nil {
			t.Fatal(err)
		}
		payload := protocol.SLAPolicyV1{Schema: protocol.SchemaSLAPolicyV1, Repository: repository, Policy: "30910:" + author + ":" + policyD, PolicyEventID: strings.Repeat("a", 64), Tiers: []protocol.SLATierTargetV1{{Tier: "standard", ResponseSeconds: 3600, ResolutionSeconds: 86400}}}
		event, err := manifestnostr.BuildSLAPolicyEntityEvent(payload, time.Unix(1700000000, 0))
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		bundle := &MutationBundle{BundleID: "sla-policy-staged", Repository: repository, ResourceKind: ResourceKindSLAPolicy, ResourceID: repository, EntityEvent: event}
		publisher := unreachablePublisher(t, filepath.Join(t.TempDir(), "outbox.json"))
		defer publisher.Close()
		enqueueStagedBundles(t, ctx, publisher, []*MutationBundle{bundle})
	})

	t.Run("routing rules", func(t *testing.T) {
		var key gonostr.SecretKey
		key[31] = 26
		author := key.Public().Hex()
		repository := "30617:" + author + ":manifest"
		policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
		if err != nil {
			t.Fatal(err)
		}
		payload := protocol.RoutingRulesV1{Schema: protocol.SchemaRoutingRuleV1, Repository: repository, Policy: "30910:" + author + ":" + policyD, PolicyEventID: strings.Repeat("a", 64), Rules: []protocol.RoutingRuleV1{{ID: "catch-all", Route: protocol.RoutingRouteV1{Queue: "triage", Reason: protocol.IntakeReasonOwnedElsewhere, OwnerType: protocol.RoutingOwnerPrincipal, Principal: strings.Repeat("b", 64)}}}}
		event, err := manifestnostr.BuildRoutingRulesEntityEvent(payload, time.Unix(1700000000, 0))
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		bundle := &MutationBundle{BundleID: "routing-rules-staged", Repository: repository, ResourceKind: ResourceKindRoutingRules, ResourceID: repository, EntityEvent: event}
		publisher := unreachablePublisher(t, filepath.Join(t.TempDir(), "outbox.json"))
		defer publisher.Close()
		enqueueStagedBundles(t, ctx, publisher, []*MutationBundle{bundle})
	})

	t.Run("saved view", func(t *testing.T) {
		f := newSavedViewFixture(t)
		payload := f.view(t, f.owner, protocol.ViewScopePersonal, "assigned", "")
		event := f.sign(t, payload, f.ownerKey, f.at)
		bundle, err := f.preparer.PrepareSavedViewCreate(ctx, f.request(event, ""))
		if err != nil {
			t.Fatal(err)
		}
		publisher := unreachablePublisher(t, filepath.Join(t.TempDir(), "outbox.json"))
		defer publisher.Close()
		enqueueStagedBundles(t, ctx, publisher, []*MutationBundle{bundle})
	})

	t.Run("grant operation and snapshot", func(t *testing.T) {
		f := newTeamPolicyFixture(t)
		f.withTeam(t, protocol.VisibilityPublic, 0, "")
		grant := f.grantEvent(t, f.member)
		request := f.request(grant)
		request.GrantSnapshotEvent = f.grantSnapshot(t, grant.ID.Hex(), f.authorityKey)
		group, err := f.preparer().PrepareGrantIssue(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		if len(group.Bundles) != 2 || len(group.Bundles[0].Operations) != 1 || group.Bundles[1].EntityEvent == nil {
			t.Fatalf("grant group did not contain operation-only then entity-only bundles: %#v", group.Bundles)
		}
		publisher := unreachablePublisher(t, filepath.Join(t.TempDir(), "outbox.json"))
		defer publisher.Close()
		enqueueStagedBundles(t, ctx, publisher, group.Bundles)
	})
}
