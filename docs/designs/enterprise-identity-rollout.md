# Enterprise identity bridge rollout

Phase 3 workstream `nostrig-cu2` is complete through identity binding (`nostrig-trrt`), the OIDC bridge (`nostrig-01jd`), SCIM provisioning (`nostrig-jiwq`), guest/private-team administration (`nostrig-nsdz`), and the closing acceptance (`nostrig-5zf9`).

## Identity is not authorization

`manifest.identity-binding.v1` identifies which Nostr pubkey proved control alongside an external OIDC identity. It grants no role, scope, method, or visibility. Authorization continues to derive only from signed policy and grant operations; authorization resolvers do not import or query identity-binding projections. OIDC never signs a Manifest event and never logs a user into the web client. Web and CLI authentication remains NIP-07/NIP-46.

The repository-owner-signed `manifest.identity-authority.v1` singleton names the Nostr authority allowed to attest bindings and carries the OIDC issuer allowlist, repository salt, and optional SCIM mapping. The integration daemon is not that authority: it verifies OIDC and a Nostr pubkey challenge, then asks the configured NIP-46 authority signer to publish the ordinary caller-signed operation through the coordinator.

## Relay PII boundary

Bindings contain only issuer, salted subject hash, pubkey, action, and lineage pins. They contain no raw subject, email, user name, or display name. The subject hash is SHA-256 over u32be-length-framed values in this order: decoded per-repository salt, canonical issuer URL UTF-8 bytes, and raw OIDC subject UTF-8 bytes. Operators must generate and retain a distinct random salt for every repository in its owner-signed authority entity; following that requirement prevents relays from joining the same subject across repositories.

SCIM raw identifiers and names exist only in the owner-local daemon journal and authenticated SCIM responses. Group mappings in signed state contain the equivalently length-framed salted hash of the external group ID, never the raw value.

## OIDC and durable publication

The daemon implements authorization code plus PKCE. It verifies ID-token issuer, audience, expiration, nonce, and JWKS signature. Provider discovery, token, and JWKS traffic is confined to origins in the signed issuer allowlist; pinned-origin transport refuses redirects and SSRF destinations. Client secrets come from owner-only files and are redacted.

A binding challenge signs `(issuer, salted subject hash, pubkey, repository, nonce)`. Consequently an OIDC token or challenge cannot be reused for another repository or pubkey. Prepared inner-event and gift-wrap bytes are journaled before publication. Relay ACK is not materialization; retry after restart republishes the byte-identical artifact until the projection contains the expected signed result.

SAML is deliberately deferred as `nostrig-tsq1`. Enterprise SAML-to-OIDC gateways are standard, while a native SAML service-provider implementation would add a second assertion-validation and metadata trust surface without changing Manifest's identity boundary.

## SCIM subset and lazy grants

SCIM provisions authorization intent; OIDC provisions identification. A provisioned SCIM user remains `binding=pending, grants=pending`, and no grant is prepared, until OIDC plus the signed Nostr challenge materializes a binding. Only then does the daemon target ordinary signed grants at the proven pubkey. A supplied `pubkeyHint` is informational and never overrides the binding.

| RFC 7643/7644 surface | Status |
| --- | --- |
| Core Users: create/get/list/patch/delete | In |
| User fields `externalId`, `userName`, `active`; Manifest status extension | In |
| Core Groups: create/get/list/patch/delete and membership | In |
| Filters `userName eq` and `externalId eq` for Users; `externalId eq` for Groups | In |
| `startIndex`/`count` pagination, weak ETag and `If-Match` | In |
| `replace active`; add/replace/remove group members | In |
| RFC SCIM JSON schemas and error shape | In |
| PUT, bulk, sorting, passwords, `/Me`, compound/arbitrary filters | Out |
| Arbitrary enterprise extensions and nested profile attributes | Out |

Grant, revoke, and private-team rotation effects use the same exact-artifact journal. SCIM responses describe materialized projections, never mere ACKs. Deactivation or deletion revokes materialized grants and invokes the existing epoch-rotation workflow.

## Guest and private-team boundary

A SCIM group may map to the closed `team-guest` profile. Guests receive only explicit task/project visibility and comment capability; repository scope alone provides no enumeration. Visibility-before-count tests cover tasks, projects, cycles, saved views, dashboards, customers, intake/triage, administration, analytics/reports, and exports. Browser grant discovery fails closed when the signed operation DAG, grant snapshot, or frontier is incomplete; delegated and private-team data access also remains closed until complete canonical evidence is available.

Private means signed grant and epoch-recipient control. Team and grant metadata remains visible on public relays. Phase 2 content encryption remains **PARTIAL**: only content actually placed in an encrypted envelope is confidential. The admin UI displays signed metadata and must not call plaintext relay content encrypted.

`manifest team audit [--team]` derives current access from signed grants and policy at an explicit projection generation and security frontier, citing the grant and epoch evidence. It is not a stored ACL report. Removing a private-team member uses the existing epoch machinery; the removed principal is absent from the next recipient set and cannot open the next epoch envelope.

## Acceptance evidence

The hermetic identity acceptance composes a fake OIDC provider, SCIM client, fake relays, the ordinary coordinator authorization path, and an authority signing seam. It proves pending intent without grants, challenge-bound identification, lazy grant materialization to the proven key, an authorized caller-signed operation, deprovision/revocation, post-removal epoch exclusion, materialization-honest SCIM state, exact-byte restart, cross-pubkey replay refusal, and guest-scoped visibility.

Related contracts: [OIDC identity bridge](identity-oidc-bridge.md), [SCIM provisioning](scim-provisioning.md), and [guest/private-team administration](guest-private-team-administration.md).
