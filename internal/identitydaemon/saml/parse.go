package saml

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/beevik/etree"
)

// XML namespaces this package recognises. Elements are matched by resolved
// namespace URI and local name, never by prefix: a prefix is attacker-chosen
// text, and matching on it is how "saml:Assertion" and "evil:Assertion"
// become the same element to a verifier.
const (
	NamespaceAssertion = "urn:oasis:names:tc:SAML:2.0:assertion"
	NamespaceProtocol  = "urn:oasis:names:tc:SAML:2.0:protocol"
	NamespaceSignature = "http://www.w3.org/2000/09/xmldsig#"
)

// Parser bounds. These are deliberately far below anything an identity
// provider emits: a bearer assertion is a small document, and every byte of
// headroom above what one needs is headroom for something else.
const (
	// MaxDocumentBytes bounds the encoded document.
	MaxDocumentBytes = 512 << 10
	// MaxDepth bounds element nesting. A SAML assertion is about eight levels
	// deep; sixty-four is generous and still forbids the unbounded recursion
	// that turns a parser into a stack exhaustion primitive.
	MaxDepth = 64
	// MaxElements bounds total element count, which is the bound that matters
	// if a future parser ever did expand entities.
	MaxElements = 10000
	// MaxAttributes bounds attributes on any one element.
	MaxAttributes = 64
)

// hardeningGuards enumerates the parser guards so tests can disable exactly
// one at a time and prove that the corresponding canned document is otherwise
// accepted. Production always uses allGuards.
type hardeningGuards struct {
	size           bool
	utf8           bool
	doctype        bool
	procInst       bool
	comments       bool
	depth          bool
	elementCount   bool
	duplicateAttrs bool
}

func allGuards() hardeningGuards {
	return hardeningGuards{size: true, utf8: true, doctype: true, procInst: true, comments: true, depth: true, elementCount: true, duplicateAttrs: true}
}

// parseHardened decodes raw into a document, refusing everything in the
// hardening contract. It is the only entry point that turns bytes into a tree.
func parseHardened(raw []byte, guards hardeningGuards) (*etree.Document, error) {
	if guards.size && (len(raw) == 0 || len(raw) > MaxDocumentBytes) {
		return nil, fmt.Errorf("SAML document must be between 1 and %d bytes", MaxDocumentBytes)
	}
	if guards.utf8 {
		// A byte-order mark or a non-UTF-8 encoding is refused here rather
		// than left to the decoder, because encoding confusion between the
		// bytes that were signed and the characters that are compared is its
		// own defect class.
		if !utf8.Valid(raw) || bytes.ContainsRune(raw, '\x00') {
			return nil, errors.New("SAML document must be valid UTF-8 without NUL")
		}
		for _, bom := range [][]byte{{0xEF, 0xBB, 0xBF}, {0xFE, 0xFF}, {0xFF, 0xFE}} {
			if bytes.HasPrefix(raw, bom) {
				return nil, errors.New("SAML document must not carry a byte-order mark")
			}
		}
	}
	if guards.doctype {
		// Scanned in the raw bytes, before any decoder sees them, so that a
		// DTD is refused with the reason "there is a DTD" rather than
		// whatever downstream error its contents happen to provoke. It also
		// refuses DTDs that WOULD have parsed, which a decoder-level check
		// by definition cannot. Deliberately conservative: a document that
		// merely contains this literal is refused, and correctly-escaped
		// content can never contain it.
		for _, marker := range []string{"<!DOCTYPE", "<!ENTITY", "<!ELEMENT", "<!ATTLIST", "<!NOTATION"} {
			if bytes.Contains(raw, []byte(marker)) {
				return nil, errors.New("SAML document must not contain a DTD or any XML directive")
			}
		}
	}
	document := etree.NewDocument()
	document.ReadSettings = etree.ReadSettings{
		// Permissive would accept unclosed tags and bare attribute values,
		// which means accepting two readings of one document.
		Permissive: false,
		// ValidateInput costs a second pass and buys well-formedness before
		// any of this is treated as a security assertion. That trade is
		// obviously correct here.
		ValidateInput: true,
		// Nil CharsetReader makes any declared non-UTF-8 encoding an error
		// rather than a silent transcode.
		CharsetReader: nil,
		// Nil Entity map means no custom entity is resolvable. Go's decoder
		// already ignores internal ENTITY declarations; this makes the
		// intent explicit and survives a future decoder that does not.
		Entity: nil,
		// Duplicates are preserved so that they can be REFUSED below. Left at
		// the default they would be silently collapsed, and a document whose
		// attributes differ before and after canonicalization is precisely
		// what must not be admitted.
		PreserveDuplicateAttrs: true,
		PreserveCData:          true,
	}
	if err := document.ReadFromBytes(raw); err != nil {
		return nil, errors.New("SAML document is not well-formed XML")
	}
	if document.Root() == nil {
		return nil, errors.New("SAML document has no root element")
	}
	for _, token := range document.Child {
		switch value := token.(type) {
		case *etree.Directive:
			// A DOCTYPE is the entry point for external entities, parameter
			// entities, and entity expansion. Nothing in SAML needs one.
			if guards.doctype {
				return nil, errors.New("SAML document must not contain a DTD or any XML directive")
			}
			_ = value
		case *etree.ProcInst:
			if guards.procInst && value.Target != "xml" {
				return nil, errors.New("SAML document must not contain processing instructions")
			}
		case *etree.Comment:
			if guards.comments {
				return nil, errors.New("SAML document must not contain comments")
			}
		}
	}
	counted := 0
	if err := walk(document.Root(), 1, &counted, guards); err != nil {
		return nil, err
	}
	return document, nil
}

// walk enforces the structural bounds over the whole tree.
func walk(element *etree.Element, depth int, counted *int, guards hardeningGuards) error {
	if guards.depth && depth > MaxDepth {
		return fmt.Errorf("SAML document nesting exceeds %d levels", MaxDepth)
	}
	*counted++
	if guards.elementCount && *counted > MaxElements {
		return fmt.Errorf("SAML document exceeds %d elements", MaxElements)
	}
	if len(element.Attr) > MaxAttributes {
		return fmt.Errorf("SAML element carries more than %d attributes", MaxAttributes)
	}
	if guards.duplicateAttrs {
		seen := make(map[string]struct{}, len(element.Attr))
		for _, attr := range element.Attr {
			key := attr.Space + ":" + attr.Key
			if _, duplicate := seen[key]; duplicate {
				return errors.New("SAML element carries a duplicate attribute")
			}
			seen[key] = struct{}{}
		}
	}
	for _, token := range element.Child {
		switch value := token.(type) {
		case *etree.Element:
			if err := walk(value, depth+1, counted, guards); err != nil {
				return err
			}
		case *etree.Comment:
			// Comments are refused everywhere, not merely inside the elements
			// whose text is read. Exclusive canonicalization without comments
			// removes them before digesting, so a comment is content that the
			// signature does not cover but a reader might. That gap is the
			// SAML comment-truncation defect class, and the way to not have
			// it is to have no comments.
			if guards.comments {
				return errors.New("SAML document must not contain comments")
			}
		case *etree.Directive:
			if guards.doctype {
				return errors.New("SAML document must not contain a DTD or any XML directive")
			}
		case *etree.ProcInst:
			if guards.procInst {
				return errors.New("SAML document must not contain processing instructions")
			}
		}
	}
	return nil
}

// elementText returns an element's character data.
//
// It concatenates every character-data child rather than returning the first,
// and refuses child elements outright. Returning only leading text is the
// mechanism behind the SAML comment-truncation vulnerabilities: a verifier
// that reads "user@example.com" from a node the signature covers as
// "user@example.com.attacker.example" has been given a different value than
// the one that was signed.
func elementText(element *etree.Element, what string) (string, error) {
	var builder strings.Builder
	for _, token := range element.Child {
		switch value := token.(type) {
		case *etree.CharData:
			builder.WriteString(value.Data)
		case *etree.Comment:
			return "", fmt.Errorf("%s must not contain comments", what)
		case *etree.Element:
			return "", fmt.Errorf("%s must contain only character data", what)
		case *etree.ProcInst, *etree.Directive:
			return "", fmt.Errorf("%s must contain only character data", what)
		}
	}
	text := strings.TrimSpace(builder.String())
	if text == "" {
		return "", fmt.Errorf("%s is empty", what)
	}
	if !utf8.ValidString(text) || strings.ContainsAny(text, "\x00") {
		return "", fmt.Errorf("%s is not valid UTF-8", what)
	}
	return text, nil
}

// childrenNS returns the direct children matching a namespace URI and local
// name. Matching is on the RESOLVED namespace, never the prefix.
func childrenNS(element *etree.Element, namespace, tag string) []*etree.Element {
	var out []*etree.Element
	for _, child := range element.ChildElements() {
		if child.Tag == tag && child.NamespaceURI() == namespace {
			out = append(out, child)
		}
	}
	return out
}

// oneChildNS requires exactly one matching child.
//
// "Exactly one" rather than "the first" is the same discipline the binding
// challenge applies to its tags. A document carrying two Conditions or two
// Subjects has two readings, and a verifier that silently picks one has picked
// the reading the attacker arranged to be first.
func oneChildNS(element *etree.Element, namespace, tag, what string) (*etree.Element, error) {
	found := childrenNS(element, namespace, tag)
	if len(found) != 1 {
		return nil, fmt.Errorf("%s requires exactly one %s element", what, tag)
	}
	return found[0], nil
}

// optionalChildNS permits zero or one matching child and refuses more.
func optionalChildNS(element *etree.Element, namespace, tag, what string) (*etree.Element, bool, error) {
	found := childrenNS(element, namespace, tag)
	switch len(found) {
	case 0:
		return nil, false, nil
	case 1:
		return found[0], true, nil
	default:
		return nil, false, fmt.Errorf("%s permits at most one %s element", what, tag)
	}
}

// descendantsNS returns every element in the subtree matching a namespace and
// local name, including the root itself.
func descendantsNS(element *etree.Element, namespace, tag string) []*etree.Element {
	var out []*etree.Element
	var visit func(*etree.Element)
	visit = func(current *etree.Element) {
		if current.Tag == tag && current.NamespaceURI() == namespace {
			out = append(out, current)
		}
		for _, child := range current.ChildElements() {
			visit(child)
		}
	}
	visit(element)
	return out
}
