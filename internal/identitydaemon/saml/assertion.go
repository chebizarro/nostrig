package saml

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/beevik/etree"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// MaxSAMLIDBytes bounds an xsd:ID.
const MaxSAMLIDBytes = 256

// extractIdentity reads the identity out of the VALIDATED element only.
func extractIdentity(assertion *etree.Element, assertionID string, cfg resolved, request Request) (Assertion, error) {
	if version := assertion.SelectAttrValue("Version", ""); version != "2.0" {
		return Assertion{}, errors.New("SAML assertion version must be 2.0")
	}
	if _, err := parseInstant(assertion.SelectAttrValue("IssueInstant", ""), "SAML assertion IssueInstant"); err != nil {
		return Assertion{}, err
	}
	issuerEl, err := oneChildNS(assertion, NamespaceAssertion, "Issuer", "SAML assertion")
	if err != nil {
		return Assertion{}, err
	}
	issuer, err := elementText(issuerEl, "SAML assertion issuer")
	if err != nil {
		return Assertion{}, err
	}
	if format := issuerEl.SelectAttrValue("Format", ""); format != "" && format != "urn:oasis:names:tc:SAML:2.0:nameid-format:entity" {
		return Assertion{}, errors.New("SAML assertion issuer format must be entity")
	}
	if _, allowed := protocol.IdentitySAMLIssuer(protocol.IdentityAuthorityV1{SAMLIssuers: cfg.Issuers}, issuer); cfg.checks.issuerAllowlist && !allowed {
		return Assertion{}, errors.New("SAML assertion issuer is not signed-allowlisted")
	}

	notBefore, notOnOrAfter, err := checkConditions(assertion, cfg)
	if err != nil {
		return Assertion{}, err
	}
	subject, format, inResponseTo, err := checkSubject(assertion, issuer, cfg, request)
	if err != nil {
		return Assertion{}, err
	}
	sessionIndex, err := readSessionIndex(assertion, cfg)
	if err != nil {
		return Assertion{}, err
	}

	// The subject is validated against the same grammar the subject hash
	// helper enforces, here rather than at hashing time, so the refusal
	// reason names SAML instead of surfacing as a hashing error.
	if subject == "" || len(subject) > protocol.MaxIdentitySubjectBytes || subject != strings.TrimSpace(subject) {
		return Assertion{}, errors.New("SAML subject NameID is not canonical bounded text")
	}

	result := Assertion{Issuer: issuer, Subject: subject, NameIDFormat: format, ID: assertionID, InResponseTo: inResponseTo, NotBefore: notBefore, NotOnOrAfter: notOnOrAfter, SessionIndex: sessionIndex}
	if cfg.checks.replay {
		// The guard retains the ID until the assertion could no longer be
		// accepted anyway, which is its expiry plus the skew this package
		// grants. Retaining for less would reopen the window it closes.
		seen, replayErr := cfg.Replay.Observe(issuer, assertionID, notOnOrAfter.Add(cfg.skew))
		if replayErr != nil {
			return Assertion{}, errors.New("SAML replay guard is unavailable")
		}
		if seen {
			return Assertion{}, errors.New("SAML assertion has already been presented")
		}
	}
	return result, nil
}

// checkConditions enforces the validity window and audience restriction.
func checkConditions(assertion *etree.Element, cfg resolved) (time.Time, time.Time, error) {
	conditions, err := oneChildNS(assertion, NamespaceAssertion, "Conditions", "SAML assertion")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	notBefore, err := parseInstant(conditions.SelectAttrValue("NotBefore", ""), "SAML conditions NotBefore")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	notOnOrAfter, err := parseInstant(conditions.SelectAttrValue("NotOnOrAfter", ""), "SAML conditions NotOnOrAfter")
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if cfg.checks.conditions {
		if !notBefore.Before(notOnOrAfter) {
			return time.Time{}, time.Time{}, errors.New("SAML conditions NotBefore is not before NotOnOrAfter")
		}
		if notOnOrAfter.Sub(notBefore) > cfg.lifetime {
			return time.Time{}, time.Time{}, fmt.Errorf("SAML assertion validity window exceeds %s", cfg.lifetime)
		}
		if cfg.now.Before(notBefore.Add(-cfg.skew)) {
			return time.Time{}, time.Time{}, errors.New("SAML assertion is not yet valid")
		}
		if !cfg.now.Before(notOnOrAfter.Add(cfg.skew)) {
			return time.Time{}, time.Time{}, errors.New("SAML assertion is expired")
		}
	}
	// Unknown condition types are refused. A condition this package cannot
	// evaluate is a restriction the identity provider placed on the assertion
	// and this verifier would be ignoring.
	for _, child := range conditions.ChildElements() {
		if child.NamespaceURI() != NamespaceAssertion {
			return time.Time{}, time.Time{}, errors.New("SAML conditions carry an unrecognised element")
		}
		switch child.Tag {
		case "AudienceRestriction", "OneTimeUse", "ProxyRestriction":
		default:
			return time.Time{}, time.Time{}, fmt.Errorf("SAML condition %s is not supported", child.Tag)
		}
	}
	if !cfg.checks.audience {
		return notBefore, notOnOrAfter, nil
	}
	restrictions := childrenNS(conditions, NamespaceAssertion, "AudienceRestriction")
	if len(restrictions) == 0 {
		return time.Time{}, time.Time{}, errors.New("SAML assertion carries no audience restriction")
	}
	// Every restriction must independently admit this service provider.
	// Multiple AudienceRestriction elements are conjunctive in SAML, and
	// treating them as a union is audience confusion with extra steps.
	for _, restriction := range restrictions {
		audiences := childrenNS(restriction, NamespaceAssertion, "Audience")
		if len(audiences) == 0 {
			return time.Time{}, time.Time{}, errors.New("SAML audience restriction names no audience")
		}
		matched := false
		for _, audience := range audiences {
			value, textErr := elementText(audience, "SAML audience")
			if textErr != nil {
				return time.Time{}, time.Time{}, textErr
			}
			if value == cfg.EntityID {
				matched = true
			}
		}
		if !matched {
			return time.Time{}, time.Time{}, errors.New("SAML audience restriction does not name this service provider entity ID")
		}
	}
	return notBefore, notOnOrAfter, nil
}

// checkSubject enforces bearer confirmation, recipient, and InResponseTo.
func checkSubject(assertion *etree.Element, issuer string, cfg resolved, request Request) (string, string, string, error) {
	subjectEl, err := oneChildNS(assertion, NamespaceAssertion, "Subject", "SAML assertion")
	if err != nil {
		return "", "", "", err
	}
	if len(childrenNS(subjectEl, NamespaceAssertion, "EncryptedID")) != 0 {
		return "", "", "", errors.New("encrypted SAML NameIDs are not supported")
	}
	if len(childrenNS(subjectEl, NamespaceAssertion, "BaseID")) != 0 {
		return "", "", "", errors.New("SAML BaseID subjects are not supported")
	}
	nameID, err := oneChildNS(subjectEl, NamespaceAssertion, "NameID", "SAML subject")
	if err != nil {
		return "", "", "", err
	}
	subject, err := elementText(nameID, "SAML subject NameID")
	if err != nil {
		return "", "", "", err
	}
	format := nameID.SelectAttrValue("Format", FormatUnspecified)
	if cfg.checks.nameIDFormat {
		if format == FormatTransient {
			return "", "", "", errors.New("transient SAML NameIDs cannot be bound: the value is a per-session pseudonym the identity provider will never reissue")
		}
		if _, ok := nameIDFormats[format]; !ok {
			return "", "", "", errors.New("SAML NameID format is not accepted")
		}
	}
	if qualifier := nameID.SelectAttrValue("NameQualifier", ""); qualifier != "" && qualifier != issuer {
		return "", "", "", errors.New("SAML NameID NameQualifier does not match the assertion issuer")
	}
	if qualifier := nameID.SelectAttrValue("SPNameQualifier", ""); qualifier != "" && qualifier != cfg.EntityID {
		return "", "", "", errors.New("SAML NameID SPNameQualifier does not match this service provider entity ID")
	}

	confirmation, err := oneChildNS(subjectEl, NamespaceAssertion, "SubjectConfirmation", "SAML subject")
	if err != nil {
		return "", "", "", err
	}
	if confirmation.SelectAttrValue("Method", "") != confirmationBeare {
		return "", "", "", errors.New("SAML subject confirmation method must be bearer")
	}
	data, err := oneChildNS(confirmation, NamespaceAssertion, "SubjectConfirmationData", "SAML subject confirmation")
	if err != nil {
		return "", "", "", err
	}
	if data.SelectAttrValue("NotBefore", "") != "" {
		return "", "", "", errors.New("bearer SAML subject confirmation data must not carry NotBefore")
	}
	confirmationExpiry, err := parseInstant(data.SelectAttrValue("NotOnOrAfter", ""), "SAML subject confirmation NotOnOrAfter")
	if err != nil {
		return "", "", "", err
	}
	if cfg.checks.conditions && !cfg.now.Before(confirmationExpiry.Add(cfg.skew)) {
		return "", "", "", errors.New("SAML subject confirmation is expired")
	}
	if cfg.checks.recipient && data.SelectAttrValue("Recipient", "") != cfg.ACSURL {
		return "", "", "", errors.New("SAML subject confirmation Recipient does not match the configured assertion consumer service URL")
	}
	inResponseTo := data.SelectAttrValue("InResponseTo", "")
	if cfg.checks.inResponseTo && !matchesRequestID(inResponseTo, request.ExpectedInResponseTo) {
		if request.ExpectedInResponseTo == "" {
			return "", "", "", errors.New("SAML assertion answers a request this flow did not make")
		}
		return "", "", "", errors.New("SAML assertion InResponseTo does not match the request derived from the binding challenge")
	}
	return subject, format, inResponseTo, nil
}

// readSessionIndex reports the optional session index for diagnosis.
func readSessionIndex(assertion *etree.Element, cfg resolved) (string, error) {
	statement, present, err := optionalChildNS(assertion, NamespaceAssertion, "AuthnStatement", "SAML assertion")
	if err != nil || !present {
		return "", err
	}
	if raw := statement.SelectAttrValue("SessionNotOnOrAfter", ""); raw != "" {
		expiry, parseErr := parseInstant(raw, "SAML SessionNotOnOrAfter")
		if parseErr != nil {
			return "", parseErr
		}
		if cfg.checks.conditions && !cfg.now.Before(expiry.Add(cfg.skew)) {
			return "", errors.New("SAML authentication session is expired")
		}
	}
	index := statement.SelectAttrValue("SessionIndex", "")
	if len(index) > MaxSAMLIDBytes {
		return "", errors.New("SAML SessionIndex is too long")
	}
	return index, nil
}

// parseInstant parses a required xsd:dateTime and normalises it to UTC.
func parseInstant(raw, what string) (time.Time, error) {
	if raw == "" {
		return time.Time{}, fmt.Errorf("%s is required", what)
	}
	if len(raw) > 64 {
		return time.Time{}, fmt.Errorf("%s is not a valid instant", what)
	}
	value, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s is not a valid instant", what)
	}
	return value.UTC(), nil
}

// matchesRequestID compares a presented InResponseTo against the expected one.
//
// An empty expectation requires an ABSENT InResponseTo rather than accepting
// any value. An assertion minted in answer to a request this flow never made
// is not evidence about this flow.
func matchesRequestID(presented, expected string) bool {
	if expected == "" {
		return presented == ""
	}
	if presented == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(presented), []byte(expected)) == 1
}

// validXMLID reports whether value is a usable xsd:ID.
//
// A colon is excluded so that the "#id" fragment in a signature Reference has
// exactly one reading.
func validXMLID(value string) bool {
	if value == "" || len(value) > MaxSAMLIDBytes {
		return false
	}
	for index, char := range value {
		switch {
		case char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z', char == '_':
		case index > 0 && (char >= '0' && char <= '9' || char == '-' || char == '.'):
		default:
			return false
		}
	}
	return true
}

// canonicalHTTPSValue mirrors the issuer grammar signed state already uses.
func canonicalHTTPSValue(value string) bool {
	if value == "" || len(value) > protocol.MaxIdentityIssuerBytes || value != strings.TrimSpace(value) || strings.ContainsAny(value, "\r\n\x00") {
		return false
	}
	parsed, err := url.Parse(value)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && parsed.Fragment == ""
}
