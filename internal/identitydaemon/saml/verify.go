package saml

import (
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/beevik/etree"
	"github.com/chebizarro/nostrig/internal/protocol"
	dsig "github.com/russellhaering/goxmldsig"
	"github.com/russellhaering/goxmldsig/etreeutils"
)

// Clock discipline. These mirror the OIDC path and the binding challenge
// rather than inventing a third notion of "recent".
const (
	// DefaultMaxSkew matches the one minute of future tolerance
	// VerifyChallenge already grants a signed challenge event. Two clock
	// tolerances in one ceremony would mean the ceremony has no tolerance.
	DefaultMaxSkew = time.Minute

	// DefaultMaxAssertionLifetime bounds NotOnOrAfter minus NotBefore.
	//
	// The flow this assertion feeds expires in ten minutes, so an assertion
	// valid for longer is already useless to it; an hour is generous headroom
	// for identity providers that mint wide windows, and still refuses the
	// year-long condition window that turns a captured assertion into a
	// standing credential.
	DefaultMaxAssertionLifetime = time.Hour
)

// NameID formats. Anything not listed is refused rather than treated as
// unspecified: a format this package has not reasoned about is a subject
// whose stability and scope it cannot vouch for.
const (
	FormatPersistent  = "urn:oasis:names:tc:SAML:2.0:nameid-format:persistent"
	FormatEmail       = "urn:oasis:names:tc:SAML:1.1:nameid-format:emailAddress"
	FormatUnspecified = "urn:oasis:names:tc:SAML:1.1:nameid-format:unspecified"
	FormatTransient   = "urn:oasis:names:tc:SAML:2.0:nameid-format:transient"
)

const (
	statusSuccess     = "urn:oasis:names:tc:SAML:2.0:status:Success"
	confirmationBeare = "urn:oasis:names:tc:SAML:2.0:cm:bearer"
	transformEnvelope = "http://www.w3.org/2000/09/xmldsig#enveloped-signature"
	transformExcC14N  = "http://www.w3.org/2001/10/xml-exc-c14n#"
)

// signatureMethods is this package's allowlist, deliberately narrower than
// goxmldsig's table, which still maps rsa-sha1 and ecdsa-sha1.
var signatureMethods = map[string]struct{}{
	"http://www.w3.org/2001/04/xmldsig-more#rsa-sha256":   {},
	"http://www.w3.org/2001/04/xmldsig-more#rsa-sha384":   {},
	"http://www.w3.org/2001/04/xmldsig-more#rsa-sha512":   {},
	"http://www.w3.org/2001/04/xmldsig-more#ecdsa-sha256": {},
	"http://www.w3.org/2001/04/xmldsig-more#ecdsa-sha384": {},
	"http://www.w3.org/2001/04/xmldsig-more#ecdsa-sha512": {},
}

// digestMethods is the matching digest allowlist; sha1 is absent on purpose.
var digestMethods = map[string]struct{}{
	"http://www.w3.org/2001/04/xmlenc#sha256":       {},
	"http://www.w3.org/2001/04/xmldsig-more#sha384": {},
	"http://www.w3.org/2001/04/xmlenc#sha512":       {},
}

var nameIDFormats = map[string]struct{}{
	FormatPersistent:  {},
	FormatEmail:       {},
	FormatUnspecified: {},
}

// Assertion is the verified result. It carries no attribute statements: this
// bridge identifies a subject and nothing else, and an attribute it does not
// read is an attribute it cannot be confused by.
type Assertion struct {
	// Issuer is the IdP entity ID, matched against the signed allowlist.
	Issuer string
	// Subject is the raw NameID value. It is used to derive a salted subject
	// hash in memory and is never journaled or published, exactly as the OIDC
	// subject is not.
	Subject string
	// NameIDFormat is the accepted format of Subject.
	NameIDFormat string
	// ID is the assertion's own ID, the value the replay guard records.
	ID string
	// InResponseTo is the request ID the assertion answers, if any.
	InResponseTo string
	// NotBefore and NotOnOrAfter are the assertion's condition bounds.
	NotBefore, NotOnOrAfter time.Time
	// SessionIndex is reported for operator diagnosis only.
	SessionIndex string
	// SigningCertificate is the certificate that actually verified, so a
	// caller can log which pinned anchor was exercised during rollover.
	SigningCertificate *x509.Certificate
}

// Request states what the assertion must be answering.
type Request struct {
	// ExpectedInResponseTo is the SAML request ID derived from the flow state.
	//
	// When set, the assertion MUST carry a matching InResponseTo. When empty,
	// the assertion MUST NOT carry one at all: an assertion minted in answer
	// to somebody else's request is not an answer to this flow, and accepting
	// it "because InResponseTo is optional" is how an unsolicited assertion
	// becomes a login.
	ExpectedInResponseTo string
}

// Config is one service provider's verification policy.
type Config struct {
	// EntityID is this coordinator's SP entity ID and the only value accepted
	// in an AudienceRestriction.
	EntityID string
	// ACSURL is the assertion consumer service URL and the only value
	// accepted in a SubjectConfirmationData Recipient.
	ACSURL string
	// Issuers is the signed allowlist, carrying each issuer's trust anchors.
	// It comes from manifest.identity-authority.v1 and never from local
	// configuration.
	Issuers []protocol.IdentitySAMLIssuerV1
	// Now, MaxSkew, and MaxAssertionLifetime are the clock discipline.
	Now                  func() time.Time
	MaxSkew              time.Duration
	MaxAssertionLifetime time.Duration
	// Replay must be set. A nil guard is refused rather than defaulted to no
	// checking, so that skipping replay protection is always a visible call
	// to NoReplayGuard at the call site.
	Replay ReplayGuard

	// guards and checks are test-only mutation seams. Production paths always
	// see every guard enabled; the tests disable exactly one at a time to
	// prove that each is load-bearing.
	guards *hardeningGuards
	checks *verifyGuards
}

// verifyGuards enumerates the assertion-level guards for mutation testing.
type verifyGuards struct {
	singleAssertion   bool
	assertionSigned   bool
	signatureShape    bool
	algorithms        bool
	transforms        bool
	trustAnchor       bool
	issuerAllowlist   bool
	audience          bool
	conditions        bool
	recipient         bool
	inResponseTo      bool
	nameIDFormat      bool
	responseStatus    bool
	replay            bool
	validatedReadback bool
}

func allChecks() verifyGuards {
	return verifyGuards{singleAssertion: true, assertionSigned: true, signatureShape: true, algorithms: true, transforms: true, trustAnchor: true, issuerAllowlist: true, audience: true, conditions: true, recipient: true, inResponseTo: true, nameIDFormat: true, responseStatus: true, replay: true, validatedReadback: true}
}

type resolved struct {
	Config
	now      time.Time
	skew     time.Duration
	lifetime time.Duration
	guards   hardeningGuards
	checks   verifyGuards
}

func (c Config) resolve() (resolved, error) {
	out := resolved{Config: c, skew: c.MaxSkew, lifetime: c.MaxAssertionLifetime, guards: allGuards(), checks: allChecks()}
	if c.guards != nil {
		out.guards = *c.guards
	}
	if c.checks != nil {
		out.checks = *c.checks
	}
	if out.skew == 0 {
		out.skew = DefaultMaxSkew
	}
	if out.lifetime == 0 {
		out.lifetime = DefaultMaxAssertionLifetime
	}
	if out.skew < 0 || out.lifetime <= 0 {
		return out, errors.New("SAML clock discipline must be non-negative")
	}
	out.now = time.Now().UTC()
	if c.Now != nil {
		out.now = c.Now().UTC()
	}
	if !canonicalHTTPSValue(c.EntityID) {
		return out, errors.New("SAML service provider entity ID must be a canonical absolute https URL")
	}
	if !canonicalHTTPSValue(c.ACSURL) {
		return out, errors.New("SAML assertion consumer service URL must be a canonical absolute https URL")
	}
	if len(c.Issuers) == 0 {
		return out, errors.New("no signed-allowlisted SAML issuers are configured")
	}
	if c.Replay == nil {
		return out, errors.New("a SAML replay guard is required; pass NoReplayGuard() to opt out explicitly")
	}
	return out, nil
}

// Verify checks a SAML 2.0 assertion end to end and returns its identity.
//
// Every refusal states its reason. No refusal reveals assertion content: the
// caller is a bridge endpoint, and a verifier that echoes what it rejected is
// an oracle.
func (c Config) Verify(raw []byte, request Request) (Assertion, error) {
	cfg, err := c.resolve()
	if err != nil {
		return Assertion{}, err
	}
	document, err := parseHardened(raw, cfg.guards)
	if err != nil {
		return Assertion{}, err
	}
	assertionEl, err := locateAssertion(document, cfg, request)
	if err != nil {
		return Assertion{}, err
	}

	// Detach the assertion with its inherited namespace declarations before
	// anything touches it. Without this the subtree loses the xmlns bindings
	// declared on the enclosing Response, which breaks both namespace
	// resolution and the exclusive canonicalization the digest depends on.
	parentContext, err := etreeutils.NSBuildParentContext(assertionEl)
	if err != nil {
		return Assertion{}, errors.New("SAML assertion namespace context is invalid")
	}
	detached, err := etreeutils.NSDetatch(parentContext, assertionEl)
	if err != nil {
		return Assertion{}, errors.New("SAML assertion could not be detached from its namespace context")
	}

	assertionID := detached.SelectAttrValue("ID", "")
	if !validXMLID(assertionID) {
		return Assertion{}, errors.New("SAML assertion ID is missing or not a valid xsd:ID")
	}
	if err = preflightSignature(detached, assertionID, cfg); err != nil {
		return Assertion{}, err
	}
	certificate, err := trustedSigningCertificate(detached, cfg, request)
	if err != nil {
		return Assertion{}, err
	}

	// goxmldsig is handed exactly one certificate: the one already decided to
	// be trusted. Its store is an exact-match set, so this makes the
	// signature check answer "was it this key" and nothing broader.
	validation := &dsig.ValidationContext{
		CertificateStore: &dsig.MemoryX509CertificateStore{Roots: []*x509.Certificate{certificate}},
		IdAttribute:      "ID",
		Clock:            dsig.NewFakeClockAt(cfg.now),
	}
	validated, err := validation.Validate(detached)
	if err != nil {
		return Assertion{}, errors.New("SAML assertion signature is invalid")
	}

	// From here on nothing reads the parsed document again. Every claim comes
	// out of the element the signature check returned, which is the element
	// the digest actually covered. Signature wrapping is the practice of
	// making those two elements different.
	if cfg.checks.validatedReadback {
		if validated.Tag != "Assertion" || validated.NamespaceURI() != NamespaceAssertion {
			return Assertion{}, errors.New("verified SAML element is not an assertion")
		}
		if validated.SelectAttrValue("ID", "") != assertionID {
			return Assertion{}, errors.New("verified SAML assertion ID does not match the signed reference")
		}
	} else {
		validated = assertionEl
	}
	identity, err := extractIdentity(validated, assertionID, cfg, request)
	if err != nil {
		return Assertion{}, err
	}
	identity.SigningCertificate = certificate
	return identity, nil
}

// locateAssertion enforces the document's shape before any signature work.
func locateAssertion(document *etree.Document, cfg resolved, request Request) (*etree.Element, error) {
	root := document.Root()
	rootNS := root.NamespaceURI()
	isResponse := root.Tag == "Response" && rootNS == NamespaceProtocol
	isAssertion := root.Tag == "Assertion" && rootNS == NamespaceAssertion
	if !isResponse && !isAssertion {
		return nil, errors.New("SAML document root must be a samlp:Response or a saml:Assertion")
	}
	// An encrypted assertion is refused loudly rather than ignored. Silently
	// skipping one and verifying a plaintext assertion beside it would let an
	// attacker choose which assertion is read.
	if len(descendantsNS(root, NamespaceAssertion, "EncryptedAssertion")) != 0 {
		return nil, errors.New("encrypted SAML assertions are not supported")
	}
	assertions := descendantsNS(root, NamespaceAssertion, "Assertion")
	if cfg.checks.singleAssertion && len(assertions) != 1 {
		return nil, errors.New("SAML document must carry exactly one assertion")
	}
	if len(assertions) == 0 {
		return nil, errors.New("SAML document carries no assertion")
	}
	assertion := assertions[0]

	if isResponse {
		if assertion.Parent() != root {
			return nil, errors.New("SAML assertion must be a direct child of the response")
		}
		if cfg.checks.responseStatus {
			status, err := oneChildNS(root, NamespaceProtocol, "Status", "SAML response")
			if err != nil {
				return nil, err
			}
			code, err := oneChildNS(status, NamespaceProtocol, "StatusCode", "SAML response status")
			if err != nil {
				return nil, err
			}
			if code.SelectAttrValue("Value", "") != statusSuccess {
				return nil, errors.New("SAML response status is not Success")
			}
		}
		if destination := root.SelectAttrValue("Destination", ""); destination != "" && destination != cfg.ACSURL {
			return nil, errors.New("SAML response Destination does not match the configured assertion consumer service URL")
		}
		if inResponseTo := root.SelectAttrValue("InResponseTo", ""); cfg.checks.inResponseTo && !matchesRequestID(inResponseTo, request.ExpectedInResponseTo) {
			return nil, errors.New("SAML response InResponseTo does not match the request derived from the binding challenge")
		}
		if issuer, present, err := optionalChildNS(root, NamespaceAssertion, "Issuer", "SAML response"); err != nil {
			return nil, err
		} else if present {
			responseIssuer, err := elementText(issuer, "SAML response issuer")
			if err != nil {
				return nil, err
			}
			assertionIssuerEl, err := oneChildNS(assertion, NamespaceAssertion, "Issuer", "SAML assertion")
			if err != nil {
				return nil, err
			}
			assertionIssuer, err := elementText(assertionIssuerEl, "SAML assertion issuer")
			if err != nil {
				return nil, err
			}
			if responseIssuer != assertionIssuer {
				return nil, errors.New("SAML response issuer does not match the assertion issuer")
			}
		}
	}

	// Signature placement is the anti-wrapping and anti-Duo-bypass rule, and
	// it is checked on the parsed document rather than inferred later.
	if cfg.checks.assertionSigned {
		inside := descendantsNS(assertion, NamespaceSignature, "Signature")
		if len(inside) != 1 {
			return nil, errors.New("SAML assertion must carry exactly one signature")
		}
		if inside[0].Parent() != assertion {
			return nil, errors.New("the SAML assertion signature must be a direct child of the assertion")
		}
		// Signatures elsewhere are permitted only directly on the response,
		// where an identity provider legitimately signs the envelope. This
		// package never validates that one; it validates the assertion's. An
		// assertion whose only signature is on the envelope is refused above,
		// which is the defect Duo published: a signed response wrapping an
		// unsigned assertion must not authenticate anybody.
		for _, signature := range descendantsNS(root, NamespaceSignature, "Signature") {
			if signature == inside[0] {
				continue
			}
			if !isResponse || signature.Parent() != root {
				return nil, errors.New("SAML document carries a signature outside the assertion and the response envelope")
			}
		}
	}
	return assertion, nil
}

// preflightSignature enforces this package's algorithm and transform
// allowlists before goxmldsig is allowed to accept its own broader ones.
func preflightSignature(assertion *etree.Element, assertionID string, cfg resolved) error {
	signature, err := oneChildNS(assertion, NamespaceSignature, "Signature", "SAML assertion")
	if err != nil {
		return err
	}
	signedInfo, err := oneChildNS(signature, NamespaceSignature, "SignedInfo", "SAML signature")
	if err != nil {
		return err
	}
	if _, err = oneChildNS(signature, NamespaceSignature, "SignatureValue", "SAML signature"); err != nil {
		return err
	}
	if cfg.checks.algorithms {
		method, err := oneChildNS(signedInfo, NamespaceSignature, "CanonicalizationMethod", "SAML signature")
		if err != nil {
			return err
		}
		// Only exclusive canonicalization without comments. The WithComments
		// variants digest comments the reader must not see, and inclusive
		// c14n drags in ancestor namespace declarations, which is the lever
		// several wrapping techniques pull on.
		if method.SelectAttrValue("Algorithm", "") != transformExcC14N {
			return errors.New("SAML signature must use exclusive canonicalization without comments")
		}
		signatureMethod, err := oneChildNS(signedInfo, NamespaceSignature, "SignatureMethod", "SAML signature")
		if err != nil {
			return err
		}
		if _, ok := signatureMethods[signatureMethod.SelectAttrValue("Algorithm", "")]; !ok {
			return errors.New("SAML signature algorithm is not accepted")
		}
	}
	references := childrenNS(signedInfo, NamespaceSignature, "Reference")
	if cfg.checks.signatureShape && len(references) != 1 {
		return errors.New("SAML signature must carry exactly one reference")
	}
	if len(references) == 0 {
		return errors.New("SAML signature carries no reference")
	}
	reference := references[0]
	if cfg.checks.signatureShape {
		// An empty URI means "the whole document" and goxmldsig accepts it.
		// Requiring the exact assertion ID means the digest that was checked
		// is the digest of the element that is read.
		if reference.SelectAttrValue("URI", "") != "#"+assertionID {
			return errors.New("SAML signature reference does not name the assertion")
		}
	}
	if cfg.checks.algorithms {
		digest, err := oneChildNS(reference, NamespaceSignature, "DigestMethod", "SAML signature reference")
		if err != nil {
			return err
		}
		if _, ok := digestMethods[digest.SelectAttrValue("Algorithm", "")]; !ok {
			return errors.New("SAML signature digest algorithm is not accepted")
		}
	}
	if cfg.checks.transforms {
		transforms, err := oneChildNS(reference, NamespaceSignature, "Transforms", "SAML signature reference")
		if err != nil {
			return err
		}
		list := childrenNS(transforms, NamespaceSignature, "Transform")
		algorithms := make([]string, 0, len(list))
		for _, transform := range list {
			algorithms = append(algorithms, transform.SelectAttrValue("Algorithm", ""))
		}
		// Exactly the enveloped-signature transform followed by exclusive
		// canonicalization. Any other chain -- notably an XPath or XSLT
		// transform -- lets the signer choose what the digest covers, which
		// is the same as the digest covering nothing in particular.
		if len(algorithms) != 2 || algorithms[0] != transformEnvelope || algorithms[1] != transformExcC14N {
			return errors.New("SAML signature transforms must be enveloped-signature then exclusive canonicalization")
		}
	}
	return nil
}

// trustedSigningCertificate resolves the certificate that may verify this
// assertion, using only anchors from owner-signed state.
func trustedSigningCertificate(assertion *etree.Element, cfg resolved, _ Request) (*x509.Certificate, error) {
	issuerEl, err := oneChildNS(assertion, NamespaceAssertion, "Issuer", "SAML assertion")
	if err != nil {
		return nil, err
	}
	issuer, err := elementText(issuerEl, "SAML assertion issuer")
	if err != nil {
		return nil, err
	}
	entry, allowed := protocol.IdentitySAMLIssuer(protocol.IdentityAuthorityV1{SAMLIssuers: cfg.Issuers}, issuer)
	if cfg.checks.issuerAllowlist && !allowed {
		return nil, errors.New("SAML assertion issuer is not signed-allowlisted")
	}
	if !allowed {
		if len(cfg.Issuers) == 0 {
			return nil, errors.New("SAML assertion issuer is not signed-allowlisted")
		}
		entry = cfg.Issuers[0]
	}
	anchors := x509.NewCertPool()
	anchorSet := make([][]byte, 0, len(entry.TrustAnchors))
	for _, encoded := range entry.TrustAnchors {
		der, decodeErr := base64.StdEncoding.DecodeString(encoded)
		if decodeErr != nil {
			return nil, errors.New("signed SAML trust anchor is not decodable")
		}
		anchor, parseErr := x509.ParseCertificate(der)
		if parseErr != nil {
			return nil, errors.New("signed SAML trust anchor is not a certificate")
		}
		anchors.AddCert(anchor)
		anchorSet = append(anchorSet, anchor.Raw)
	}

	presented, err := signingCertificates(assertion)
	if err != nil {
		return nil, err
	}
	if len(presented) == 0 {
		// No KeyInfo. The only certificates that may then sign are the pinned
		// anchors themselves, which is leaf pinning and not a fallback to
		// trusting the document.
		for _, der := range anchorSet {
			anchor, _ := x509.ParseCertificate(der)
			if anchor != nil && !cfg.now.Before(anchor.NotBefore) && !cfg.now.After(anchor.NotAfter) {
				return anchor, nil
			}
		}
		return nil, errors.New("SAML assertion carries no signing certificate and no pinned anchor is currently valid")
	}
	leaf := presented[0]
	if cfg.now.Before(leaf.NotBefore) || cfg.now.After(leaf.NotAfter) {
		return nil, errors.New("SAML signing certificate is not valid at this time")
	}
	if !cfg.checks.trustAnchor {
		return leaf, nil
	}
	// Leaf pinning first: the common enterprise deployment pins the IdP's
	// self-signed signing certificate, which no chain builder will accept as
	// a chain because it is not a CA.
	for _, der := range anchorSet {
		if subtle.ConstantTimeCompare(der, leaf.Raw) == 1 {
			return leaf, nil
		}
	}
	// Otherwise a chain must resolve to a pinned anchor. Certificates the
	// assertion supplied are candidate intermediates only; they are never
	// roots. Trusting the assertion's own certificate because it looks like a
	// certificate is the footgun this whole function exists to refuse.
	intermediates := x509.NewCertPool()
	for _, candidate := range presented[1:] {
		intermediates.AddCert(candidate)
	}
	if _, err = leaf.Verify(x509.VerifyOptions{Roots: anchors, Intermediates: intermediates, CurrentTime: cfg.now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err != nil {
		return nil, errors.New("SAML signing certificate does not chain to a signed trust anchor")
	}
	return leaf, nil
}

// signingCertificates reads KeyInfo/X509Data/X509Certificate in order.
func signingCertificates(assertion *etree.Element) ([]*x509.Certificate, error) {
	signature, err := oneChildNS(assertion, NamespaceSignature, "Signature", "SAML assertion")
	if err != nil {
		return nil, err
	}
	keyInfo, present, err := optionalChildNS(signature, NamespaceSignature, "KeyInfo", "SAML signature")
	if err != nil || !present {
		return nil, err
	}
	data, present, err := optionalChildNS(keyInfo, NamespaceSignature, "X509Data", "SAML KeyInfo")
	if err != nil || !present {
		return nil, err
	}
	encoded := childrenNS(data, NamespaceSignature, "X509Certificate")
	if len(encoded) == 0 {
		return nil, nil
	}
	if len(encoded) > protocol.MaxSAMLTrustAnchors {
		return nil, errors.New("SAML signature presents too many certificates")
	}
	out := make([]*x509.Certificate, 0, len(encoded))
	for _, element := range encoded {
		text, textErr := elementText(element, "SAML signing certificate")
		if textErr != nil {
			return nil, textErr
		}
		der, decodeErr := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(text), ""))
		if decodeErr != nil || len(der) == 0 || len(der) > protocol.MaxSAMLTrustAnchorBytes {
			return nil, errors.New("SAML signing certificate is not bounded base64 DER")
		}
		certificate, parseErr := x509.ParseCertificate(der)
		if parseErr != nil {
			return nil, errors.New("SAML signing certificate is not a parseable X.509 certificate")
		}
		out = append(out, certificate)
	}
	return out, nil
}
