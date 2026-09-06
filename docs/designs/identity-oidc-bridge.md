# OIDC identity bridge

`manifest identity daemon` is an integration daemon, not a Manifest authority and not an authentication service. It is an OIDC relying party that implements authorization-code flow with PKCE. OIDC proves only the external identity used to request an identity binding. It does not log a user into the Manifest web client, authorize a Manifest method, or sign any event on the user's behalf. Web and CLI authentication remain NIP-07/NIP-46. Authorization continues to depend exclusively on signed grants and policy state; identity bindings are never authorization inputs.

The issuer allowlist comes exclusively from the owner-signed `manifest.identity-authority.v1` projection. Local configuration supplies only the OIDC client ID and the path of its owner-only client-secret file and cannot add an issuer. Discovery, token, and JWKS endpoints must retain the exact allowlisted issuer origin. Production egress resolves that origin once, rejects non-public addresses, pins connections to the approved addresses, disables proxies, and refuses redirects.

The pubkey holder signs an existing kind-27235 event with purpose `manifest.identity-request-bind.v1`. Its unique tags commit to the repository, issuer, salted subject hash, pubkey, request ID, and nonce. The daemon verifies this Nostr signature and then verifies the OIDC ID token's signature, issuer, audience, expiry, and OIDC nonce. The token subject is hashed in memory with the public per-repository salt; the raw subject and ID token are never journaled or published.

Only the pubkey named as identity authority in signed state may operate the daemon signer, and production daemon wiring requires NIP-46. After both proofs pass, that signer prepares the ordinary `identity/bind` caller-signed coordinator operation. The operational SQLite journal stores its exact signed inner and gift-wrap bytes before publication. Retries and restart recovery restore those bytes rather than signing again. Relay or coordinator acknowledgement is transport metadata, not materialization; the journal becomes materialized only after the local signed-state projection contains the binding.

## SAML outcome

Native SAML is deferred. Correct SAML service-provider support adds XML signature wrapping defenses, metadata and certificate rollover, binding-specific parsing, and a second protocol security surface. Enterprise SAML-to-OIDC gateways are standard and let this bridge keep one auditable relying-party boundary without weakening the signed Manifest state model. No SAML parsing or trust configuration is included here.
