package identitydaemon

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/beevik/etree"
	"github.com/chebizarro/nostrig/internal/identitydaemon/saml"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const (
	// SAMLRequestIDFramingV1 is the frozen domain separator of a derived SAML
	// request ID. It exists so that a digest computed here can never collide
	// with one computed for any other purpose over the same bytes.
	SAMLRequestIDFramingV1 = "manifest.identity-saml-request.v1"

	// MaxSAMLAssertionBytes bounds an assertion accepted at the endpoint,
	// matching the package's own document ceiling.
	MaxSAMLAssertionBytes = saml.MaxDocumentBytes

	// SAMLACSPath is the assertion consumer service path this daemon serves,
	// below its public base URL.
	//
	// It is a constant rather than two string literals because the value is
	// load-bearing twice: it is the route the handler mounts, and it is the
	// Recipient every assertion must name. If configuration could set an ACS
	// URL this daemon does not actually serve, the Recipient check would be
	// satisfied by a URL no assertion could ever be delivered to -- a check
	// that passes for the wrong reason is not a check.
	SAMLACSPath = "/saml/acs"

	// SAMLStartPath begins a SAML flow from a signed binding challenge.
	SAMLStartPath = "/v1/identity/bind/saml/start"
)

// DeriveSAMLRequestID derives the AuthnRequest ID from the flow state.
//
// This is the derived-state pattern qdnq established, applied to the value
// SAML calls InResponseTo. The alternative -- storing a second independently
// minted request ID beside the state -- would add a column whose only job is
// to agree with the state, and a second thing that can disagree with it.
// Every property the request ID needs, it inherits: it is unguessable because
// the state is, it is single-use because the flow row is, and it is bound to
// this flow because it is a function of this flow's state and nothing else.
//
// The leading underscore is required: a SAML ID is an xsd:ID, which is an
// NCName, which may not begin with a digit.
func DeriveSAMLRequestID(state string) (string, error) {
	if !opaque(state, 512) {
		return "", errors.New("SAML flow state is invalid")
	}
	// Length-prefixed framing, for the reason the derived install state and
	// the subject hash use it: no two different component tuples may
	// concatenate into one preimage.
	var builder strings.Builder
	builder.WriteString(SAMLRequestIDFramingV1)
	builder.WriteByte('\n')
	fmt.Fprintf(&builder, "state=%d:%s\n", len(state), state)
	digest := sha256.Sum256([]byte(builder.String()))
	return "_" + hex.EncodeToString(digest[:]), nil
}

// SAMLRedirect is the browser hand-off for one SP-initiated flow.
type SAMLRedirect struct {
	// URL is the identity provider's SSO endpoint carrying the AuthnRequest.
	URL string `json:"url"`
	// State is the flow correlation value round-tripped as RelayState.
	State string `json:"state"`
	// RequestID is the derived AuthnRequest ID the assertion must answer.
	RequestID string `json:"request_id"`
}

// BuildSAMLRedirect renders an unsigned AuthnRequest into an HTTP-Redirect
// binding URL.
//
// The request is deliberately unsigned. An unsigned AuthnRequest is the
// default in every identity provider this bridge targets, and signing it would
// add a second private key and a second XML signing surface to a message whose
// only security-relevant field -- the request ID -- is already verified on the
// way back, by comparing the assertion's InResponseTo against a value derived
// from state the daemon holds. A forged AuthnRequest buys an attacker nothing:
// the assertion it produces answers a request ID that no flow row derives.
func BuildSAMLRedirect(issuer protocol.IdentitySAMLIssuerV1, entityID, acsURL, state string, at time.Time) (SAMLRedirect, error) {
	requestID, err := DeriveSAMLRequestID(state)
	if err != nil {
		return SAMLRedirect{}, err
	}
	if requireSameOrigin(issuer.SSOURL, issuer.SSOURL) != nil {
		return SAMLRedirect{}, errors.New("signed SAML SSO URL is not a canonical HTTPS origin")
	}
	if requireSameOrigin(entityID, entityID) != nil || requireSameOrigin(acsURL, acsURL) != nil {
		return SAMLRedirect{}, errors.New("SAML entity ID and ACS URL must be canonical HTTPS")
	}
	request := etree.NewElement("samlp:AuthnRequest")
	request.CreateAttr("xmlns:samlp", saml.NamespaceProtocol)
	request.CreateAttr("ID", requestID)
	request.CreateAttr("Version", "2.0")
	request.CreateAttr("IssueInstant", at.UTC().Format("2006-01-02T15:04:05Z"))
	request.CreateAttr("Destination", issuer.SSOURL)
	request.CreateAttr("AssertionConsumerServiceURL", acsURL)
	request.CreateAttr("ProtocolBinding", "urn:oasis:names:tc:SAML:2.0:bindings:HTTP-POST")
	element := request.CreateElement("saml:Issuer")
	element.CreateAttr("xmlns:saml", saml.NamespaceAssertion)
	element.SetText(entityID)

	document := etree.NewDocument()
	document.SetRoot(request)
	raw, err := document.WriteToBytes()
	if err != nil {
		return SAMLRedirect{}, errors.New("SAML request could not be serialized")
	}
	// The HTTP-Redirect binding carries a raw DEFLATE stream, not zlib.
	var deflated bytes.Buffer
	writer, err := flate.NewWriter(&deflated, flate.BestCompression)
	if err != nil {
		return SAMLRedirect{}, errors.New("SAML request could not be compressed")
	}
	if _, err = writer.Write(raw); err != nil {
		return SAMLRedirect{}, errors.New("SAML request could not be compressed")
	}
	if err = writer.Close(); err != nil {
		return SAMLRedirect{}, errors.New("SAML request could not be compressed")
	}
	target, err := url.Parse(issuer.SSOURL)
	if err != nil {
		return SAMLRedirect{}, errors.New("signed SAML SSO URL is invalid")
	}
	query := target.Query()
	query.Set("SAMLRequest", base64.StdEncoding.EncodeToString(deflated.Bytes()))
	query.Set("RelayState", state)
	target.RawQuery = query.Encode()
	return SAMLRedirect{URL: target.String(), State: state, RequestID: requestID}, nil
}

// DecodeSAMLAssertionPayload accepts the base64 form an ACS POST carries.
//
// Bounds are applied to the encoded form and again to the decoded form, so
// that a small encoded body cannot become a large decoded one.
func DecodeSAMLAssertionPayload(encoded string) ([]byte, error) {
	trimmed := strings.TrimSpace(encoded)
	if trimmed == "" || len(trimmed) > 2*MaxSAMLAssertionBytes {
		return nil, errors.New("SAML assertion payload is missing or too large")
	}
	// An ACS POST is base64; a document handed to the diagnostic CLI is not.
	if strings.HasPrefix(trimmed, "<") {
		if len(trimmed) > MaxSAMLAssertionBytes {
			return nil, errors.New("SAML assertion payload is too large")
		}
		return []byte(trimmed), nil
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(trimmed), ""))
	if err != nil || len(decoded) == 0 || len(decoded) > MaxSAMLAssertionBytes {
		return nil, errors.New("SAML assertion payload is not bounded base64")
	}
	return decoded, nil
}
