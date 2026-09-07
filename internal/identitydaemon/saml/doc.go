// Package saml verifies SAML 2.0 assertions for the identity bridge.
//
// It performs identification only. Like the OIDC relying party beside it, a
// verified assertion never authenticates a Manifest session, authorizes a
// Manifest action, or signs a Nostr event. Its single output is the
// (issuer, subject) pair the daemon hashes with the per-repository salt to
// produce the same (issuer, subject_hash, pubkey) triple the OIDC path
// produces, after which the two flows are the same flow.
//
// # Why an XML-DSig library, and where its trust stops
//
// This package pins github.com/beevik/etree and
// github.com/russellhaering/goxmldsig rather than implementing XML signature
// verification directly. The reason is narrow and specific: exclusive
// canonicalization is the part of XML-DSig that cannot be written safely
// without a decade of accumulated corrections. Namespace-node rendering,
// visibly-utilized prefix computation, InclusiveNamespaces PrefixList
// handling, attribute ordering, xml:* attribute inheritance across a detached
// subtree, and character escaping in attribute versus text position are each
// individually a source of published interoperability and security defects. A
// canonicalizer that is merely almost right does not fail loudly; it produces
// a digest that disagrees with the signer's, which the first integration then
// "fixes" in the direction of leniency. Delegating exc-c14n to the
// implementation the Go SAML ecosystem has hammered on is the honest choice.
//
// What this package does NOT delegate is every trust decision:
//
//   - goxmldsig's ValidationContext.Validate searches the entire subtree it is
//     given for any Signature whose Reference URI matches the root's ID, and
//     accepts a Reference with an empty URI. That search is the mechanism
//     signature-wrapping attacks are built on. This package therefore
//     validates the document's shape BEFORE calling it (exactly one assertion,
//     exactly one signature inside that assertion, and that signature a direct
//     child of it) and reads every claim AFTER it, exclusively from the
//     element Validate returned. A wrapping attack works by making the
//     verifier read a different node than it validated; reading only the
//     validated output removes the class rather than blocking instances of it.
//
//   - goxmldsig accepts rsa-sha1, ecdsa-sha1, and sha1 digests, and accepts
//     inclusive and WithComments canonicalization. This package enforces its
//     own allowlist over SignatureMethod, DigestMethod, CanonicalizationMethod,
//     and the Reference transform chain before delegating.
//
//   - goxmldsig's certificate store is an exact-match set. Chain building to a
//     pinned anchor is done here, and the single certificate handed to
//     goxmldsig is the one this package already decided to trust.
//
// # Parser hardening
//
// Go's encoding/xml, which etree wraps, does not resolve external entities and
// does not honour internal ENTITY declarations, so XXE and entity expansion
// are absent by construction rather than by configuration. This package does
// not rely on that. It refuses DTDs outright, bounds input size, element
// depth, and element count, refuses duplicate attributes, refuses comments,
// and refuses any character encoding it was not handed as UTF-8. Each of those
// guards is independently proven by a mutation test that disables it and shows
// the corresponding canned document being accepted.
package saml
