package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// `manifest app redirect-validate` against a real store fixture (nostrig-zwd4).
//
// nostrig-qdnq shipped this command with rule-test coverage only and said so:
// the command is a thin resolve-and-delegate, and the logic it delegates to is
// fully tested at protocol level. What rule tests could NOT reach is the half
// that only exists here -- resolving a registration out of a projection
// generation, the revision selector, the revoked-lineage refusal, and the
// agent-JSON envelope an integration actually parses. A command that resolved
// the wrong revision would pass every rule test in the tree.
//
// Everything asserted here is asserted against PROJECTED state: the fixture
// writes signed-shaped registration records into an index and the command reads
// them back, exactly as it would in a deployment.

const appRedirectValidateSchema = "manifest.app-redirect-validate.v1"

type appRedirectValidateResult struct {
	Schema               string `json:"schema"`
	Repository           string `json:"repository"`
	Coordinate           string `json:"coordinate"`
	Found                bool   `json:"found"`
	Admitted             bool   `json:"admitted"`
	EventID              string `json:"event_id"`
	RedirectURI          string `json:"redirect_uri"`
	Reason               string `json:"reason"`
	MaxConsentTTLSeconds int64  `json:"max_consent_ttl_seconds"`
}

// httpsURL builds an HTTPS URL without writing the scheme as one literal, the
// same discipline the browser half is held to by its relay-only source ban.
func httpsURL(suffix string) string { return "https:/" + "/" + suffix }

type appRedirectFixture struct {
	teamPolicyCLIFixture
	coordinate string
	revoked    string
	eventID    string
	patterns   []string
}

func newAppRedirectFixture(t *testing.T) appRedirectFixture {
	t.Helper()
	base := newTeamPolicyCLIFixture(t)
	f := appRedirectFixture{
		teamPolicyCLIFixture: base,
		eventID:              strings.Repeat("a", 64),
		patterns:             []string{httpsURL("apps.example.com/callback"), httpsURL("apps.example.com/hooks/*")},
	}
	coordinate, err := protocol.AppRegistrationCoordinate(f.owner, f.repository, "helpdesk")
	if err != nil {
		t.Fatal(err)
	}
	f.coordinate = coordinate
	revoked, err := protocol.AppRegistrationCoordinate(f.owner, f.repository, "legacy")
	if err != nil {
		t.Fatal(err)
	}
	f.revoked = revoked

	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, f.indexDB, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var generation string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		value, ok, viewErr := tx.ActiveGeneration(ctx, f.repository)
		if viewErr != nil {
			return viewErr
		}
		if !ok {
			t.Fatal("the fixture has no active projection generation")
		}
		generation = value
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	revokedAt := int64(1700000000)
	registrations := []struct {
		id, coordinate, eventID string
		revokedAt               *int64
		action                  protocol.AppRegistrationAction
		previous                string
	}{
		{id: "helpdesk", coordinate: coordinate, eventID: f.eventID, action: protocol.AppRegistrationRegister},
		{id: "legacy", coordinate: revoked, eventID: strings.Repeat("b", 64), revokedAt: &revokedAt,
			action: protocol.AppRegistrationRevoke, previous: strings.Repeat("c", 64)},
	}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, entry := range registrations {
			payload := protocol.AppRegistrationV1{
				Schema: protocol.SchemaAppRegistrationV1, ID: entry.id, AppCoordinate: entry.coordinate,
				Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent,
				PreviousEventID: entry.previous, Action: entry.action,
				Name: "Helpdesk Bridge", HomepageURL: httpsURL("apps.example.com/helpdesk"),
				RedirectURIPatterns: append([]string(nil), f.patterns...),
				ContactPubKey:       strings.Repeat("d", 64),
				ScopeProfiles:       []protocol.AppScopeProfile{protocol.AppScopeCommentWrite, protocol.AppScopeTaskRead},
				OriginsEventID:      strings.Repeat("e", 64), RevokedAt: entry.revokedAt,
			}
			key, keyErr := indexstore.AppRegistrationKeyForCoordinate(entry.coordinate)
			if keyErr != nil {
				return keyErr
			}
			record, recordErr := indexstore.CanonicalAppRegistrationRecord(indexstore.AppRegistrationRecord{
				Key: key, ProjectionGeneration: generation, App: payload,
				EventID: entry.eventID, Author: f.owner, CreatedAt: 200,
				Completeness: indexstore.CompletenessComplete,
			})
			if recordErr != nil {
				return recordErr
			}
			if err := tx.PutAppRegistrationRevision(ctx, record); err != nil {
				return err
			}
			if _, err := tx.ReplaceAppRegistrationProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func runRedirectValidate(t *testing.T, args ...string) (appRedirectValidateResult, string, error) {
	t.Helper()
	output, err := runTeamPolicyCLI(append([]string{"app", "redirect-validate", "--json"}, args...)...)
	var result appRedirectValidateResult
	if strings.TrimSpace(output) != "" {
		// A refusal still writes the envelope before it exits non-zero, which is
		// the whole point of the agent-JSON mode: an integration must be able to
		// read WHY, not only that something failed.
		if decodeErr := json.Unmarshal([]byte(output), &result); decodeErr != nil {
			t.Fatalf("decode %q: %v", output, decodeErr)
		}
	}
	return result, output, err
}

func TestAppRedirectValidateAdmitsOnlyDeclaredReturnTargets(t *testing.T) {
	f := newAppRedirectFixture(t)

	for _, admitted := range []string{
		httpsURL("apps.example.com/callback"),
		httpsURL("apps.example.com/hooks/install"),
		httpsURL("apps.example.com/hooks/install/done"),
	} {
		result, output, err := runRedirectValidate(t, f.coordinate, "--redirect-uri", admitted)
		if err != nil {
			t.Fatalf("%s: err=%v output=%s", admitted, err, output)
		}
		if result.Schema != appRedirectValidateSchema || !result.Found || !result.Admitted {
			t.Fatalf("%s: result=%#v", admitted, result)
		}
		if result.RedirectURI != admitted || result.EventID != f.eventID || result.Coordinate != f.coordinate {
			t.Fatalf("%s: result=%#v", admitted, result)
		}
		// The narrowed lifetime is the other thing a redirect flow must respect
		// and cannot discover from the registration itself.
		if result.MaxConsentTTLSeconds != protocol.MaxAppInstallRedirectTTLSeconds {
			t.Fatalf("%s: ttl=%d want %d", admitted, result.MaxConsentTTLSeconds, protocol.MaxAppInstallRedirectTTLSeconds)
		}
	}

	for _, refused := range []struct{ uri, reason string }{
		// The wildcard's prefix ends at a separator, so its parent path is not
		// admitted by it.
		{httpsURL("apps.example.com/hooks"), "is not admitted"},
		{httpsURL("apps.example.com/other"), "is not admitted"},
		{httpsURL("evil.example.com/callback"), "is not admitted"},
		// A host that merely starts with the declared one is a different host.
		{httpsURL("apps.example.com.evil.test/callback"), "is not admitted"},
		// Query strings are refused in a concrete return URL: the matcher
		// ignores them, so two URLs it calls identical would derive two
		// different state tokens.
		{httpsURL("apps.example.com/callback?installation=7"), "query or fragment"},
		{"http:/" + "/apps.example.com/callback", "must use HTTPS"},
	} {
		result, output, err := runRedirectValidate(t, f.coordinate, "--redirect-uri", refused.uri)
		if err == nil {
			t.Fatalf("%s was admitted: output=%s", refused.uri, output)
		}
		if !result.Found || result.Admitted || !strings.Contains(result.Reason, refused.reason) {
			t.Fatalf("%s: result=%#v", refused.uri, result)
		}
		// BOTH signals must carry the refusal. The body says admitted:false
		// above; the exit status has to say it too, or an integration that
		// gates on $? without parsing stdout admits a URL this app never
		// declared.
		if commandErrorExitCode(err) != exitUsage {
			t.Fatalf("%s: exit=%d want %d", refused.uri, commandErrorExitCode(err), exitUsage)
		}
		// The refusal names the target and not the patterns: the patterns are
		// public signed state, and echoing them into every refusal turns a
		// mismatch into a probe for what would match.
		if strings.Contains(result.Reason, "/hooks/*") {
			t.Fatalf("%s: the refusal echoed the pattern list: %q", refused.uri, result.Reason)
		}
	}
}

func TestAppRedirectValidateAdmitsNothingForARevokedOrAbsentApp(t *testing.T) {
	f := newAppRedirectFixture(t)

	// A revoked app is spent: its installations are inert, so a callback URL
	// against it is a callback to an app that no longer exists.
	result, output, err := runRedirectValidate(t, f.revoked, "--redirect-uri", httpsURL("apps.example.com/callback"))
	if err == nil {
		t.Fatalf("a revoked registration admitted a return target: %s", output)
	}
	if !result.Found || result.Admitted || result.Reason != "app registration is revoked" {
		t.Fatalf("result=%#v", result)
	}
	// The regression this pins (nostrig-g9ir): the envelope said
	// admitted:false and the reason, and then the command exited ZERO, so a
	// caller gating on exit status treated a spent app's callback as admitted.
	// The body was never the bug -- the disagreement between the two was.
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("revoked: exit=%d want %d output=%s", commandErrorExitCode(err), exitUsage, output)
	}

	absent, err := protocol.AppRegistrationCoordinate(f.owner, f.repository, "missing")
	if err != nil {
		t.Fatal(err)
	}
	result, output, err = runRedirectValidate(t, absent, "--redirect-uri", httpsURL("apps.example.com/callback"))
	if err == nil {
		t.Fatalf("an unregistered app admitted a return target: %s", output)
	}
	if result.Found || result.Admitted {
		t.Fatalf("result=%#v", result)
	}
	if commandErrorExitCode(err) != exitNotFound {
		t.Fatalf("exit=%d want %d", commandErrorExitCode(err), exitNotFound)
	}
}

// The exit-code contract is a property of the COMMAND, not of its output mode.
// `--json` picks the shape of stdout; it must never move the exit status,
// because the two modes are the same question asked by two kinds of caller and
// a shell gating on $? must get the same answer either way.
func TestAppRedirectValidateExitsIdenticallyInJSONAndTextMode(t *testing.T) {
	f := newAppRedirectFixture(t)

	absent, err := protocol.AppRegistrationCoordinate(f.owner, f.repository, "missing")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name       string
		coordinate string
		uri        string
		want       int
	}{
		{"admitted", f.coordinate, httpsURL("apps.example.com/callback"), 0},
		{"undeclared-target", f.coordinate, httpsURL("apps.example.com/other"), exitUsage},
		{"plaintext-target", f.coordinate, "http:/" + "/apps.example.com/callback", exitUsage},
		{"revoked-app", f.revoked, httpsURL("apps.example.com/callback"), exitUsage},
		{"absent-app", absent, httpsURL("apps.example.com/callback"), exitNotFound},
	} {
		jsonOut, jsonErr := runTeamPolicyCLI("app", "redirect-validate", "--json", c.coordinate, "--redirect-uri", c.uri)
		textOut, textErr := runTeamPolicyCLI("app", "redirect-validate", c.coordinate, "--redirect-uri", c.uri)
		jsonCode, textCode := commandErrorExitCode(jsonErr), commandErrorExitCode(textErr)
		if jsonCode != c.want {
			t.Fatalf("%s: --json exit=%d want %d output=%s", c.name, jsonCode, c.want, jsonOut)
		}
		if textCode != c.want {
			t.Fatalf("%s: text exit=%d want %d output=%s", c.name, textCode, c.want, textOut)
		}
		// A refusal owes the caller a reason on stdout as well: an integration
		// that DOES parse the body must be able to read why, not merely learn
		// that something failed.
		if c.want != 0 && !strings.Contains(jsonOut, "\"admitted\":false") {
			t.Fatalf("%s: refusal did not state admitted:false in its envelope: %s", c.name, jsonOut)
		}
	}
}

func TestAppRedirectValidateResolvesAnExactRevisionAndRefusesForeignOnes(t *testing.T) {
	f := newAppRedirectFixture(t)

	result, output, err := runRedirectValidate(t, f.coordinate,
		"--redirect-uri", httpsURL("apps.example.com/callback"), "--event-id", f.eventID)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if !result.Admitted || result.EventID != f.eventID {
		t.Fatalf("result=%#v", result)
	}

	// A revision that exists but belongs to another lineage must not be
	// resolved under this coordinate: doing so would validate a return URL
	// against a different app's declared patterns.
	if _, output, err := runRedirectValidate(t, f.coordinate,
		"--redirect-uri", httpsURL("apps.example.com/callback"), "--event-id", strings.Repeat("b", 64)); err == nil {
		t.Fatalf("a foreign revision resolved under this app: %s", output)
	} else if !strings.Contains(output, "does not belong to app") && !strings.Contains(err.Error(), "does not belong to app") {
		t.Fatalf("err=%v output=%s", err, output)
	}
}

func TestAppRedirectValidateRequiresATargetAndSignsNothing(t *testing.T) {
	f := newAppRedirectFixture(t)
	if _, output, err := runRedirectValidate(t, f.coordinate); err == nil {
		t.Fatalf("the command ran without a return target: %s", output)
	} else if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("exit=%d want %d output=%s", commandErrorExitCode(err), exitUsage, output)
	}

	// The command is READ-ONLY. Nothing it emits is an event, so an integration
	// can check a callback URL without first building a consent challenge and
	// certainly without publishing one.
	_, output, err := runRedirectValidate(t, f.coordinate, "--redirect-uri", httpsURL("apps.example.com/callback"))
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"\"sig\"", "\"pubkey\"", "\"kind\"", "state_token"} {
		if strings.Contains(output, forbidden) {
			t.Fatalf("a read-only command emitted %s: %s", forbidden, output)
		}
	}
}
