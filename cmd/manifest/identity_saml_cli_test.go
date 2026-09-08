package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/chebizarro/nostrig/internal/identitydaemon"
	"github.com/chebizarro/nostrig/internal/identitydaemon/saml"
	"github.com/chebizarro/nostrig/internal/identitydaemon/saml/samlfixture"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Execution tests for `manifest identity saml-verify` and `manifest identity
// saml-issuer`, and for the daemon flag wiring that makes SAML reachable from
// the real binary at all (nostrig-upnu).
//
// nostrig-tsq1 shipped the verification library with 47 subtests and shipped
// these two commands with none, and said so. What the library tests cannot
// reach is everything that only exists at this layer: whether the command
// reads the signed allowlist out of a real projection, whether a refusal
// leaves the process with a non-zero status (the nostrig-g9ir discipline),
// whether the issuer editor produces an authority document that still
// canonicalizes, and -- the reason SAML was unreachable until now -- whether
// any flag at all connects ResolveSAMLService to the daemon.
//
// Everything here runs against PROJECTED state and real minted assertions. No
// verification result is stubbed.

const (
	samlCLISubject      = "employee-42"
	samlCLIVerifySchema = "manifest.identity-saml-verify.v1"
	samlCLIIssuerSchema = "manifest.identity-saml-issuer-list.v1"
)

func samlCLIEntityID() string   { return httpsURL("bridge.example/sp") }
func samlCLIPublicBase() string { return httpsURL("bridge.example") }
func samlCLIACSURL() string     { return samlCLIPublicBase() + identitydaemon.SAMLACSPath }
func samlCLIIdPEntity() string  { return httpsURL("idp.example.com/saml") }
func samlCLIIdPSSOURL() string  { return httpsURL("idp.example.com/saml/sso") }
func samlCLIOtherIdP() string   { return httpsURL("other-idp.example.com/saml") }

type samlCLIFixture struct {
	teamPolicyCLIFixture
	idp        *samlfixture.IdP
	spare      *samlfixture.IdP
	authority  protocol.IdentityAuthorityV1
	generation string
	eventID    string
}

// newSAMLCLIFixture seeds a complete identity-authority projection whose
// SAML allowlist pins one real signing certificate.
func newSAMLCLIFixture(t *testing.T, issuers ...protocol.IdentitySAMLIssuerV1) samlCLIFixture {
	t.Helper()
	base := newTeamPolicyCLIFixture(t)
	idp, err := samlfixture.NewIdP(samlCLIIdPEntity(), samlCLIIdPSSOURL(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	spare, err := samlfixture.NewIdP(samlCLIOtherIdP(), httpsURL("other-idp.example.com/sso"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if issuers == nil {
		issuers = []protocol.IdentitySAMLIssuerV1{idp.Issuer()}
	}
	f := samlCLIFixture{teamPolicyCLIFixture: base, idp: idp, spare: spare, eventID: strings.Repeat("a", 64)}
	authority := protocol.IdentityAuthorityV1{
		Schema: protocol.SchemaIdentityAuthorityV1, Repository: f.repository,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		AuthorityPubKey: f.owner, Salt: strings.Repeat("02", 32),
		OIDCIssuers: []string{httpsURL("oidc.example.com")},
		SAMLIssuers: issuers,
	}
	if authority, err = protocol.CanonicalIdentityAuthorityV1(authority); err != nil {
		t.Fatalf("canonical authority: %v", err)
	}
	f.authority = authority
	f.generation = seedIdentityAuthorityProjection(t, base, authority, f.eventID)
	return f
}

func seedIdentityAuthorityProjection(t *testing.T, f teamPolicyCLIFixture, authority protocol.IdentityAuthorityV1, eventID string) string {
	t.Helper()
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
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		record, recordErr := indexstore.CanonicalIdentityAuthorityRecord(indexstore.IdentityAuthorityRecord{
			Repository: f.repository, ProjectionGeneration: generation, Authority: authority,
			EventID: eventID, Author: f.owner, CreatedAt: 300,
			Completeness: indexstore.CompletenessComplete,
		})
		if recordErr != nil {
			return recordErr
		}
		if err := tx.PutIdentityAuthorityRevision(ctx, record); err != nil {
			return err
		}
		_, err := tx.ReplaceIdentityAuthorityProjection(ctx, record, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return generation
}

// mint writes a minted assertion to a file and returns the path, because the
// command takes a path and reading one is part of what is under test.
func (f samlCLIFixture) mint(t *testing.T, options samlfixture.Options) string {
	t.Helper()
	if options.Audience == "" {
		options.Audience = samlCLIEntityID()
	}
	if options.Recipient == "" {
		options.Recipient = samlCLIACSURL()
	}
	if options.Subject == "" {
		options.Subject = samlCLISubject
	}
	raw, err := f.idp.Mint(options)
	if err != nil {
		t.Fatal(err)
	}
	return writeSAMLDocument(t, raw)
}

func writeSAMLDocument(t *testing.T, raw []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "assertion.xml")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// stripAssertionSignature removes the enveloped signature from a minted
// document, producing the unsigned assertion no verifier may ever admit.
//
// The document is parsed fresh rather than deep-copied: etree's RemoveChild
// relies on child token indices, and tsq1 found those are not rebuilt by
// Copy(), so removing from a copy removes the wrong child or none.
func stripAssertionSignature(t *testing.T, raw []byte) []byte {
	t.Helper()
	document := etree.NewDocument()
	if err := document.ReadFromBytes(raw); err != nil {
		t.Fatal(err)
	}
	removed := 0
	var walk func(element *etree.Element)
	walk = func(element *etree.Element) {
		for _, child := range element.ChildElements() {
			if child.Tag == "Signature" {
				element.RemoveChild(child)
				removed++
				continue
			}
			walk(child)
		}
	}
	walk(document.Root())
	if removed != 1 {
		t.Fatalf("expected exactly one signature to strip, removed %d", removed)
	}
	out, err := document.WriteToBytes()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

type samlVerifyResult struct {
	Schema       string `json:"schema"`
	Accepted     bool   `json:"accepted"`
	Reason       string `json:"reason"`
	Repository   string `json:"repository"`
	Issuer       string `json:"issuer"`
	SubjectHash  string `json:"subject_hash"`
	Subject      string `json:"subject"`
	NameIDFormat string `json:"nameid_format"`
	AssertionID  string `json:"assertion_id"`
	InResponseTo string `json:"in_response_to"`
}

func runSAMLVerify(t *testing.T, path string, args ...string) (samlVerifyResult, string, error) {
	t.Helper()
	full := append([]string{"identity", "saml-verify", "--json", path,
		"--entity-id", samlCLIEntityID(), "--acs-url", samlCLIACSURL()}, args...)
	output, err := runTeamPolicyCLI(full...)
	var result samlVerifyResult
	if trimmed := strings.TrimSpace(output); trimmed != "" {
		if decodeErr := json.Unmarshal([]byte(trimmed), &result); decodeErr != nil {
			t.Fatalf("decode %q: %v", trimmed, decodeErr)
		}
	}
	return result, output, err
}

// A signed assertion from a signed-allowlisted issuer is admitted, exits zero,
// and prints the binding the daemon would create for it.
func TestIdentitySAMLVerifyAdmitsASignedAssertionAndPrintsTheBinding(t *testing.T) {
	f := newSAMLCLIFixture(t)
	path := f.mint(t, samlfixture.Options{Now: time.Now()})

	result, output, err := runSAMLVerify(t, path)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if result.Schema != samlCLIVerifySchema || !result.Accepted {
		t.Fatalf("result=%#v", result)
	}
	// The binding the command prints must be the binding the daemon would
	// derive, not a second computation of it: same salt, same helper, same
	// issuer. A subject hash that differed here would mean the diagnostic tool
	// says "this assertion binds X" about an assertion that binds Y.
	expected, err := protocol.IdentitySubjectHash(f.authority.Salt, samlCLIIdPEntity(), samlCLISubject)
	if err != nil {
		t.Fatal(err)
	}
	if result.SubjectHash != expected {
		t.Fatalf("subject hash %s does not match the daemon's %s", result.SubjectHash, expected)
	}
	if result.Issuer != samlCLIIdPEntity() || result.Repository != f.repository {
		t.Fatalf("result=%#v", result)
	}
	if result.NameIDFormat != saml.FormatPersistent || result.AssertionID == "" {
		t.Fatalf("result=%#v", result)
	}
	// The raw NameID is the one value that must never appear unasked: it is
	// exactly what the salted hash exists to keep off a relay.
	if result.Subject != "" || strings.Contains(output, samlCLISubject) {
		t.Fatalf("the default envelope leaked the raw subject: %s", output)
	}

	// --show-subject is the explicit, local-only opt-in.
	shown, output, err := runSAMLVerify(t, path, "--show-subject")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	if shown.Subject != samlCLISubject {
		t.Fatalf("--show-subject did not print the NameID: %#v", shown)
	}

	// The human mode is the same verdict through a different renderer.
	text, err := runTeamPolicyCLI("identity", "saml-verify", path,
		"--entity-id", samlCLIEntityID(), "--acs-url", samlCLIACSURL())
	if err != nil {
		t.Fatalf("text mode err=%v output=%s", err, text)
	}
	if !strings.HasPrefix(text, "accepted\t"+samlCLIIdPEntity()+"\t"+expected+"\t"+saml.FormatPersistent) {
		t.Fatalf("text mode output=%q", text)
	}
}

// Every weakening of an assertion is refused, with a stated reason AND a
// non-zero exit status. The two signals disagreeing is the nostrig-g9ir bug
// class: an integration gating on $? would treat a refusal as an admission.
func TestIdentitySAMLVerifyRefusesWeakenedAssertionsWithBothSignals(t *testing.T) {
	f := newSAMLCLIFixture(t)
	now := time.Now()

	expired := f.mint(t, samlfixture.Options{Now: now.Add(-2 * time.Hour), Lifetime: 5 * time.Minute})
	wrongAudience := f.mint(t, samlfixture.Options{Now: now, Audience: httpsURL("someone-else.example/sp")})
	wrongRecipient := f.mint(t, samlfixture.Options{Now: now, Recipient: httpsURL("bridge.example/not-the-acs")})
	// An issuer the signed state does not allowlist, signed by a real key.
	foreignIssuer := f.mint(t, samlfixture.Options{Now: now, Issuer: samlCLIOtherIdP()})
	// A window wider than the one-hour ceiling: a captured assertion that
	// stays useful for a day is a standing credential.
	tooLong := f.mint(t, samlfixture.Options{Now: now, Lifetime: 25 * time.Hour})

	signed, err := f.idp.Mint(samlfixture.Options{Subject: samlCLISubject, Audience: samlCLIEntityID(), Recipient: samlCLIACSURL(), Now: now})
	if err != nil {
		t.Fatal(err)
	}
	unsigned := writeSAMLDocument(t, stripAssertionSignature(t, signed))
	// A document whose signature was minted by a key the signed state does not
	// pin. This is the case that separates "carries a certificate" from
	// "carries a trusted certificate".
	untrusted, err := f.spare.Mint(samlfixture.Options{Subject: samlCLISubject, Audience: samlCLIEntityID(), Recipient: samlCLIACSURL(), Now: now, Issuer: samlCLIIdPEntity()})
	if err != nil {
		t.Fatal(err)
	}
	untrustedPath := writeSAMLDocument(t, untrusted)
	// A DOCTYPE anywhere in the bytes is refused by the raw pre-scan, before
	// any XML parser is asked an opinion.
	doctype := writeSAMLDocument(t, append([]byte("<!DOCTYPE foo>"), signed...))

	solicited := f.mint(t, samlfixture.Options{Now: now, InResponseTo: "_a-different-flow"})

	for _, refusal := range []struct {
		name, path, reason string
		args               []string
	}{
		{name: "expired", path: expired, reason: "expired"},
		{name: "wrong-audience", path: wrongAudience, reason: "audience"},
		{name: "wrong-recipient", path: wrongRecipient, reason: "assertion consumer service URL"},
		{name: "issuer-not-allowlisted", path: foreignIssuer, reason: "not signed-allowlisted"},
		{name: "lifetime-too-long", path: tooLong, reason: "validity window exceeds"},
		{name: "unsigned", path: unsigned, reason: "SAML"},
		{name: "untrusted-signer", path: untrustedPath, reason: "trust anchor"},
		{name: "doctype", path: doctype, reason: "DTD"},
		// InResponseTo binds an assertion to one flow, in both directions: an
		// assertion answering somebody else's request is not an answer to
		// this one, and an unsolicited assertion is not an answer at all.
		{name: "answers-another-request", path: solicited, reason: "InResponseTo"},
		{name: "unsolicited-when-one-was-expected", path: f.mint(t, samlfixture.Options{Now: now}), reason: "InResponseTo", args: []string{"--in-response-to", "_this-flow"}},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			result, output, err := runSAMLVerify(t, refusal.path, refusal.args...)
			if err == nil {
				t.Fatalf("the assertion was admitted: %s", output)
			}
			// Signal one: the envelope states the refusal and why.
			if result.Accepted || strings.TrimSpace(result.Reason) == "" {
				t.Fatalf("result=%#v", result)
			}
			if !strings.Contains(result.Reason, refusal.reason) {
				t.Fatalf("reason %q does not name %q", result.Reason, refusal.reason)
			}
			// Signal two: the exit status states it too.
			if commandErrorExitCode(err) != exitUsage {
				t.Fatalf("exit=%d want %d reason=%q", commandErrorExitCode(err), exitUsage, result.Reason)
			}
			// A verifier that echoed what it rejected would be an oracle.
			if strings.Contains(output, samlCLISubject) {
				t.Fatalf("the refusal echoed assertion content: %s", output)
			}
		})
	}
}

// The fail-closed case that matters most: signed state allowlisting NO SAML
// issuer must refuse everything, not admit everything.
//
// This is the exact shape of the classic fail-open defect -- an empty
// allowlist read as "no restriction configured". Trust anchors in this design
// live only inside allowlist entries, so an empty allowlist is also zero
// anchors, and a verifier that treated that as permissive would admit any
// self-signed assertion in the world.
func TestIdentitySAMLVerifyRefusesWhenSignedStateAllowlistsNoIssuer(t *testing.T) {
	f := newSAMLCLIFixture(t, []protocol.IdentitySAMLIssuerV1{}...)
	if len(f.authority.SAMLIssuers) != 0 {
		t.Fatalf("the fixture allowlisted %d issuers", len(f.authority.SAMLIssuers))
	}
	// Signed by a real key with a real certificate, and correct in every other
	// respect. Only the allowlist is missing.
	raw, err := f.idp.Mint(samlfixture.Options{Subject: samlCLISubject, Audience: samlCLIEntityID(), Recipient: samlCLIACSURL(), Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	result, output, err := runSAMLVerify(t, writeSAMLDocument(t, raw))
	if err == nil {
		t.Fatalf("an assertion was admitted against an empty allowlist: %s", output)
	}
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("exit=%d want %d", commandErrorExitCode(err), exitUsage)
	}
	if !strings.Contains(err.Error(), "allowlists no SAML issuers") {
		t.Fatalf("unexpected refusal: %v", err)
	}
	if result.Accepted {
		t.Fatalf("result=%#v", result)
	}
}

// saml-issuer add / list / remove edit the owner-signed allowlist through the
// same signed authority-set operation `identity authority-set` uses.
func TestIdentitySAMLIssuerAddListRemoveEditsSignedState(t *testing.T) {
	f := newSAMLCLIFixture(t)

	t.Run("list-reports-pinned-anchor-fingerprints", func(t *testing.T) {
		output, err := runTeamPolicyCLI("identity", "saml-issuer", "list", "--json")
		if err != nil {
			t.Fatalf("err=%v output=%s", err, output)
		}
		var envelope struct {
			Schema     string `json:"schema"`
			Repository string `json:"repository"`
			Issuers    []struct {
				EntityID     string   `json:"entity_id"`
				SSOURL       string   `json:"sso_url"`
				TrustAnchors []string `json:"trust_anchors"`
			} `json:"issuers"`
		}
		if err := json.Unmarshal([]byte(output), &envelope); err != nil {
			t.Fatalf("decode %s: %v", output, err)
		}
		if envelope.Schema != samlCLIIssuerSchema || envelope.Repository != f.repository || len(envelope.Issuers) != 1 {
			t.Fatalf("envelope=%#v", envelope)
		}
		entry := envelope.Issuers[0]
		if entry.EntityID != samlCLIIdPEntity() || entry.SSOURL != samlCLIIdPSSOURL() {
			t.Fatalf("issuer=%#v", entry)
		}
		want := protocol.SAMLTrustAnchorFingerprint(f.authority.SAMLIssuers[0].TrustAnchors[0])
		if len(entry.TrustAnchors) != 1 || entry.TrustAnchors[0] != want {
			t.Fatalf("anchors=%v want %s", entry.TrustAnchors, want)
		}
		// A fingerprint, never the certificate: list is an operator's
		// rollover check, not a copy of signed state.
		if strings.Contains(output, f.authority.SAMLIssuers[0].TrustAnchors[0]) {
			t.Fatal("list printed the raw trust anchor DER")
		}
	})

	t.Run("add-produces-a-canonical-authority-carrying-both-issuers", func(t *testing.T) {
		anchor := writeCertificatePEM(t, f.spare)
		output, err := runTeamPolicyCLI("identity", "saml-issuer", "add", "--json", "--dry-run",
			"--entity-id", samlCLIOtherIdP(), "--sso-url", httpsURL("other-idp.example.com/sso"),
			"--anchor", anchor, "--expected-event-id", f.eventID)
		if err != nil {
			t.Fatalf("err=%v output=%s", err, output)
		}
		next := decodeAuthorityFromEnvelope(t, output)
		if len(next.SAMLIssuers) != 2 {
			t.Fatalf("the signed document carries %d issuers", len(next.SAMLIssuers))
		}
		added, ok := protocol.IdentitySAMLIssuer(next, samlCLIOtherIdP())
		if !ok {
			t.Fatalf("the added issuer is absent: %#v", next.SAMLIssuers)
		}
		if len(added.TrustAnchors) != 1 || added.TrustAnchors[0] != f.spare.Issuer().TrustAnchors[0] {
			t.Fatalf("the PEM anchor did not round-trip to canonical base64 DER: %#v", added)
		}
		// The pre-existing issuer must survive an edit: an editor that
		// rewrote the allowlist to only the new entry would silently revoke
		// every working IdP.
		if _, ok := protocol.IdentitySAMLIssuer(next, samlCLIIdPEntity()); !ok {
			t.Fatal("add dropped the existing issuer")
		}
	})

	t.Run("add-refuses-to-silently-replace-anchors", func(t *testing.T) {
		anchor := writeCertificatePEM(t, f.spare)
		output, err := runTeamPolicyCLI("identity", "saml-issuer", "add", "--json", "--dry-run",
			"--entity-id", samlCLIIdPEntity(), "--sso-url", samlCLIIdPSSOURL(), "--anchor", anchor)
		if err == nil {
			t.Fatalf("re-adding an allowlisted issuer was accepted: %s", output)
		}
		if commandErrorExitCode(err) != exitUsage || !strings.Contains(err.Error(), "already allowlisted") {
			t.Fatalf("exit=%d err=%v", commandErrorExitCode(err), err)
		}
	})

	t.Run("add-refuses-an-unreadable-anchor", func(t *testing.T) {
		// The fail-open shape this design has no room for, asserted anyway:
		// an anchor path that does not exist is a refusal, never "no anchors".
		missing := filepath.Join(t.TempDir(), "absent.pem")
		output, err := runTeamPolicyCLI("identity", "saml-issuer", "add", "--json", "--dry-run",
			"--entity-id", samlCLIOtherIdP(), "--sso-url", httpsURL("other-idp.example.com/sso"),
			"--anchor", missing)
		if err == nil {
			t.Fatalf("a missing anchor file was accepted: %s", output)
		}
		if commandErrorExitCode(err) != exitUsage || !strings.Contains(err.Error(), "cannot be read") {
			t.Fatalf("exit=%d err=%v", commandErrorExitCode(err), err)
		}
	})

	t.Run("remove-drops-exactly-the-named-issuer", func(t *testing.T) {
		output, err := runTeamPolicyCLI("identity", "saml-issuer", "remove", "--json", "--dry-run",
			"--entity-id", samlCLIIdPEntity(), "--expected-event-id", f.eventID)
		if err != nil {
			t.Fatalf("err=%v output=%s", err, output)
		}
		next := decodeAuthorityFromEnvelope(t, output)
		if len(next.SAMLIssuers) != 0 {
			t.Fatalf("remove left %d issuers", len(next.SAMLIssuers))
		}
		// Removing the SAML allowlist must not disturb the OIDC one: the two
		// protocols share a document, not a fate.
		if len(next.OIDCIssuers) != len(f.authority.OIDCIssuers) {
			t.Fatalf("remove changed the OIDC allowlist: %#v", next.OIDCIssuers)
		}
	})

	t.Run("remove-refuses-an-issuer-that-is-not-allowlisted", func(t *testing.T) {
		output, err := runTeamPolicyCLI("identity", "saml-issuer", "remove", "--json", "--dry-run",
			"--entity-id", samlCLIOtherIdP())
		if err == nil {
			t.Fatalf("removing an absent issuer was accepted: %s", output)
		}
		if commandErrorExitCode(err) != exitUsage || !strings.Contains(err.Error(), "not allowlisted") {
			t.Fatalf("exit=%d err=%v", commandErrorExitCode(err), err)
		}
	})
}

func writeCertificatePEM(t *testing.T, idp *samlfixture.IdP) string {
	t.Helper()
	der, err := base64.StdEncoding.DecodeString(idp.Issuer().TrustAnchors[0])
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "anchor.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func decodeAuthorityFromEnvelope(t *testing.T, output string) protocol.IdentityAuthorityV1 {
	t.Helper()
	var envelope teamPolicyEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("decode %s: %v", output, err)
	}
	if envelope.Schema != identityResultSchema || envelope.Operation != "identity-authority-set" || !envelope.DryRun {
		t.Fatalf("envelope=%#v", envelope)
	}
	// Events carries the PUBLIC signed events -- here, the one identity
	// authority document. Event carries the wrapped mutation command, which is
	// a different thing and would decode into a different shape.
	if len(envelope.Events) != 1 || envelope.Events[0] == nil {
		t.Fatalf("the envelope carries %d public events: %s", len(envelope.Events), output)
	}
	// Decoded through the protocol's own entity reader rather than a private
	// JSON shape, so this asserts what a coordinator would actually read back.
	// DecodeIdentityAuthority validates on the way out, so a document that is
	// not canonical does not reach the return.
	var entity protocol.CollaborationEntity
	if err := json.Unmarshal([]byte(envelope.Events[0].Content), &entity); err != nil {
		t.Fatalf("decode authority content %q: %v", envelope.Events[0].Content, err)
	}
	authority, err := protocol.DecodeIdentityAuthority(entity)
	if err != nil {
		t.Fatalf("the signed authority document is not a valid identity authority: %v", err)
	}
	return authority
}
