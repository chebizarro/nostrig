// Package samlfixture mints SAML assertions for hermetic tests.
//
// The transport a SAML service provider consumes is XML, not a live service,
// so the useful test double is an assertion generator rather than a running
// identity provider. This package is that generator: it holds a signing key
// and produces documents byte-shaped like the ones a real IdP produces.
//
// It exists as an ordinary package rather than a _test.go helper because the
// unit tests in internal/identitydaemon and the identity acceptance journey
// both need to mint the same documents, and two generators would eventually
// disagree about what a valid assertion looks like.
package samlfixture

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"math/big"
	"time"

	"github.com/beevik/etree"
	"github.com/chebizarro/nostrig/internal/identitydaemon/saml"
	"github.com/chebizarro/nostrig/internal/protocol"
	dsig "github.com/russellhaering/goxmldsig"
)

// IdP is a canned identity provider with one self-signed signing certificate.
type IdP struct {
	EntityID string
	SSOURL   string
	key      *rsa.PrivateKey
	der      []byte
}

// NewIdP generates a signing key and self-signed certificate.
func NewIdP(entityID, ssoURL string, at time.Time) (*IdP, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 96))
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: entityID},
		NotBefore:             at.Add(-24 * time.Hour),
		NotAfter:              at.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return &IdP{EntityID: entityID, SSOURL: ssoURL, key: key, der: der}, nil
}

// Issuer returns the signed-state allowlist entry that trusts this provider,
// pinning its signing certificate as the trust anchor.
func (p *IdP) Issuer() protocol.IdentitySAMLIssuerV1 {
	return protocol.IdentitySAMLIssuerV1{EntityID: p.EntityID, TrustAnchors: []string{base64.StdEncoding.EncodeToString(p.der)}, SSOURL: p.SSOURL}
}

// Options describes one assertion.
type Options struct {
	// Subject is the NameID value.
	Subject string
	// Audience is the service provider entity ID.
	Audience string
	// Recipient is the assertion consumer service URL.
	Recipient string
	// InResponseTo is the request ID the assertion answers.
	InResponseTo string
	// AssertionID defaults to a fresh random xsd:ID.
	AssertionID string
	// Now anchors the validity window.
	Now time.Time
	// Lifetime defaults to five minutes.
	Lifetime time.Duration
	// Issuer overrides the asserted issuer, for negative tests.
	Issuer string
}

// Mint renders and signs one Response-wrapped assertion.
func (p *IdP) Mint(options Options) ([]byte, error) {
	if options.Subject == "" || options.Audience == "" || options.Recipient == "" {
		return nil, errors.New("samlfixture requires a subject, audience, and recipient")
	}
	now := options.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	lifetime := options.Lifetime
	if lifetime <= 0 {
		lifetime = 5 * time.Minute
	}
	assertionID := options.AssertionID
	if assertionID == "" {
		buf := make([]byte, 16)
		if _, err := rand.Read(buf); err != nil {
			return nil, err
		}
		assertionID = "_" + base64.RawURLEncoding.EncodeToString(buf)
	}
	issuerValue := options.Issuer
	if issuerValue == "" {
		issuerValue = p.EntityID
	}
	stamp := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05Z") }

	assertion := etree.NewElement("saml:Assertion")
	assertion.CreateAttr("xmlns:saml", saml.NamespaceAssertion)
	assertion.CreateAttr("ID", assertionID)
	assertion.CreateAttr("Version", "2.0")
	assertion.CreateAttr("IssueInstant", stamp(now))
	assertion.CreateElement("saml:Issuer").SetText(issuerValue)

	subject := assertion.CreateElement("saml:Subject")
	nameID := subject.CreateElement("saml:NameID")
	nameID.CreateAttr("Format", saml.FormatPersistent)
	nameID.SetText(options.Subject)
	confirmation := subject.CreateElement("saml:SubjectConfirmation")
	confirmation.CreateAttr("Method", "urn:oasis:names:tc:SAML:2.0:cm:bearer")
	data := confirmation.CreateElement("saml:SubjectConfirmationData")
	data.CreateAttr("Recipient", options.Recipient)
	if options.InResponseTo != "" {
		data.CreateAttr("InResponseTo", options.InResponseTo)
	}
	data.CreateAttr("NotOnOrAfter", stamp(now.Add(lifetime)))

	conditions := assertion.CreateElement("saml:Conditions")
	conditions.CreateAttr("NotBefore", stamp(now.Add(-time.Minute)))
	conditions.CreateAttr("NotOnOrAfter", stamp(now.Add(lifetime)))
	conditions.CreateElement("saml:AudienceRestriction").CreateElement("saml:Audience").SetText(options.Audience)

	statement := assertion.CreateElement("saml:AuthnStatement")
	statement.CreateAttr("AuthnInstant", stamp(now))
	statement.CreateAttr("SessionIndex", assertionID)

	context, err := dsig.NewSigningContext(p.key, [][]byte{p.der})
	if err != nil {
		return nil, err
	}
	context.Canonicalizer = dsig.MakeC14N10ExclusiveCanonicalizerWithPrefixList("")
	if err = context.SetSignatureMethod(dsig.RSASHA256SignatureMethod); err != nil {
		return nil, err
	}
	signed, err := context.SignEnveloped(assertion)
	if err != nil {
		return nil, err
	}

	response := etree.NewElement("samlp:Response")
	response.CreateAttr("xmlns:samlp", saml.NamespaceProtocol)
	response.CreateAttr("ID", "_response"+assertionID)
	response.CreateAttr("Version", "2.0")
	response.CreateAttr("IssueInstant", stamp(now))
	response.CreateAttr("Destination", options.Recipient)
	if options.InResponseTo != "" {
		response.CreateAttr("InResponseTo", options.InResponseTo)
	}
	responseIssuer := response.CreateElement("saml:Issuer")
	responseIssuer.CreateAttr("xmlns:saml", saml.NamespaceAssertion)
	responseIssuer.SetText(issuerValue)
	response.CreateElement("samlp:Status").CreateElement("samlp:StatusCode").CreateAttr("Value", "urn:oasis:names:tc:SAML:2.0:status:Success")
	response.AddChild(signed)

	document := etree.NewDocument()
	document.SetRoot(response)
	return document.WriteToBytes()
}

// MintBase64 renders an assertion in the form an ACS POST carries.
func (p *IdP) MintBase64(options Options) (string, error) {
	raw, err := p.Mint(options)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}
