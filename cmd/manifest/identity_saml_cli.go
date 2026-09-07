package main

import (
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/identitydaemon"
	"github.com/chebizarro/nostrig/internal/identitydaemon/saml"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/spf13/cobra"
)

// newIdentitySAMLVerifyCmd is offline diagnosis: it answers "would this
// assertion be accepted, and if not, exactly which rule refused it".
//
// It is deliberately read-only and creates no binding. It also opts out of
// replay protection by an explicitly named call, because there is no flow here
// to replay into and a diagnosis that spent the assertion would be a trap.
func newIdentitySAMLVerifyCmd() *cobra.Command {
	o := defaultTeamPolicyIndexOptions()
	var entityID, acsURL, inResponseTo string
	var showSubject bool
	cmd := &cobra.Command{
		Use:   "saml-verify <file|->",
		Short: "Verify a SAML assertion locally and report the identity it would bind",
		Long: "Verify a SAML assertion against the repository's signed identity-authority state.\n\n" +
			"This never contacts an identity provider and never creates a binding. The\n" +
			"assertion may be raw XML or the base64 form an assertion consumer service POST\n" +
			"carries. The raw NameID is printed only with --show-subject: like the OIDC\n" +
			"subject, it is local-only and is never journaled or published.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			raw, err := readCommandDocument(cmd, args[0])
			if err != nil {
				return err
			}
			assertion, err := identitydaemon.DecodeSAMLAssertionPayload(string(raw))
			if err != nil {
				return exitError(exitUsage, err)
			}
			authority, err := projectedIdentityAuthority(cmd, &o)
			if err != nil {
				return err
			}
			if len(authority.SAMLIssuers) == 0 {
				return exitError(exitUsage, fmt.Errorf("signed identity-authority state allowlists no SAML issuers"))
			}
			verifier := saml.Config{
				EntityID: strings.TrimSpace(entityID),
				ACSURL:   strings.TrimSpace(acsURL),
				Issuers:  authority.SAMLIssuers,
				// Named rather than nil: opting out of replay protection is
				// always visible at the call site.
				Replay: saml.NoReplayGuard(),
			}
			verified, err := verifier.Verify(assertion, saml.Request{ExpectedInResponseTo: strings.TrimSpace(inResponseTo)})
			if err != nil {
				if agentJSON(cmd) {
					_ = writeJSON(cmd.OutOrStdout(), map[string]any{"schema": "manifest.identity-saml-verify.v1", "accepted": false, "reason": err.Error()})
				}
				return exitError(exitUsage, err)
			}
			subjectHash, err := protocol.IdentitySubjectHash(authority.Salt, verified.Issuer, verified.Subject)
			if err != nil {
				return exitError(exitUsage, err)
			}
			payload := map[string]any{
				"schema": "manifest.identity-saml-verify.v1", "accepted": true,
				"repository": authority.Repository, "issuer": verified.Issuer, "subject_hash": subjectHash,
				"nameid_format": verified.NameIDFormat, "assertion_id": verified.ID,
				"in_response_to":  verified.InResponseTo,
				"not_before":      verified.NotBefore.UTC().Format(time.RFC3339),
				"not_on_or_after": verified.NotOnOrAfter.UTC().Format(time.RFC3339),
			}
			if showSubject {
				payload["subject"] = verified.Subject
			}
			if agentJSON(cmd) {
				return writeJSON(cmd.OutOrStdout(), payload)
			}
			if _, err = fmt.Fprintf(cmd.OutOrStdout(), "accepted\t%s\t%s\t%s\n", verified.Issuer, subjectHash, verified.NameIDFormat); err != nil {
				return err
			}
			if showSubject {
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "subject\t%s\n", verified.Subject)
			}
			return err
		},
	}
	cmd.Flags().StringVar(&entityID, "entity-id", "", "Service provider entity ID the assertion must name as its audience")
	cmd.Flags().StringVar(&acsURL, "acs-url", "", "Assertion consumer service URL the assertion must name as its recipient")
	cmd.Flags().StringVar(&inResponseTo, "in-response-to", "", "Request ID the assertion must answer; empty requires an unsolicited assertion")
	cmd.Flags().BoolVar(&showSubject, "show-subject", false, "Print the raw NameID; it is local-only and never published")
	_ = cmd.MarkFlagRequired("entity-id")
	_ = cmd.MarkFlagRequired("acs-url")
	addTeamPolicyIndexFlags(cmd, &o)
	return cmd
}

// newIdentitySAMLIssuerCmd manages the signed SAML issuer allowlist.
//
// add and remove exist where the OIDC path has no equivalent for one reason:
// an OIDC issuer is a URL an operator can type into the authority document
// correctly, while a SAML issuer carries base64 DER certificates that an
// operator cannot. These subcommands read the projected authority, apply one
// change, and submit it through exactly the same signed authority-set
// operation `manifest identity authority-set` uses. They are a correct
// editor for that document, not a second way to change signed state.
func newIdentitySAMLIssuerCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "saml-issuer", Short: "Manage the signed SAML issuer allowlist"}
	cmd.AddCommand(newIdentitySAMLIssuerListCmd(), newIdentitySAMLIssuerAddCmd(), newIdentitySAMLIssuerRemoveCmd())
	return cmd
}

func newIdentitySAMLIssuerListCmd() *cobra.Command {
	o := defaultTeamPolicyIndexOptions()
	cmd := &cobra.Command{Use: "list", Short: "List signed-allowlisted SAML issuers", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		authority, err := projectedIdentityAuthority(cmd, &o)
		if err != nil {
			return err
		}
		rows := make([]map[string]any, 0, len(authority.SAMLIssuers))
		for _, entry := range authority.SAMLIssuers {
			fingerprints := make([]string, 0, len(entry.TrustAnchors))
			for _, anchor := range entry.TrustAnchors {
				fingerprints = append(fingerprints, protocol.SAMLTrustAnchorFingerprint(anchor))
			}
			rows = append(rows, map[string]any{"entity_id": entry.EntityID, "sso_url": entry.SSOURL, "trust_anchors": fingerprints})
		}
		if agentJSON(cmd) {
			return writeJSON(cmd.OutOrStdout(), map[string]any{"schema": "manifest.identity-saml-issuer-list.v1", "repository": authority.Repository, "issuers": rows})
		}
		for _, row := range rows {
			if _, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\t%s\n", row["entity_id"], row["sso_url"], strings.Join(row["trust_anchors"].([]string), ",")); err != nil {
				return err
			}
		}
		return nil
	}}
	addTeamPolicyIndexFlags(cmd, &o)
	return cmd
}

func newIdentitySAMLIssuerAddCmd() *cobra.Command {
	o := defaultTeamPolicyIndexOptions()
	m := defaultMutationOptions()
	var entityID, ssoURL, expected string
	var anchors []string
	cmd := &cobra.Command{Use: "add", Short: "Add a SAML issuer to the signed allowlist", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		authority, err := projectedIdentityAuthority(cmd, &o)
		if err != nil {
			return err
		}
		encoded, err := readTrustAnchors(anchors)
		if err != nil {
			return exitError(exitUsage, err)
		}
		entry := protocol.IdentitySAMLIssuerV1{EntityID: strings.TrimSpace(entityID), SSOURL: strings.TrimSpace(ssoURL), TrustAnchors: encoded}
		next := authority
		next.SAMLIssuers = nil
		for _, existing := range authority.SAMLIssuers {
			if existing.EntityID == entry.EntityID {
				return exitError(exitUsage, fmt.Errorf("SAML issuer is already allowlisted; remove it first to replace its trust anchors"))
			}
			next.SAMLIssuers = append(next.SAMLIssuers, existing)
		}
		next.SAMLIssuers = append(next.SAMLIssuers, entry)
		return submitIdentityAuthority(cmd, next, m, expected)
	}}
	cmd.Flags().StringVar(&entityID, "entity-id", "", "Identity provider entity ID (canonical https URL)")
	cmd.Flags().StringVar(&ssoURL, "sso-url", "", "Identity provider single sign-on URL")
	cmd.Flags().StringArrayVar(&anchors, "anchor", nil, "Trust anchor certificate file (PEM or DER); repeatable")
	cmd.Flags().StringVar(&expected, "expected-event-id", "", "Current authority event ID")
	_ = cmd.MarkFlagRequired("entity-id")
	_ = cmd.MarkFlagRequired("sso-url")
	_ = cmd.MarkFlagRequired("anchor")
	addTeamPolicyIndexFlags(cmd, &o)
	addMutationFlags(cmd, &m)
	return cmd
}

func newIdentitySAMLIssuerRemoveCmd() *cobra.Command {
	o := defaultTeamPolicyIndexOptions()
	m := defaultMutationOptions()
	var entityID, expected string
	cmd := &cobra.Command{Use: "remove", Short: "Remove a SAML issuer from the signed allowlist", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		authority, err := projectedIdentityAuthority(cmd, &o)
		if err != nil {
			return err
		}
		target := strings.TrimSpace(entityID)
		next := authority
		next.SAMLIssuers = nil
		found := false
		for _, existing := range authority.SAMLIssuers {
			if existing.EntityID == target {
				found = true
				continue
			}
			next.SAMLIssuers = append(next.SAMLIssuers, existing)
		}
		if !found {
			return exitError(exitUsage, fmt.Errorf("SAML issuer is not allowlisted"))
		}
		return submitIdentityAuthority(cmd, next, m, expected)
	}}
	cmd.Flags().StringVar(&entityID, "entity-id", "", "Identity provider entity ID to remove")
	cmd.Flags().StringVar(&expected, "expected-event-id", "", "Current authority event ID")
	_ = cmd.MarkFlagRequired("entity-id")
	addTeamPolicyIndexFlags(cmd, &o)
	addMutationFlags(cmd, &m)
	return cmd
}

// projectedIdentityAuthority reads the owner-signed authority from the local
// projection, refusing anything short of complete evidence.
func projectedIdentityAuthority(cmd *cobra.Command, o *teamPolicyIndexOptions) (protocol.IdentityAuthorityV1, error) {
	store, repo, generation, err := openCustomerIndex(cmd, o)
	if err != nil {
		return protocol.IdentityAuthorityV1{}, err
	}
	defer store.Close()
	var record indexstore.IdentityAuthorityRecord
	var found bool
	err = store.View(cmd.Context(), func(tx indexstore.ReadTx) error {
		var e error
		record, found, e = tx.IdentityAuthority(cmd.Context(), repo, generation)
		return e
	})
	if err != nil {
		return protocol.IdentityAuthorityV1{}, err
	}
	if !found || record.Completeness != indexstore.CompletenessComplete {
		return protocol.IdentityAuthorityV1{}, exitError(exitIncomplete, fmt.Errorf("identity authority projection is unavailable"))
	}
	return record.Authority, nil
}

// submitIdentityAuthority signs and submits an authority document through the
// same path `manifest identity authority-set` uses.
func submitIdentityAuthority(cmd *cobra.Command, next protocol.IdentityAuthorityV1, m mutationOptions, expected string) error {
	canonical, err := protocol.CanonicalIdentityAuthorityV1(next)
	if err != nil {
		return exitError(exitUsage, err)
	}
	signer, _, err := signerFromOptions(cmd.Context(), signingOptions{}, true)
	if err != nil {
		return err
	}
	event, err := nip34.BuildIdentityAuthorityEntityEvent(canonical, time.Now().UTC())
	if err != nil {
		return err
	}
	if err = signTeamPolicyEvent(cmd.Context(), signer, event); err != nil {
		return err
	}
	params := map[string]any{"repo_addr": canonical.Repository, "identity_authority_event": event}
	if strings.TrimSpace(expected) != "" {
		params["expected_event_id"] = strings.TrimSpace(expected)
	}
	command, err := buildAgentCommand("identity-authority-set", m, params)
	if err != nil {
		return err
	}
	return runTeamPolicyCommand(cmd, teamPolicySubmission{schema: identityResultSchema, operation: "identity-authority-set", command: command, public: []*gonostr.Event{event}, textRow: fmt.Sprintf("identity-authority\t%s\t%s", canonical.Repository, event.ID.Hex()), evidenceIDs: signedEventIDs(event)}, m, signer, map[string]any{"repository": canonical.Repository, "identity_authority_event_id": event.ID.Hex()})
}

// readTrustAnchors loads certificate files as canonical base64 DER.
//
// PEM and DER are both accepted because operators have both, and a wrong guess
// about which one a file holds is a confusing failure at signing time rather
// than a clear one here.
func readTrustAnchors(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, fmt.Errorf("at least one trust anchor is required")
	}
	out := make([]string, 0, len(paths))
	seen := map[string]struct{}{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("trust anchor cannot be read")
		}
		if len(raw) > 4*protocol.MaxSAMLTrustAnchorBytes {
			return nil, fmt.Errorf("trust anchor file is too large")
		}
		der := raw
		if block, _ := pem.Decode(raw); block != nil {
			if block.Type != "CERTIFICATE" {
				return nil, fmt.Errorf("trust anchor PEM block must be a CERTIFICATE")
			}
			der = block.Bytes
		}
		encoded := base64.StdEncoding.EncodeToString(der)
		if _, duplicate := seen[encoded]; duplicate {
			continue
		}
		seen[encoded] = struct{}{}
		out = append(out, encoded)
	}
	sort.Strings(out)
	return out, nil
}
