package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

func viewCLISigner(t *testing.T) gonostr.SecretKey {
	t.Helper()
	var signer gonostr.SecretKey
	signer[31] = 63
	t.Setenv("NOSTR_PRIVATE_KEY", signer.Hex())
	t.Setenv("MANIFEST_RECIPIENT", signer.Public().Hex())
	return signer
}

func viewCLIFixture(t *testing.T, signer gonostr.SecretKey) (repository, policy, policyEvent, team string) {
	t.Helper()
	author := signer.Public().Hex()
	repository = "30617:" + author + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	organization, err := protocol.EntityCoordinate(protocol.EntityOrganization, author, repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	if team, err = protocol.EntityCoordinate(protocol.EntityTeam, author, organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	return repository, "30910:" + author + ":" + policyD, strings.Repeat("c", 64), team
}

func writeViewFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "view.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// viewCLIDocument is the minimum a caller has to write. Everything the CLI can
// derive -- schema, scope token, action, owner, visibility, and the stable
// coordinate -- is absent on purpose, because that is the path most authors
// will take.
func viewCLIDocument(extra string) string {
	body := `{"id":"my-work","name":"My work","time_zone":"America/Vancouver",` +
		`"filter":{"kind":"predicate","predicate":{"field":"status","operator":"in","values":["todo"]}},` +
		`"display":{"layout":"list","columns":["title","status"],"density":"comfortable"}`
	if extra != "" {
		body += "," + extra
	}
	return body + "}"
}

func TestViewValidateCLIFillsPinsAndCanonicalizes(t *testing.T) {
	signer := viewCLISigner(t)
	repository, policy, policyEvent, _ := viewCLIFixture(t, signer)
	path := writeViewFile(t, viewCLIDocument(""))
	output, err := runWorkflowCLI("view", "validate", path, "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--author", signer.Public().Hex())
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope viewValidationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if !envelope.Valid || envelope.Schema != viewValidationSchema {
		t.Fatalf("envelope=%#v", envelope)
	}
	want, err := protocol.SavedViewCoordinate(signer.Public().Hex(), protocol.ViewScopePersonal, repository, "my-work")
	if err != nil {
		t.Fatal(err)
	}
	if envelope.Coordinate != want || envelope.Scope != string(protocol.ViewScopePersonal) {
		t.Fatalf("identity = %s/%s", envelope.Coordinate, envelope.Scope)
	}
	if envelope.Action != string(protocol.SavedViewActionCreate) || envelope.Owner != signer.Public().Hex() {
		t.Fatalf("action=%s owner=%s", envelope.Action, envelope.Owner)
	}
	if len(envelope.FilterDigest) != 64 {
		t.Fatalf("filter digest = %q", envelope.FilterDigest)
	}

	// A malformed AST is refused locally, before a signature or a coordinate is
	// committed to it.
	broken := writeViewFile(t, `{"id":"my-work","name":"My work","time_zone":"America/Vancouver","filter":{"kind":"and","children":[{"kind":"predicate","predicate":{"field":"status","operator":"in","values":["todo"]}}]},"display":{"layout":"list","columns":["title"],"density":"compact"}}`)
	if output, err := runWorkflowCLI("view", "validate", broken, "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--author", signer.Public().Hex()); err == nil {
		t.Fatalf("a one-child conjunction validated: %s", output)
	}
}

// A dry-run create signs the canonical entity and submits nothing. The signed
// bytes are what a service would republish, so this is where the CLI's
// canonicalization is proven rather than assumed.
func TestViewCreateCLIDryRunSignsTheCanonicalEntity(t *testing.T) {
	signer := viewCLISigner(t)
	repository, policy, policyEvent, _ := viewCLIFixture(t, signer)
	path := writeViewFile(t, viewCLIDocument(""))

	output, err := runWorkflowCLI("view", "create", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if envelope.Schema != viewResultSchema || !envelope.DryRun || len(envelope.Events) != 1 {
		t.Fatalf("envelope=%#v", envelope)
	}
	if envelope.Operation != "view-create" {
		t.Fatalf("operation = %q, want view-create for a personal view", envelope.Operation)
	}
	entityEvent := envelope.Events[0]
	entity, err := protocol.ValidateCollaborationEntityEvent(entityEvent)
	if err != nil {
		t.Fatal(err)
	}
	if entity.Type != protocol.EntitySavedView || entity.Scope != repository || entity.ID != "personal.my-work" {
		t.Fatalf("entity identity = %s/%s/%s", entity.Type, entity.Scope, entity.ID)
	}
	payload, err := protocol.DecodeSavedView(*entity)
	if err != nil {
		t.Fatal(err)
	}
	if payload.Owner != signer.Public().Hex() || payload.Action != protocol.SavedViewActionCreate {
		t.Fatalf("payload identity = %s/%s", payload.Owner, payload.Action)
	}
	if entityEvent.PubKey.Hex() != signer.Public().Hex() {
		t.Fatalf("the view must be signed by the caller, got %s", entityEvent.PubKey.Hex())
	}
}

// A shared document goes out under view/share, not view/create. One command
// opens every scope; the two methods stay distinct because the authority behind
// them is.
func TestViewCreateCLIChoosesShareForSharedScopes(t *testing.T) {
	signer := viewCLISigner(t)
	repository, policy, policyEvent, team := viewCLIFixture(t, signer)

	for name, test := range map[string]struct {
		extra string
		scope protocol.ViewScope
		token func() string
	}{
		"team view": {
			extra: `"scope":"team"`, scope: protocol.ViewScopeTeam,
			token: func() string { return team },
		},
		"repository view": {
			extra: `"scope":"repository"`, scope: protocol.ViewScopeRepository,
			token: func() string { return repository },
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := writeViewFile(t, viewCLIDocument(test.extra))
			args := []string{"view", "create", path, "--json", "--dry-run",
				"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent}
			if test.scope == protocol.ViewScopeTeam {
				args = append(args, "--team", team)
			}
			output, err := runWorkflowCLI(args...)
			if err != nil {
				t.Fatalf("err=%v output=%s", err, output)
			}
			var envelope teamPolicyEnvelope
			if err := json.Unmarshal([]byte(output), &envelope); err != nil {
				t.Fatalf("output=%s err=%v", output, err)
			}
			if envelope.Operation != "view-share" {
				t.Fatalf("operation = %q, want view-share for a %s view", envelope.Operation, test.scope)
			}
			entity, err := protocol.ValidateCollaborationEntityEvent(envelope.Events[0])
			if err != nil {
				t.Fatal(err)
			}
			if entity.Scope != test.token() {
				t.Fatalf("entity anchored at %s", entity.Scope)
			}
			payload, err := protocol.DecodeSavedView(*entity)
			if err != nil {
				t.Fatal(err)
			}
			if payload.Action != protocol.SavedViewActionShare || payload.Scope != test.scope {
				t.Fatalf("payload = %s/%s", payload.Action, payload.Scope)
			}
		})
	}
}

// An update requires the compare-and-swap token, and the tombstone a delete
// signs restates the identity the coordinate names.
func TestViewUpdateAndDeleteCLIRequireTheirTokens(t *testing.T) {
	signer := viewCLISigner(t)
	repository, policy, policyEvent, _ := viewCLIFixture(t, signer)
	path := writeViewFile(t, viewCLIDocument(""))
	previous := strings.Repeat("d", 64)

	if output, err := runWorkflowCLI("view", "update", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent); err == nil {
		t.Fatalf("an update without --expected-event-id was accepted: %s", output)
	}
	output, err := runWorkflowCLI("view", "update", path, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--expected-event-id", previous)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	payload, err := protocol.DecodeSavedView(*mustEntity(t, envelope))
	if err != nil {
		t.Fatal(err)
	}
	if payload.Action != protocol.SavedViewActionUpdate || payload.PreviousEventID != previous {
		t.Fatalf("update payload = %s/%s", payload.Action, payload.PreviousEventID)
	}

	coordinate, err := protocol.SavedViewCoordinate(signer.Public().Hex(), protocol.ViewScopePersonal, repository, "my-work")
	if err != nil {
		t.Fatal(err)
	}
	if output, err := runWorkflowCLI("view", "delete", coordinate, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent); err == nil {
		t.Fatalf("a delete without --expected-event-id was accepted: %s", output)
	}
	output, err = runWorkflowCLI("view", "delete", coordinate, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--expected-event-id", previous)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if envelope.Operation != "view-delete" {
		t.Fatalf("operation = %q", envelope.Operation)
	}
	tombstone, err := protocol.DecodeSavedView(*mustEntity(t, envelope))
	if err != nil {
		t.Fatal(err)
	}
	if !tombstone.Deleted() || tombstone.ViewCoordinate != coordinate || tombstone.PreviousEventID != previous {
		t.Fatalf("tombstone = %#v", tombstone)
	}
	if tombstone.Filter != nil || tombstone.Display != nil {
		t.Fatal("a tombstone carried a question")
	}
}

// The document is the author's statement: a flag may fill an absent field but
// never overrides one the file states.
func TestViewCLIRefusesFlagsThatContradictTheDocument(t *testing.T) {
	signer := viewCLISigner(t)
	repository, policy, policyEvent, _ := viewCLIFixture(t, signer)
	path := writeViewFile(t, viewCLIDocument(`"time_zone":"America/Vancouver","policy_event_id":"`+strings.Repeat("a", 64)+`"`))
	if output, err := runWorkflowCLI("view", "validate", path, "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--author", signer.Public().Hex()); err == nil {
		t.Fatalf("a contradicting flag was accepted: %s", output)
	}
}

// A subscription is one principal's own statement, pinned to the exact revision
// it subscribed to: a membership delta is only meaningful against one question,
// so an unpinned subscription is a usage error rather than a guess.
func TestViewSubscribeCLISignsOwnerIntent(t *testing.T) {
	signer := viewCLISigner(t)
	repository, policy, policyEvent, _ := viewCLIFixture(t, signer)
	coordinate, err := protocol.SavedViewCoordinate(signer.Public().Hex(), protocol.ViewScopePersonal, repository, "my-work")
	if err != nil {
		t.Fatal(err)
	}
	viewEvent := strings.Repeat("d", 64)

	if output, err := runWorkflowCLI("view", "subscribe", coordinate, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent); err == nil {
		t.Fatalf("a subscription without --view-event-id was accepted: %s", output)
	}

	output, err := runWorkflowCLI("view", "subscribe", coordinate, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--view-event-id", viewEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if envelope.Schema != viewIntentResultSchema || envelope.Operation != "view-subscribe" {
		t.Fatalf("envelope = %s/%s", envelope.Schema, envelope.Operation)
	}
	entity := mustEntity(t, envelope)
	if entity.Type != protocol.EntityViewUserIntent || entity.Scope != repository {
		t.Fatalf("entity identity = %s/%s", entity.Type, entity.Scope)
	}
	intent, err := protocol.DecodeViewUserIntent(*entity)
	if err != nil {
		t.Fatal(err)
	}
	if intent.Owner != signer.Public().Hex() || intent.ViewCoordinate != coordinate {
		t.Fatalf("intent identity = %s/%s", intent.Owner, intent.ViewCoordinate)
	}
	if intent.Subscription == nil || !intent.Subscription.Enabled || intent.Subscription.ViewEventID != viewEvent {
		t.Fatalf("subscription = %+v", intent.Subscription)
	}
	if intent.Subscription.Target.Type != protocol.ViewTargetPrincipal || intent.Subscription.Target.Principal != intent.Owner {
		t.Fatalf("target = %+v", intent.Subscription.Target)
	}

	// A Slack target carries an opaque reference and nothing else. There is no
	// flag on this command that could carry a webhook or a token.
	output, err = runWorkflowCLI("view", "subscribe", coordinate, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--view-event-id", viewEvent, "--slack-channel", "fleet/alerts")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	slack, err := protocol.DecodeViewUserIntent(*mustEntity(t, envelope))
	if err != nil {
		t.Fatal(err)
	}
	if slack.Subscription.Target.Type != protocol.ViewTargetSlackChannel || slack.Subscription.Target.ChannelRef != "fleet/alerts" {
		t.Fatalf("slack target = %+v", slack.Subscription.Target)
	}
	if slack.Subscription.Target.Principal != "" {
		t.Fatal("a channel target carried a principal")
	}
}

// Withdrawing an intent always succeeds a revision: turning off something that
// was never on is not a statement anybody made.
func TestViewIntentCLIWithdrawalRequiresItsPredecessor(t *testing.T) {
	signer := viewCLISigner(t)
	repository, policy, policyEvent, _ := viewCLIFixture(t, signer)
	coordinate, err := protocol.SavedViewCoordinate(signer.Public().Hex(), protocol.ViewScopePersonal, repository, "my-work")
	if err != nil {
		t.Fatal(err)
	}
	previous := strings.Repeat("e", 64)

	if output, err := runWorkflowCLI("view", "favorite", coordinate, "--json", "--dry-run", "--disable",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent); err == nil {
		t.Fatalf("an unfavorite with nothing to undo was accepted: %s", output)
	}
	output, err := runWorkflowCLI("view", "favorite", coordinate, "--json", "--dry-run", "--disable",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--expected-event-id", previous)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Operation != "view-unfavorite" {
		t.Fatalf("operation = %q", envelope.Operation)
	}
	intent, err := protocol.DecodeViewUserIntent(*mustEntity(t, envelope))
	if err != nil {
		t.Fatal(err)
	}
	if intent.Favorite || intent.PreviousEventID != previous || intent.Action != protocol.ViewIntentUnfavorite {
		t.Fatalf("unfavorite intent = %+v", intent)
	}

	// The entity is complete state, so a favorite that has a subscription
	// restates it. The flags exist for exactly that, and the service refuses a
	// successor that would silently drop the other half.
	output, err = runWorkflowCLI("view", "favorite", coordinate, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--expected-event-id", previous,
		"--keep-subscription-view-event-id", strings.Repeat("d", 64), "--keep-subscription-enabled")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	restated, err := protocol.DecodeViewUserIntent(*mustEntity(t, envelope))
	if err != nil {
		t.Fatal(err)
	}
	if !restated.Favorite || restated.Subscription == nil || !restated.Subscription.Enabled {
		t.Fatalf("restated intent = %+v", restated)
	}
}

func mustEntity(t *testing.T, envelope teamPolicyEnvelope) *protocol.CollaborationEntity {
	t.Helper()
	if len(envelope.Events) != 1 {
		t.Fatalf("envelope carries %d events", len(envelope.Events))
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(envelope.Events[0])
	if err != nil {
		t.Fatal(err)
	}
	return entity
}
