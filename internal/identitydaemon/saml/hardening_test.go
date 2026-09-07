package saml

import (
	"bytes"
	"crypto"
	"fmt"
	"strings"
	"testing"
	"time"

	dsig "github.com/russellhaering/goxmldsig"
)

// Documents are spliced as raw bytes rather than built through etree, because
// an attacker submits bytes and a tree builder would helpfully escape exactly
// the constructs under test.

func withPrefix(raw []byte, prefix string) []byte { return append([]byte(prefix), raw...) }

const externalEntityDoctype = `<!DOCTYPE Response [<!ENTITY xxe SYSTEM "file:///etc/passwd">]>`

const billionLaughsDoctype = `<!DOCTYPE Response [` +
	`<!ENTITY lol "lol">` +
	`<!ENTITY lol1 "&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;&lol;">` +
	`<!ENTITY lol2 "&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;&lol1;">` +
	`<!ENTITY lol3 "&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;&lol2;">` +
	`<!ENTITY lol4 "&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;&lol3;">]>`

func xxeDocument(t *testing.T, provider *identityProvider) []byte {
	t.Helper()
	raw := buildAssertion(t, provider, defaultOptions())
	raw = bytes.Replace(raw, []byte(">"+testSubject+"<"), []byte(">&xxe;<"), 1)
	return withPrefix(raw, externalEntityDoctype)
}

func billionLaughsDocument(t *testing.T, provider *identityProvider) []byte {
	t.Helper()
	raw := buildAssertion(t, provider, defaultOptions())
	raw = bytes.Replace(raw, []byte(">"+testSubject+"<"), []byte(">&lol4;<"), 1)
	return withPrefix(raw, billionLaughsDoctype)
}

func benignDoctypeDocument(t *testing.T, provider *identityProvider) []byte {
	t.Helper()
	return withPrefix(buildAssertion(t, provider, defaultOptions()), "<!DOCTYPE Response>")
}

// attackerSubject is a NameID the attacker genuinely controls at the identity
// provider. The victim's address is a prefix of it.
const attackerSubject = testSubject + ".attacker.example"

// commentInNameIDDocument reproduces the SAML comment-truncation attack
// (the CVE-2017-11427 class) faithfully.
//
// The identity provider legitimately signs an assertion for a NameID the
// attacker owns, "user@example.com.attacker.example". The attacker then
// splices an empty comment at the victim's address boundary. Exclusive
// canonicalization without comments strips the comment before digesting, so
// the signature STILL VERIFIES over the original text. The only question left
// is what the service provider reads back, and a reader that returns the
// leading character-data run returns the victim's address.
func commentInNameIDDocument(t *testing.T, provider *identityProvider) []byte {
	t.Helper()
	options := defaultOptions()
	options.Subject = attackerSubject
	raw := buildAssertion(t, provider, options)
	spliced := bytes.Replace(raw, []byte(">"+attackerSubject+"<"), []byte(">"+testSubject+"<!---->.attacker.example<"), 1)
	if bytes.Equal(spliced, raw) {
		t.Fatal("comment splice did not apply")
	}
	return spliced
}

func deeplyNestedDocument(t *testing.T, provider *identityProvider) []byte {
	t.Helper()
	options := defaultOptions()
	options.Depth = MaxDepth + 8
	return buildAssertion(t, provider, options)
}

func oversizedDocument(t *testing.T, provider *identityProvider) []byte {
	t.Helper()
	options := defaultOptions()
	options.Padding = MaxDocumentBytes
	return buildAssertion(t, provider, options)
}

func processingInstructionDocument(t *testing.T, provider *identityProvider) []byte {
	t.Helper()
	return withPrefix(buildAssertion(t, provider, defaultOptions()), `<?manifest inject?>`)
}

func duplicateAttributeDocument(t *testing.T, provider *identityProvider) []byte {
	t.Helper()
	raw := buildAssertion(t, provider, defaultOptions())
	return bytes.Replace(raw, []byte(`<samlp:Status>`), []byte(`<samlp:Status a="1" a="2">`), 1)
}

func TestParserHardeningRefusals(t *testing.T) {
	provider := testIdP(t)
	cases := []struct {
		name     string
		document func(*testing.T, *identityProvider) []byte
		reason   string
	}{
		{"external-entity-xxe", xxeDocument, "must not contain a DTD"},
		{"entity-expansion-billion-laughs", billionLaughsDocument, "must not contain a DTD"},
		{"any-doctype-at-all", benignDoctypeDocument, "must not contain a DTD"},
		{"comment-anywhere", commentInNameIDDocument, "must not contain comments"},
		{"nesting-beyond-the-depth-bound", deeplyNestedDocument, "nesting exceeds"},
		{"document-beyond-the-size-bound", oversizedDocument, "must be between 1 and"},
		{"processing-instruction", processingInstructionDocument, "must not contain processing instructions"},
		{"duplicate-attribute", duplicateAttributeDocument, "duplicate attribute"},
		{"byte-order-mark", func(t *testing.T, p *identityProvider) []byte {
			return append([]byte{0xEF, 0xBB, 0xBF}, buildAssertion(t, p, defaultOptions())...)
		}, "byte-order mark"},
		{"invalid-utf8", func(t *testing.T, p *identityProvider) []byte {
			return bytes.Replace(buildAssertion(t, p, defaultOptions()), []byte(testSubject), []byte("user\xff@x.com"), 1)
		}, "valid UTF-8"},
		{"empty-document", func(*testing.T, *identityProvider) []byte { return nil }, "must be between 1 and"},
		{"declared-non-utf8-encoding", func(t *testing.T, p *identityProvider) []byte {
			return withPrefix(buildAssertion(t, p, defaultOptions()), `<?xml version="1.0" encoding="UTF-16"?>`)
		}, "not well-formed"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			mustRefuse(t, baseConfig(provider), testCase.document(t, provider), baseRequest(), testCase.reason)
		})
	}
}

// The SAML comment-truncation class, proven at the layer that actually
// prevents it rather than at the layer that happens to refuse the document.
//
// With the comment guard disabled the document parses, and the subject read
// out is the WHOLE signed text. A verifier that returned only the leading run
// would bind "user@example.com" while the identity provider signed
// "user@example.com.attacker.example".
func TestCommentInNameIDDoesNotTruncateTheSubject(t *testing.T) {
	provider := testIdP(t)
	config := baseConfig(provider)
	guards := allGuards()
	guards.comments = false
	config.guards = &guards
	result, err := config.Verify(commentInNameIDDocument(t, provider), baseRequest())
	if err != nil {
		t.Fatalf("expected the spliced document to still verify with the comment guard disabled: %v", err)
	}
	if result.Subject == testSubject {
		t.Fatal("subject was truncated at the comment: the verifier read the victim's address out of an assertion signed for the attacker's")
	}
	if result.Subject != attackerSubject {
		t.Fatalf("expected the whole signed subject, got %q", result.Subject)
	}
}

// mutation is one guard, one canned document, and what happens both ways.
type mutation struct {
	name string
	// document is the canned bad document.
	document func(*testing.T, *identityProvider) []byte
	// guardedReason is the refusal while every guard is enabled.
	guardedReason string
	// disable turns off exactly one guard.
	disable func(*hardeningGuards, *verifyGuards)
	// fallback is empty when disabling the guard ADMITS the document, and
	// otherwise names the next layer that still refuses it. Recording the second
	// layer rather than pretending it is absent is the honest form of this
	// proof: defence in depth is only defence if it is written down.
	fallback string
	// request overrides the default expectation.
	request *Request
	// config adjusts the verifier, for cases like replay that need state.
	prepare func(*testing.T, *identityProvider, Config) (Config, []byte)
}

func TestEachGuardIsLoadBearing(t *testing.T) {
	provider := testIdP(t)
	unsolicited := Request{}
	mutations := []mutation{
		{name: "doctype", document: benignDoctypeDocument, guardedReason: "must not contain a DTD",
			disable: func(h *hardeningGuards, _ *verifyGuards) { h.doctype = false }},
		{name: "doctype-still-blocks-xxe-via-the-decoder", document: xxeDocument, guardedReason: "must not contain a DTD",
			disable:  func(h *hardeningGuards, _ *verifyGuards) { h.doctype = false },
			fallback: "not well-formed"},
		{name: "doctype-still-blocks-entity-expansion-via-the-decoder", document: billionLaughsDocument, guardedReason: "must not contain a DTD",
			disable:  func(h *hardeningGuards, _ *verifyGuards) { h.doctype = false },
			fallback: "not well-formed"},
		{name: "depth", document: deeplyNestedDocument, guardedReason: "nesting exceeds",
			disable: func(h *hardeningGuards, _ *verifyGuards) { h.depth = false }},
		{name: "size", document: oversizedDocument, guardedReason: "must be between 1 and",
			disable: func(h *hardeningGuards, _ *verifyGuards) { h.size = false }},
		{name: "processing-instructions", document: processingInstructionDocument, guardedReason: "must not contain processing instructions",
			disable: func(h *hardeningGuards, _ *verifyGuards) { h.procInst = false }},
		{name: "comments", document: commentInNameIDDocument, guardedReason: "must not contain comments",
			disable: func(h *hardeningGuards, _ *verifyGuards) { h.comments = false }},
		{name: "duplicate-attributes", document: duplicateAttributeDocument, guardedReason: "duplicate attribute",
			disable: func(h *hardeningGuards, _ *verifyGuards) { h.duplicateAttrs = false }},

		{name: "single-assertion", guardedReason: "exactly one assertion",
			document: func(t *testing.T, p *identityProvider) []byte {
				options := defaultOptions()
				options.SecondAssertion = true
				return buildAssertion(t, p, options)
			},
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.singleAssertion = false }},
		{name: "single-assertion-still-blocks-wrapping-via-signature-placement", guardedReason: "exactly one assertion",
			document: func(t *testing.T, p *identityProvider) []byte {
				options := defaultOptions()
				options.WrapInResponse = false
				return wrapSignedAssertionInEvilAssertion(t, buildAssertion(t, p, options))
			},
			disable:  func(_ *hardeningGuards, v *verifyGuards) { v.singleAssertion = false },
			fallback: "direct child of the assertion"},
		{name: "assertion-signed-still-blocks-the-duo-bypass-via-preflight", guardedReason: "must carry exactly one signature",
			document: func(t *testing.T, p *identityProvider) []byte {
				options := defaultOptions()
				options.Sign = signResponseOnly
				return buildAssertion(t, p, options)
			},
			disable:  func(_ *hardeningGuards, v *verifyGuards) { v.assertionSigned = false },
			fallback: "requires exactly one Signature"},
		{name: "trust-anchor", guardedReason: "does not chain to a signed trust anchor",
			document: func(t *testing.T, p *identityProvider) []byte {
				options := defaultOptions()
				options.Signer = &p.rogue
				return buildAssertion(t, p, options)
			},
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.trustAnchor = false }},
		{name: "issuer-allowlist", guardedReason: "issuer is not signed-allowlisted",
			document: func(t *testing.T, p *identityProvider) []byte {
				options := defaultOptions()
				options.Issuer = testOtherIssuer
				return buildAssertion(t, p, options)
			},
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.issuerAllowlist = false }},
		{name: "audience", guardedReason: "does not name this service provider",
			document: func(t *testing.T, p *identityProvider) []byte {
				options := defaultOptions()
				options.Audience = "https://other.example.com/sp"
				return buildAssertion(t, p, options)
			},
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.audience = false }},
		{name: "conditions", guardedReason: "assertion is expired",
			document: func(t *testing.T, p *identityProvider) []byte {
				options := defaultOptions()
				options.NotBefore = testNow().Add(-30 * time.Minute)
				options.NotOnOrAfter = testNow().Add(-20 * time.Minute)
				options.ConfirmationExpiry = testNow().Add(-20 * time.Minute)
				return buildAssertion(t, p, options)
			},
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.conditions = false }},
		{name: "recipient", guardedReason: "Recipient does not match",
			document: func(t *testing.T, p *identityProvider) []byte {
				options := defaultOptions()
				options.Recipient = "https://attacker.example.com/acs"
				return buildAssertion(t, p, options)
			},
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.recipient = false }},
		{name: "in-response-to", guardedReason: "InResponseTo does not match",
			document: func(t *testing.T, p *identityProvider) []byte {
				options := defaultOptions()
				options.InResponseTo = "_deadbeef"
				options.ResponseInResponseTo = "_deadbeef"
				return buildAssertion(t, p, options)
			},
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.inResponseTo = false }},
		{name: "in-response-to-unsolicited", guardedReason: "InResponseTo",
			document: func(t *testing.T, p *identityProvider) []byte { return buildAssertion(t, p, defaultOptions()) },
			request:  &unsolicited,
			disable:  func(_ *hardeningGuards, v *verifyGuards) { v.inResponseTo = false }},
		{name: "nameid-format", guardedReason: "transient SAML NameIDs cannot be bound",
			document: func(t *testing.T, p *identityProvider) []byte {
				options := defaultOptions()
				options.NameIDFormat = FormatTransient
				return buildAssertion(t, p, options)
			},
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.nameIDFormat = false }},
		{name: "response-status", guardedReason: "status is not Success",
			document: func(t *testing.T, p *identityProvider) []byte {
				options := defaultOptions()
				options.ResponseStatus = "urn:oasis:names:tc:SAML:2.0:status:Responder"
				return buildAssertion(t, p, options)
			},
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.responseStatus = false }},
		{name: "algorithms-sha1", guardedReason: "signature algorithm is not accepted",
			document: func(t *testing.T, p *identityProvider) []byte {
				options := defaultOptions()
				options.SignatureMethod = dsig.RSASHA1SignatureMethod
				options.Hash = crypto.SHA1
				return buildAssertion(t, p, options)
			},
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.algorithms = false }},
		{name: "transforms", guardedReason: "transforms must be enveloped-signature",
			document: func(t *testing.T, p *identityProvider) []byte {
				return withExtraTransform(t, buildAssertion(t, p, defaultOptions()), "http://www.w3.org/TR/1999/REC-xslt-19991116")
			},
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.transforms = false },
			// goxmldsig refuses transform algorithms it does not implement,
			// so this guard's job is to state the reason precisely and to
			// refuse the ones goxmldsig DOES implement but this bridge will
			// not accept.
			fallback: "signature is invalid"},
		{name: "signature-shape", guardedReason: "reference does not name the assertion",
			document: func(t *testing.T, p *identityProvider) []byte {
				return withReferenceURI(t, buildAssertion(t, p, defaultOptions()), "")
			},
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.signatureShape = false },
			// An emptied Reference URI makes goxmldsig digest a different
			// element than the signer did, so the digest comparison catches
			// it second. The guard exists to refuse it by name, and to refuse
			// the URIs that WOULD still digest correctly.
			fallback: "signature is invalid"},
		{name: "replay", guardedReason: "already been presented",
			disable: func(_ *hardeningGuards, v *verifyGuards) { v.replay = false },
			prepare: func(t *testing.T, p *identityProvider, config Config) (Config, []byte) {
				raw := buildAssertion(t, p, defaultOptions())
				mustVerify(t, config, raw, baseRequest())
				return config, raw
			}},
	}
	for _, testCase := range mutations {
		t.Run(testCase.name, func(t *testing.T) {
			request := baseRequest()
			if testCase.request != nil {
				request = *testCase.request
			}
			build := func() (Config, []byte) {
				config := baseConfig(provider)
				if testCase.prepare != nil {
					return testCase.prepare(t, provider, config)
				}
				return config, testCase.document(t, provider)
			}

			// Guarded: the document is refused, for this guard's reason.
			guardedConfig, raw := build()
			mustRefuse(t, guardedConfig, raw, request, testCase.guardedReason)

			// Mutated: exactly one guard is turned off.
			mutatedConfig, mutatedRaw := build()
			guards, checks := allGuards(), allChecks()
			testCase.disable(&guards, &checks)
			mutatedConfig.guards, mutatedConfig.checks = &guards, &checks
			_, err := mutatedConfig.Verify(mutatedRaw, request)
			if testCase.fallback == "" {
				if err != nil {
					t.Fatalf("disabling %s should have admitted the document, but it was refused: %v", testCase.name, err)
				}
			} else {
				if err == nil {
					t.Fatalf("disabling %s admitted the document; the fallback layer %q did not fire", testCase.name, testCase.fallback)
				}
				if !strings.Contains(err.Error(), testCase.fallback) {
					t.Fatalf("disabling %s should fall through to %q, got %v", testCase.name, testCase.fallback, err)
				}
			}

			// Restored: the guard is load-bearing again.
			restoredConfig, restoredRaw := build()
			mustRefuse(t, restoredConfig, restoredRaw, request, testCase.guardedReason)
		})
	}
}

var _ = fmt.Sprintf
