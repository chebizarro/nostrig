package saml

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/beevik/etree"
	"github.com/chebizarro/nostrig/internal/protocol"
	dsig "github.com/russellhaering/goxmldsig"
)

// The transport under test is XML, not a live service, so the "identity
// provider" here is a canned assertion generator: it mints the same documents
// a real IdP mints, plus the malformed ones a real IdP never would.

const (
	testIssuer      = "https://idp.example.com/saml"
	testOtherIssuer = "https://other-idp.example.com/saml"
	testEntityID    = "https://coordinator.example.com/sp"
	testACSURL      = "https://coordinator.example.com/saml/acs"
	testSSOURL      = "https://idp.example.com/saml/sso"
	testSubject     = "user@example.com"
	testRequestID   = "_e3b0c44298fc1c149afbf4c8996fb924"
)

func testNow() time.Time { return time.Date(2026, 9, 7, 12, 0, 0, 0, time.UTC) }

type keyPair struct {
	key  *rsa.PrivateKey
	cert *x509.Certificate
	der  []byte
}

func (k keyPair) base64() string { return base64.StdEncoding.EncodeToString(k.der) }

type identityProvider struct {
	root, intermediate, leaf, selfSigned, rogue keyPair
}

var (
	idpOnce     sync.Once
	sharedIdP   *identityProvider
	idpBuildErr error
)

// testIdP builds the certificate material once: RSA generation dominates the
// runtime of this package's tests and none of them mutate it.
func testIdP(t *testing.T) *identityProvider {
	t.Helper()
	idpOnce.Do(func() { sharedIdP, idpBuildErr = buildIdP() })
	if idpBuildErr != nil {
		t.Fatalf("build test identity provider: %v", idpBuildErr)
	}
	return sharedIdP
}

func buildIdP() (*identityProvider, error) {
	notBefore := testNow().Add(-24 * time.Hour)
	notAfter := testNow().Add(24 * time.Hour)
	issue := func(subject string, isCA bool, parent *keyPair) (keyPair, error) {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return keyPair{}, err
		}
		serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 96))
		if err != nil {
			return keyPair{}, err
		}
		template := &x509.Certificate{
			SerialNumber:          serial,
			Subject:               pkix.Name{CommonName: subject},
			NotBefore:             notBefore,
			NotAfter:              notAfter,
			KeyUsage:              x509.KeyUsageDigitalSignature,
			BasicConstraintsValid: true,
			IsCA:                  isCA,
		}
		if isCA {
			template.KeyUsage |= x509.KeyUsageCertSign
		}
		signerCert, signerKey := template, crypto.Signer(key)
		if parent != nil {
			signerCert, signerKey = parent.cert, parent.key
		}
		der, err := x509.CreateCertificate(rand.Reader, template, signerCert, &key.PublicKey, signerKey)
		if err != nil {
			return keyPair{}, err
		}
		parsed, err := x509.ParseCertificate(der)
		if err != nil {
			return keyPair{}, err
		}
		return keyPair{key: key, cert: parsed, der: der}, nil
	}
	var out identityProvider
	var err error
	if out.root, err = issue("Test SAML Root", true, nil); err != nil {
		return nil, err
	}
	if out.intermediate, err = issue("Test SAML Intermediate", true, &out.root); err != nil {
		return nil, err
	}
	if out.leaf, err = issue("Test SAML Signing", false, &out.intermediate); err != nil {
		return nil, err
	}
	if out.selfSigned, err = issue("Test SAML Self Signed", false, nil); err != nil {
		return nil, err
	}
	if out.rogue, err = issue("Rogue Signing", false, nil); err != nil {
		return nil, err
	}
	return &out, nil
}

// pinnedLeaf allowlists the self-signed signing certificate directly, which is
// the common enterprise deployment.
func (p *identityProvider) pinnedLeaf() []protocol.IdentitySAMLIssuerV1 {
	return []protocol.IdentitySAMLIssuerV1{{EntityID: testIssuer, TrustAnchors: []string{p.selfSigned.base64()}, SSOURL: testSSOURL}}
}

// pinnedRoot allowlists the CA, exercising chain building and rollover.
func (p *identityProvider) pinnedRoot() []protocol.IdentitySAMLIssuerV1 {
	return []protocol.IdentitySAMLIssuerV1{{EntityID: testIssuer, TrustAnchors: []string{p.root.base64()}, SSOURL: testSSOURL}}
}

type signMode int

const (
	signAssertion signMode = iota
	signNothing
	signResponseOnly
	signBoth
)

type assertionOptions struct {
	ID                    string
	Issuer                string
	Subject               string
	NameIDFormat          string
	Audience              string
	Audiences             []string
	ExtraAudienceRestrict []string
	Recipient             string
	InResponseTo          string
	IssueInstant          time.Time
	NotBefore             time.Time
	NotOnOrAfter          time.Time
	ConfirmationExpiry    time.Time
	ConfirmationMethod    string
	WrapInResponse        bool
	ResponseStatus        string
	ResponseDestination   string
	ResponseInResponseTo  string
	Sign                  signMode
	Signer                *keyPair
	Chain                 []keyPair
	SignatureMethod       string
	Hash                  crypto.Hash
	OmitConditions        bool
	OmitAudience          bool
	OmitKeyInfo           bool
	SubjectComment        string
	DuplicateAttr         bool
	Doctype               string
	Depth                 int
	SecondAssertion       bool
	Padding               int
	Prefix                string
}

func defaultOptions() assertionOptions {
	return assertionOptions{
		ID: "_assertion0000000000000000000001", Issuer: testIssuer, Subject: testSubject,
		NameIDFormat: FormatEmail, Audience: testEntityID, Recipient: testACSURL,
		InResponseTo: testRequestID, IssueInstant: testNow(),
		NotBefore: testNow().Add(-2 * time.Minute), NotOnOrAfter: testNow().Add(5 * time.Minute),
		ConfirmationExpiry: testNow().Add(5 * time.Minute), ConfirmationMethod: confirmationBeare,
		WrapInResponse: true, ResponseStatus: statusSuccess, ResponseDestination: testACSURL,
		ResponseInResponseTo: testRequestID, Sign: signAssertion, SignatureMethod: dsig.RSASHA256SignatureMethod,
		Hash: crypto.SHA256, Prefix: "saml",
	}
}

func instant(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05Z") }

// buildAssertion mints one document per the options, signing whatever the
// options say to sign.
func buildAssertion(t *testing.T, provider *identityProvider, options assertionOptions) []byte {
	t.Helper()
	assertion := etree.NewElement(options.Prefix + ":Assertion")
	assertion.CreateAttr("xmlns:"+options.Prefix, NamespaceAssertion)
	assertion.CreateAttr("ID", options.ID)
	assertion.CreateAttr("Version", "2.0")
	assertion.CreateAttr("IssueInstant", instant(options.IssueInstant))
	if options.DuplicateAttr {
		assertion.Child = append(assertion.Child, nil)
		assertion.Child = assertion.Child[:len(assertion.Child)-1]
		assertion.Attr = append(assertion.Attr, etree.Attr{Key: "Version", Value: "2.0"})
	}
	issuer := assertion.CreateElement(options.Prefix + ":Issuer")
	issuer.SetText(options.Issuer)

	subject := assertion.CreateElement(options.Prefix + ":Subject")
	nameID := subject.CreateElement(options.Prefix + ":NameID")
	if options.NameIDFormat != "" {
		nameID.CreateAttr("Format", options.NameIDFormat)
	}
	if options.SubjectComment != "" {
		nameID.CreateCharData(options.Subject)
		nameID.CreateComment("x")
		nameID.CreateCharData(options.SubjectComment)
	} else {
		nameID.SetText(options.Subject)
	}
	confirmation := subject.CreateElement(options.Prefix + ":SubjectConfirmation")
	confirmation.CreateAttr("Method", options.ConfirmationMethod)
	data := confirmation.CreateElement(options.Prefix + ":SubjectConfirmationData")
	if options.Recipient != "" {
		data.CreateAttr("Recipient", options.Recipient)
	}
	if options.InResponseTo != "" {
		data.CreateAttr("InResponseTo", options.InResponseTo)
	}
	data.CreateAttr("NotOnOrAfter", instant(options.ConfirmationExpiry))

	if !options.OmitConditions {
		conditions := assertion.CreateElement(options.Prefix + ":Conditions")
		conditions.CreateAttr("NotBefore", instant(options.NotBefore))
		conditions.CreateAttr("NotOnOrAfter", instant(options.NotOnOrAfter))
		if !options.OmitAudience {
			restriction := conditions.CreateElement(options.Prefix + ":AudienceRestriction")
			values := options.Audiences
			if len(values) == 0 {
				values = []string{options.Audience}
			}
			for _, value := range values {
				restriction.CreateElement(options.Prefix + ":Audience").SetText(value)
			}
			for _, value := range options.ExtraAudienceRestrict {
				extra := conditions.CreateElement(options.Prefix + ":AudienceRestriction")
				extra.CreateElement(options.Prefix + ":Audience").SetText(value)
			}
		}
	}
	statement := assertion.CreateElement(options.Prefix + ":AuthnStatement")
	statement.CreateAttr("AuthnInstant", instant(options.IssueInstant))
	statement.CreateAttr("SessionIndex", "session-1")

	if options.Padding > 0 {
		statement := assertion.CreateElement(options.Prefix + ":AttributeStatement")
		attribute := statement.CreateElement(options.Prefix + ":Attribute")
		attribute.CreateAttr("Name", "padding")
		attribute.CreateElement(options.Prefix + ":AttributeValue").SetText(strings.Repeat("p", options.Padding))
	}
	if options.Depth > 0 {
		nest := assertion.CreateElement(options.Prefix + ":AttributeStatement")
		for i := 0; i < options.Depth; i++ {
			nest = nest.CreateElement(options.Prefix + ":Attribute")
		}
	}

	signWith := provider.selfSigned
	if options.Signer != nil {
		signWith = *options.Signer
	}
	chain := [][]byte{signWith.der}
	for _, extra := range options.Chain {
		chain = append(chain, extra.der)
	}
	sign := func(element *etree.Element) *etree.Element {
		t.Helper()
		context, err := dsig.NewSigningContext(signWith.key, chain)
		if err != nil {
			t.Fatalf("signing context: %v", err)
		}
		context.Canonicalizer = dsig.MakeC14N10ExclusiveCanonicalizerWithPrefixList("")
		context.Hash = options.Hash
		if err = context.SetSignatureMethod(options.SignatureMethod); err != nil {
			t.Fatalf("signature method: %v", err)
		}
		if options.OmitKeyInfo {
			constructed, err := context.ConstructSignature(element, true)
			if err != nil {
				t.Fatalf("construct signature: %v", err)
			}
			for _, keyInfo := range constructed.FindElements("./KeyInfo") {
				constructed.RemoveChild(keyInfo)
			}
			for _, keyInfo := range constructed.FindElements("./ds:KeyInfo") {
				constructed.RemoveChild(keyInfo)
			}
			element.AddChild(constructed)
			return element
		}
		signed, err := context.SignEnveloped(element)
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		return signed
	}

	if options.Sign == signAssertion || options.Sign == signBoth {
		assertion = sign(assertion)
	}

	document := etree.NewDocument()
	if options.Doctype != "" {
		document.CreateDirective(options.Doctype)
	}
	if !options.WrapInResponse {
		document.SetRoot(assertion)
		return serialize(t, document)
	}
	response := etree.NewElement("samlp:Response")
	response.CreateAttr("xmlns:samlp", NamespaceProtocol)
	response.CreateAttr("ID", "_response000000000000000000000001")
	response.CreateAttr("Version", "2.0")
	response.CreateAttr("IssueInstant", instant(options.IssueInstant))
	if options.ResponseDestination != "" {
		response.CreateAttr("Destination", options.ResponseDestination)
	}
	if options.ResponseInResponseTo != "" {
		response.CreateAttr("InResponseTo", options.ResponseInResponseTo)
	}
	responseIssuer := response.CreateElement("saml:Issuer")
	responseIssuer.CreateAttr("xmlns:saml", NamespaceAssertion)
	responseIssuer.SetText(options.Issuer)
	status := response.CreateElement("samlp:Status")
	status.CreateElement("samlp:StatusCode").CreateAttr("Value", options.ResponseStatus)
	response.AddChild(assertion)
	if options.SecondAssertion {
		// Unsigned, so that the ONLY thing wrong with this document is that
		// it carries two assertions.
		clone := assertion.Copy()
		clone.CreateAttr("ID", "_assertion0000000000000000000002")
		stripSignatures(clone)
		response.AddChild(clone)
	}
	if options.Sign == signResponseOnly || options.Sign == signBoth {
		response = sign(response)
	}
	document.SetRoot(response)
	return serialize(t, document)
}

func serialize(t *testing.T, document *etree.Document) []byte {
	t.Helper()
	raw, err := document.WriteToBytes()
	if err != nil {
		t.Fatalf("serialize: %v", err)
	}
	return raw
}

// baseConfig is a fully-guarded verifier pinned to the self-signed leaf.
func baseConfig(provider *identityProvider) Config {
	return Config{EntityID: testEntityID, ACSURL: testACSURL, Issuers: provider.pinnedLeaf(), Now: testNow, Replay: NewMemoryReplayGuard(testNow)}
}

func baseRequest() Request { return Request{ExpectedInResponseTo: testRequestID} }

// stripSignatures removes every enveloped signature from a subtree.
//
// It rebuilds each child list rather than calling RemoveChild, because
// RemoveChild resolves the token's recorded index and a deep Copy does not
// rebuild those indices: removing by token from a copied tree silently removes
// the wrong child or nothing at all.
func stripSignatures(element *etree.Element) {
	kept := make([]etree.Token, 0, len(element.Child))
	for _, token := range element.Child {
		if child, ok := token.(*etree.Element); ok {
			if child.Tag == "Signature" && child.NamespaceURI() == NamespaceSignature {
				continue
			}
			stripSignatures(child)
		}
		kept = append(kept, token)
	}
	element.Child = kept
}
