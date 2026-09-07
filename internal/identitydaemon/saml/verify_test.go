package saml

import (
	"bytes"
	"crypto"
	"strings"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/chebizarro/nostrig/internal/protocol"
	dsig "github.com/russellhaering/goxmldsig"
)

func mustVerify(t *testing.T, config Config, raw []byte, request Request) Assertion {
	t.Helper()
	result, err := config.Verify(raw, request)
	if err != nil {
		t.Fatalf("expected acceptance, got refusal: %v", err)
	}
	return result
}

func mustRefuse(t *testing.T, config Config, raw []byte, request Request, reason string) error {
	t.Helper()
	_, err := config.Verify(raw, request)
	if err == nil {
		t.Fatalf("expected refusal mentioning %q, got acceptance", reason)
	}
	if !strings.Contains(err.Error(), reason) {
		t.Fatalf("expected refusal mentioning %q, got %v", reason, err)
	}
	return err
}

// A signed assertion from an allowlisted issuer produces the same identity the
// OIDC path produces, in both the wrapped and bare shapes.
func TestVerifiedAssertionYieldsIssuerAndSubject(t *testing.T) {
	provider := testIdP(t)
	for _, shape := range []struct {
		name    string
		wrapped bool
	}{{"response-wrapped", true}, {"bare-assertion", false}} {
		t.Run(shape.name, func(t *testing.T) {
			options := defaultOptions()
			options.WrapInResponse = shape.wrapped
			result := mustVerify(t, baseConfig(provider), buildAssertion(t, provider, options), baseRequest())
			if result.Issuer != testIssuer || result.Subject != testSubject {
				t.Fatalf("unexpected identity %+v", result)
			}
			if result.ID != options.ID || result.InResponseTo != testRequestID {
				t.Fatalf("unexpected binding fields %+v", result)
			}
			if result.SigningCertificate == nil || !bytes.Equal(result.SigningCertificate.Raw, provider.selfSigned.der) {
				t.Fatal("expected the pinned self-signed certificate to be reported")
			}
		})
	}
}

// The subject hash a SAML assertion produces is byte-identical to the one the
// OIDC path produces for the same issuer and subject. This is the whole claim
// of the item: after verification the two protocols are one flow.
func TestSAMLAndOIDCProduceTheSameSubjectHash(t *testing.T) {
	provider := testIdP(t)
	salt := strings.Repeat("ab", 32)
	result := mustVerify(t, baseConfig(provider), buildAssertion(t, provider, defaultOptions()), baseRequest())
	fromSAML, err := protocol.IdentitySubjectHash(salt, result.Issuer, result.Subject)
	if err != nil {
		t.Fatalf("hash SAML identity: %v", err)
	}
	fromOIDC, err := protocol.IdentitySubjectHash(salt, testIssuer, testSubject)
	if err != nil {
		t.Fatalf("hash OIDC identity: %v", err)
	}
	if fromSAML != fromOIDC {
		t.Fatalf("SAML and OIDC subject hashes differ: %s vs %s", fromSAML, fromOIDC)
	}
}

// A certificate that chains to a pinned CA is accepted, which is what makes
// certificate rollover possible without re-signing repository state.
func TestChainToPinnedAnchorIsAccepted(t *testing.T) {
	provider := testIdP(t)
	options := defaultOptions()
	options.Signer = &provider.leaf
	options.Chain = []keyPair{provider.intermediate}
	config := baseConfig(provider)
	config.Issuers = provider.pinnedRoot()
	result := mustVerify(t, config, buildAssertion(t, provider, options), baseRequest())
	if !bytes.Equal(result.SigningCertificate.Raw, provider.leaf.der) {
		t.Fatal("expected the leaf certificate to be reported")
	}
}

// The footgun this whole trust path exists to refuse: a syntactically perfect
// assertion signed by a certificate the assertion supplies itself.
func TestSelfSuppliedCertificateWithoutAnAnchorIsRefused(t *testing.T) {
	provider := testIdP(t)
	options := defaultOptions()
	options.Signer = &provider.rogue
	mustRefuse(t, baseConfig(provider), buildAssertion(t, provider, options), baseRequest(), "does not chain to a signed trust anchor")
}

// A leaf that chains to a CA which is NOT pinned is refused: chaining to some
// certificate authority is not the same as chaining to the configured one.
func TestChainToAnUnpinnedAuthorityIsRefused(t *testing.T) {
	provider := testIdP(t)
	options := defaultOptions()
	options.Signer = &provider.leaf
	options.Chain = []keyPair{provider.intermediate}
	mustRefuse(t, baseConfig(provider), buildAssertion(t, provider, options), baseRequest(), "does not chain to a signed trust anchor")
}

func TestSignatureFailureModes(t *testing.T) {
	provider := testIdP(t)
	cases := []struct {
		name   string
		build  func(*testing.T, *identityProvider) []byte
		reason string
	}{
		{"tampered-subject-after-signing", func(t *testing.T, p *identityProvider) []byte {
			raw := buildAssertion(t, p, defaultOptions())
			return bytes.Replace(raw, []byte(">"+testSubject+"<"), []byte(">attacker@example.com<"), 1)
		}, "signature is invalid"},
		{"unsigned-assertion", func(t *testing.T, p *identityProvider) []byte {
			options := defaultOptions()
			options.Sign = signNothing
			return buildAssertion(t, p, options)
		}, "must carry exactly one signature"},
		// The Duo bypass class: the envelope is signed, the assertion is not.
		{"response-signed-assertion-unsigned", func(t *testing.T, p *identityProvider) []byte {
			options := defaultOptions()
			options.Sign = signResponseOnly
			return buildAssertion(t, p, options)
		}, "must carry exactly one signature"},
		{"sha1-signature-method", func(t *testing.T, p *identityProvider) []byte {
			options := defaultOptions()
			options.SignatureMethod = dsig.RSASHA1SignatureMethod
			options.Hash = crypto.SHA1
			return buildAssertion(t, p, options)
		}, "signature algorithm is not accepted"},
		{"sha1-digest-method", func(t *testing.T, p *identityProvider) []byte {
			return withDigestAlgorithm(t, buildAssertion(t, p, defaultOptions()), "http://www.w3.org/2000/09/xmldsig#sha1")
		}, "digest algorithm is not accepted"},
		{"extra-xpath-transform", func(t *testing.T, p *identityProvider) []byte {
			return withExtraTransform(t, buildAssertion(t, p, defaultOptions()), "http://www.w3.org/TR/1999/REC-xslt-19991116")
		}, "transforms must be enveloped-signature then exclusive canonicalization"},
		{"reference-uri-emptied", func(t *testing.T, p *identityProvider) []byte {
			return withReferenceURI(t, buildAssertion(t, p, defaultOptions()), "")
		}, "reference does not name the assertion"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			mustRefuse(t, baseConfig(provider), testCase.build(t, provider), baseRequest(), testCase.reason)
		})
	}
}

// Signature wrapping: a validly signed assertion is demoted into an attacker's
// assertion, so that the node validated and the node read differ.
func TestSignatureWrappingIsRefused(t *testing.T) {
	provider := testIdP(t)
	signed := buildAssertion(t, provider, func() assertionOptions {
		options := defaultOptions()
		options.WrapInResponse = false
		return options
	}())
	mustRefuse(t, baseConfig(provider), wrapSignedAssertionInEvilAssertion(t, signed), baseRequest(), "exactly one assertion")
}

func TestIssuerAllowlistFailureModes(t *testing.T) {
	provider := testIdP(t)
	options := defaultOptions()
	options.Issuer = testOtherIssuer
	mustRefuse(t, baseConfig(provider), buildAssertion(t, provider, options), baseRequest(), "issuer is not signed-allowlisted")
}

func TestConditionFailureModes(t *testing.T) {
	provider := testIdP(t)
	cases := []struct {
		name   string
		mutate func(*assertionOptions)
		reason string
	}{
		{"expired", func(o *assertionOptions) {
			o.NotBefore = testNow().Add(-30 * time.Minute)
			o.NotOnOrAfter = testNow().Add(-20 * time.Minute)
			o.ConfirmationExpiry = testNow().Add(-20 * time.Minute)
		}, "assertion is expired"},
		{"not-yet-valid", func(o *assertionOptions) {
			o.NotBefore = testNow().Add(20 * time.Minute)
			o.NotOnOrAfter = testNow().Add(30 * time.Minute)
			o.ConfirmationExpiry = testNow().Add(30 * time.Minute)
		}, "is not yet valid"},
		{"window-longer-than-the-lifetime-ceiling", func(o *assertionOptions) {
			o.NotBefore = testNow().Add(-time.Minute)
			o.NotOnOrAfter = testNow().Add(72 * time.Hour)
		}, "validity window exceeds"},
		{"missing-conditions", func(o *assertionOptions) { o.OmitConditions = true }, "exactly one Conditions"},
		{"missing-audience-restriction", func(o *assertionOptions) { o.OmitAudience = true }, "no audience restriction"},
		{"wrong-audience", func(o *assertionOptions) { o.Audience = "https://other.example.com/sp" }, "does not name this service provider"},
		// Multiple AudienceRestriction elements are conjunctive: one that
		// admits us plus one that does not is an assertion not meant for us.
		{"conjunctive-audience-restriction-not-satisfied", func(o *assertionOptions) {
			o.ExtraAudienceRestrict = []string{"https://other.example.com/sp"}
		}, "does not name this service provider"},
		{"expired-subject-confirmation", func(o *assertionOptions) {
			o.ConfirmationExpiry = testNow().Add(-time.Hour)
		}, "subject confirmation is expired"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			options := defaultOptions()
			testCase.mutate(&options)
			mustRefuse(t, baseConfig(provider), buildAssertion(t, provider, options), baseRequest(), testCase.reason)
		})
	}
}

func TestSubjectAndRecipientFailureModes(t *testing.T) {
	provider := testIdP(t)
	cases := []struct {
		name    string
		mutate  func(*assertionOptions)
		request Request
		reason  string
	}{
		{"wrong-recipient", func(o *assertionOptions) { o.Recipient = "https://attacker.example.com/acs" }, baseRequest(), "Recipient does not match"},
		{"missing-recipient", func(o *assertionOptions) { o.Recipient = "" }, baseRequest(), "Recipient does not match"},
		{"in-response-to-mismatch", func(o *assertionOptions) {
			o.InResponseTo = "_deadbeef"
			o.ResponseInResponseTo = "_deadbeef"
		}, baseRequest(), "InResponseTo does not match"},
		{"in-response-to-absent-when-expected", func(o *assertionOptions) {
			o.InResponseTo = ""
			o.ResponseInResponseTo = ""
		}, baseRequest(), "InResponseTo does not match"},
		// An unsolicited assertion presented into a flow that made no request.
		{"unsolicited-assertion-into-an-idp-initiated-check", func(o *assertionOptions) {}, Request{}, "InResponseTo"},
		{"non-bearer-confirmation", func(o *assertionOptions) {
			o.ConfirmationMethod = "urn:oasis:names:tc:SAML:2.0:cm:holder-of-key"
		}, baseRequest(), "confirmation method must be bearer"},
		{"transient-nameid", func(o *assertionOptions) { o.NameIDFormat = FormatTransient }, baseRequest(), "transient SAML NameIDs cannot be bound"},
		{"unknown-nameid-format", func(o *assertionOptions) {
			o.NameIDFormat = "urn:oasis:names:tc:SAML:2.0:nameid-format:kerberos"
		}, baseRequest(), "NameID format is not accepted"},
		{"failed-response-status", func(o *assertionOptions) {
			o.ResponseStatus = "urn:oasis:names:tc:SAML:2.0:status:Responder"
		}, baseRequest(), "status is not Success"},
		{"response-destination-mismatch", func(o *assertionOptions) {
			o.ResponseDestination = "https://attacker.example.com/acs"
		}, baseRequest(), "Destination does not match"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			options := defaultOptions()
			testCase.mutate(&options)
			mustRefuse(t, baseConfig(provider), buildAssertion(t, provider, options), testCase.request, testCase.reason)
		})
	}
}

// One assertion identifies once.
func TestReplayIsRefused(t *testing.T) {
	provider := testIdP(t)
	config := baseConfig(provider)
	raw := buildAssertion(t, provider, defaultOptions())
	mustVerify(t, config, raw, baseRequest())
	mustRefuse(t, config, raw, baseRequest(), "already been presented")
}

// A nil replay guard is refused rather than silently defaulted to no checking.
func TestMissingReplayGuardIsRefused(t *testing.T) {
	provider := testIdP(t)
	config := baseConfig(provider)
	config.Replay = nil
	mustRefuse(t, config, buildAssertion(t, provider, defaultOptions()), baseRequest(), "replay guard is required")
}

// --- helpers that mutate an already-signed document -----------------------

func editSignedInfo(t *testing.T, raw []byte, edit func(*etree.Element)) []byte {
	t.Helper()
	document := etree.NewDocument()
	document.ReadSettings = etree.ReadSettings{PreserveDuplicateAttrs: true}
	if err := document.ReadFromBytes(raw); err != nil {
		t.Fatalf("reparse: %v", err)
	}
	found := descendantsNS(document.Root(), NamespaceSignature, "SignedInfo")
	if len(found) != 1 {
		t.Fatalf("expected one SignedInfo, found %d", len(found))
	}
	edit(found[0])
	return serialize(t, document)
}

func withDigestAlgorithm(t *testing.T, raw []byte, algorithm string) []byte {
	return editSignedInfo(t, raw, func(signedInfo *etree.Element) {
		for _, method := range descendantsNS(signedInfo, NamespaceSignature, "DigestMethod") {
			method.CreateAttr("Algorithm", algorithm)
		}
	})
}

func withReferenceURI(t *testing.T, raw []byte, uri string) []byte {
	return editSignedInfo(t, raw, func(signedInfo *etree.Element) {
		for _, reference := range descendantsNS(signedInfo, NamespaceSignature, "Reference") {
			reference.CreateAttr("URI", uri)
		}
	})
}

func withExtraTransform(t *testing.T, raw []byte, algorithm string) []byte {
	return editSignedInfo(t, raw, func(signedInfo *etree.Element) {
		for _, transforms := range descendantsNS(signedInfo, NamespaceSignature, "Transforms") {
			transform := transforms.CreateElement("ds:Transform")
			transform.CreateAttr("Algorithm", algorithm)
		}
	})
}

// wrapSignedAssertionInEvilAssertion builds the classic wrapping document: an
// unsigned assertion carrying the attacker's subject, with the genuinely
// signed assertion demoted into its Advice element.
func wrapSignedAssertionInEvilAssertion(t *testing.T, signed []byte) []byte {
	t.Helper()
	document := etree.NewDocument()
	if err := document.ReadFromBytes(signed); err != nil {
		t.Fatalf("reparse: %v", err)
	}
	genuine := document.Root().Copy()

	response := etree.NewElement("samlp:Response")
	response.CreateAttr("xmlns:samlp", NamespaceProtocol)
	response.CreateAttr("ID", "_response000000000000000000000009")
	response.CreateAttr("Version", "2.0")
	response.CreateAttr("IssueInstant", instant(testNow()))
	response.CreateAttr("Destination", testACSURL)
	response.CreateAttr("InResponseTo", testRequestID)
	responseIssuer := response.CreateElement("saml:Issuer")
	responseIssuer.CreateAttr("xmlns:saml", NamespaceAssertion)
	responseIssuer.SetText(testIssuer)
	status := response.CreateElement("samlp:Status")
	status.CreateElement("samlp:StatusCode").CreateAttr("Value", statusSuccess)

	evil := genuine.Copy()
	stripSignatures(evil)
	for _, nameID := range descendantsNS(evil, NamespaceAssertion, "NameID") {
		nameID.SetText("attacker@example.com")
	}
	advice := evil.CreateElement("saml:Advice")
	advice.AddChild(genuine)
	response.AddChild(evil)

	out := etree.NewDocument()
	out.SetRoot(response)
	return serialize(t, out)
}
