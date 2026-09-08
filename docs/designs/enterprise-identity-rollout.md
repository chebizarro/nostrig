# Enterprise identity bridge rollout

Phase 3 workstream `nostrig-cu2` is complete through identity binding (`nostrig-trrt`), the OIDC bridge (`nostrig-01jd`), SCIM provisioning (`nostrig-jiwq`), guest/private-team administration (`nostrig-nsdz`), and the closing acceptance (`nostrig-5zf9`). The SAML bridge deferred from `nostrig-01jd` landed afterwards as `nostrig-tsq1` (verification library and CLI) and `nostrig-upnu` (daemon wiring).

## Identity is not authorization

`manifest.identity-binding.v1` identifies which Nostr pubkey proved control alongside an external OIDC identity. It grants no role, scope, method, or visibility. Authorization continues to derive only from signed policy and grant operations; authorization resolvers do not import or query identity-binding projections. OIDC never signs a Manifest event and never logs a user into the web client. Web and CLI authentication remains NIP-07/NIP-46.

The repository-owner-signed `manifest.identity-authority.v1` singleton names the Nostr authority allowed to attest bindings and carries the OIDC issuer allowlist, repository salt, and optional SCIM mapping. The integration daemon is not that authority: it verifies OIDC and a Nostr pubkey challenge, then asks the configured NIP-46 authority signer to publish the ordinary caller-signed operation through the coordinator.

## How signed identity state reaches a reader (`nostrig-psoq`)

There is exactly one writer of the `identity-authority` and `identity-binding` projections: `internal/indexer`, folding a kind-30910 entity event during live ingest or replaying it during a rebuild. The coordinator in `internal/taskfabric` does **not** write them. It reads them — `IdentityMutationPreparer` takes its compare-and-swap basis from `IndexstoreIdentityStateRepository` — and it publishes the signed entity to relays through the outbox. So every reader of identity state, coordinator included, learns it the same way: from a relay, through `indexer.EntityQueryPlan`.

Both families are repository-anchored (`a` = the repository coordinate; the authority's entity id is always `current`, a binding's is the subject hash), so no discovery round is involved. They ride two `FilterSet`s of their own — separate from the landed repository round for the usual cursor-identity reason, and separate **from each other, authority first**, because the dependency between them is decided once. A binding's ingest decision reads the pinned authority revision out of this index; a binding folded before its authority is quarantined unresolved, and a rebuild replays that stored decision rather than re-making it. A relay may return the events matching one filter in any order, and newest-first is common, so a single mixed set made that the ordinary case: measured, `manifest sync` then returned `ErrHistoryIncomplete` on every round forever for any repository with identity configured. Scanning the plan in order makes the authority land first by construction.

The browser folds both families into one set, and that is correct there: its store re-derives bindings against whatever authority it currently holds on every read, so it has no ingest ordering to protect. The two surfaces owe each other coverage, not set layout.

`nostrig-psoq` found the plan asking for neither, excused in `entity_plan_web_vector_test.go` and `web/src/domain/relay/entity-plan-rule.test.ts` by the claim that Go "reaches identity state through the coordinator's own write path". No such path exists, so the projections could not be populated at all and every surface built on them answered from an emptiness indistinguishable from a repository that had configured no identity:

- `manifest identity authority-show` and `manifest identity list` printed nothing and exited zero.
- `manifest identity derive` refused with "identity authority projection is unavailable" — a correct refusal for the wrong reason.
- `manifest identity daemon` refused to start: "complete signed identity-authority projection is required". The OIDC/SAML/SCIM bridge could not run.
- The coordinator refused every `identity-bind`/`unbind`/`rotate` with `identity_authority_incomplete`, and every authority rotation after the first with `stale_revision`.
- `identityadapter.BindingPublisher.Materialized` and `BindingResolver` never observed a binding, so the daemon's journal never marked one materialized.
- The browser asked for both families and rendered them, so the web admin panel and the CLI disagreed about whether the repository had an identity authority at all.

The Go plan asks for both now (`indexer.IdentityRepositoryAnchoredEntities`), partitioned identically to the browser's set so the two canonicalize to the same digest. `internal/localindex/identity_bootstrap_test.go` proves the reachability against a relay that matches filters the way a relay does; `projectedEntityFamilies` in `internal/indexer/vocabulary_rule_test.go` pins the anchor.

Two related families remain fetched by nobody — `abuse-budget` and `retention-policy`. Both are projected by `internal/indexer` and named in no filter set, so a signed budget or retention window can never take effect on any Go read side. Unlike identity they fail safe (absent budget means built-in defaults; absent retention policy keeps everything forever), which is why they are recorded here rather than fixed alongside identity.

## Relay PII boundary

Bindings contain only issuer, salted subject hash, pubkey, action, and lineage pins. They contain no raw subject, email, user name, or display name. The subject hash is SHA-256 over u32be-length-framed values in this order: decoded per-repository salt, canonical issuer URL UTF-8 bytes, and raw OIDC subject UTF-8 bytes. Operators must generate and retain a distinct random salt for every repository in its owner-signed authority entity; following that requirement prevents relays from joining the same subject across repositories.

SCIM raw identifiers and names exist only in the owner-local daemon journal and authenticated SCIM responses. Group mappings in signed state contain the equivalently length-framed salted hash of the external group ID, never the raw value.

## OIDC and durable publication

The daemon implements authorization code plus PKCE. It verifies ID-token issuer, audience, expiration, nonce, and JWKS signature. Provider discovery, token, and JWKS traffic is confined to origins in the signed issuer allowlist; pinned-origin transport refuses redirects and SSRF destinations. Client secrets come from owner-only files and are redacted.

A binding challenge signs `(issuer, salted subject hash, pubkey, repository, nonce)`. Consequently an OIDC token or challenge cannot be reused for another repository or pubkey. Prepared inner-event and gift-wrap bytes are journaled before publication. Relay ACK is not materialization; retry after restart republishes the byte-identical artifact until the projection contains the expected signed result.

## SAML assertion bridge

SAML 2.0 landed as `nostrig-tsq1` (verification library and CLI) and `nostrig-upnu` (daemon wiring). It is a second way to satisfy the same dual proof, not a second identity model: SAML identifies a subject and nothing else, grants no role or scope, never signs a Manifest event, and never logs anyone into the web client.

### Mapping onto the dual-proof binding flow

A SAML flow begins from the same signed binding challenge the OIDC flow begins from, and `POST /v1/identity/bind/saml/start` verifies the same properties before redirecting: challenge signature, repository match, signer-matches-`pubkey`, and issuer present in the signed allowlist. The AuthnRequest ID is *derived* from the flow state rather than stored beside it, so the value compared against `InResponseTo` cannot drift from the value the flow row is keyed by.

From the moment an assertion verifies, `CallbackSAML` **is** the OIDC callback. It calls the same `protocol.IdentitySubjectHash` helper over the same per-repository salt, compares against the same signed challenge, writes the same `binding_journal` row through the same exact-artifact discipline, and publishes the same caller-signed `identity-bind` operation. A test asserts the SAML and OIDC subject hashes are byte-identical for the same `(issuer, subject)` pair. The relay PII boundary above is therefore unchanged: a SAML binding carries issuer, salted subject hash, pubkey, action, and lineage pins, and no raw NameID.

Assertion replay is refused durably. The guard records and reports the assertion ID in one transaction rather than reading and then writing, because a read-then-write guard admits both halves of a concurrent pair — the one case replay protection exists for.

### Verification chain

An assertion is admitted only if every one of these holds. Each is proven load-bearing by a mutation test that disables exactly that guard and shows the bad document is then accepted.

| Check | Rule |
| --- | --- |
| Assertion signature | The **assertion** must be signed. A signed response wrapping an unsigned assertion is refused — the Duo bypass class. A response-level signature is never what gets validated. |
| Signature shape | Exactly one `Reference`, whose `URI` is `#<assertion ID>`. An empty URI means "the whole document" and goxmldsig accepts it; requiring the exact ID means the digest checked is the digest of the element read. |
| Canonicalization | Exclusive c14n without comments only. |
| Algorithms | SHA-256/384/512 RSA and ECDSA only, from this package's own allowlist. |
| Signature-wrapping readback | Every claim is read out of the element the signature check returned, never re-read from the parsed document, and that element must still be the same `saml:Assertion` with the same ID. |
| Certificate | The signing certificate must be a pinned trust anchor itself (leaf pinning, the common self-signed enterprise case) or chain to one. Certificates the assertion supplies are candidate intermediates only, never roots. Validity window enforced. |
| Issuer | Must match an entry in the owner-signed allowlist. |
| Audience | `AudienceRestriction` must name this service provider's configured entity ID. |
| Recipient | `SubjectConfirmationData` `Recipient` and the response `Destination` must name the configured assertion consumer service URL. |
| `InResponseTo` | Bound in both directions: when a request ID is expected the assertion must carry a matching one, and when none is expected the assertion must carry none at all. Accepting an unsolicited assertion "because `InResponseTo` is optional" is how an unsolicited assertion becomes a login. |
| Conditions | `NotBefore`/`NotOnOrAfter` bounded against the same one-minute skew tolerance `VerifyChallenge` grants, and the window width bounded by `MaxAssertionLifetime`. |
| NameID format | See the policy below. |
| Status | The response `Status` must be `Success`. |
| Replay | The assertion ID must be unseen for that issuer. |

Encrypted assertions are refused loudly rather than skipped: silently ignoring one and verifying a plaintext assertion beside it would let an attacker choose which assertion is read. A document must carry exactly one assertion, and it must be a direct child of the response.

Refusals state a reason but never echo assertion content — a verifier that reported what it rejected would be an oracle.

### Vendor caveat: goxmldsig accepts rsa-sha1, and the allowlist is the only thing that refuses it

This is the single most important operational fact about this implementation.

`github.com/russellhaering/goxmldsig` still maps `rsa-sha1` and `ecdsa-sha1` in its signature-method table, and Go's `x509.CheckSignature` does **not** reject SHA-1 for this call path either. Neither the library nor the standard library will stop a fully SHA-1-signed assertion. The narrower `signatureMethods`/`digestMethods` allowlist in `internal/identitydaemon/saml/verify.go` is the *sole* defense, and a mutation test proves it: with the allowlist disabled, a SHA-1-signed assertion is admitted end to end.

Anyone editing that allowlist, or swapping the XML-DSig dependency, is editing the only thing standing between this bridge and a forgeable signature. Treat it as security-critical code, not configuration.

### Parser hardening

Every guard below is individually mutation-tested.

- **DTD/XXE**: refused by a raw-byte pre-scan for `<!DOCTYPE`, `<!ENTITY`, `<!ELEMENT`, `<!ATTLIST`, `<!NOTATION`, before any XML parser is asked an opinion, and refused again as a directive token after parsing.
- **Entity expansion**: foreclosed rather than metered. Entity *declarations* cannot survive the pre-scan, and the decoder is configured with a nil `Entity` map so no custom entity is resolvable at all. `MaxElements` (10000) is the standing bound that would contain expansion if a future decoder ever performed it.
- **Depth** (64), **element count** (10000), **attributes per element** (64), and **document size** (512 KiB): all bounded explicitly.
- **Encoding**: must be valid UTF-8 with no NUL and no byte-order mark, with a nil `CharsetReader` so a declared non-UTF-8 encoding is an error rather than a silent transcode. Encoding confusion between the bytes that were signed and the characters that are compared is its own defect class.
- **Comments, processing instructions, and directives**: refused. Comments are refused everywhere, because a comment inside a signed element is content the digest covers and the reader does not see.
- **Duplicate attributes**: preserved by the decoder specifically so they can be refused. Collapsed silently, a document whose attributes differ before and after canonicalization would be admitted.
- **Element matching**: by resolved namespace URI and local name, never by prefix. A prefix is attacker-chosen text, and matching on it is how `saml:Assertion` and `evil:Assertion` become the same element to a verifier.
- **Permissive parsing off**: unclosed tags and bare attribute values are refused, because accepting them means accepting two readings of one document.
- **Trust anchors**: bounded, canonical padded base64 DER, parseable X.509, unique, between 1 and the anchor ceiling per issuer — validated when the *signed authority document* is canonicalized, so a malformed anchor cannot reach signed state at all.

### Five stated XML-security decisions

These are judgement calls, recorded because a later reader deserves to know they were decisions rather than oversights.

1. **Dual-signed documents are tolerated, not validated.** A response-level signature is allowed to exist; only the assertion's signature is ever validated. Refusing dual-signed documents outright is defensible and arguably stricter; the current choice is more interoperable with providers that sign both. Revisiting this is a named deferral.
2. **`MaxAssertionLifetime` defaults to 1h.** The flow it feeds expires in ten minutes, so an assertion valid for longer is already useless to it; an hour is headroom for providers that mint wide windows while still refusing the year-long condition window that turns a captured assertion into a standing credential. The number is admittedly arbitrary. `nostrig-upnu` added a hard 24h ceiling on top: `--saml-max-assertion-lifetime` may narrow the window, never widen it past a day.
3. **The AuthnRequest is unsigned, deliberately.** The rationale is recorded in `BuildSAMLRedirect`. SP-request signing is a named deferral, not an oversight.
4. **NameID format policy.** `persistent`, `emailAddress`, and `unspecified` are accepted. `transient` is refused with its own explicit reason — the value is a per-session pseudonym the provider will never reissue, so binding it would produce a binding that means nothing tomorrow. Every other format is refused rather than treated as unspecified: a format this package has not reasoned about is a subject whose stability and scope it cannot vouch for.
5. **The DTD pre-scan is substring-based.** It refuses any document containing the literal markers anywhere, including inside CDATA where they would be harmless. Intentionally conservative: a precise scan requires the parser this scan exists to protect.

### Operating the bridge

SAML is off unless asked for, and the routes are mounted only when it is enabled, so an existing deployment serves exactly the routes it served before.

| Flag | Environment | Meaning |
| --- | --- | --- |
| `--saml-enabled` | `MANIFEST_SAML_ENABLED` | Serve the SAML bridge. |
| `--saml-entity-id` | `MANIFEST_SAML_ENTITY_ID` | Service provider entity ID; the only accepted audience. Required when enabled. |
| `--saml-acs-url` | `MANIFEST_SAML_ACS_URL` | Assertion consumer service URL. Defaults to `<public-base-url>/saml/acs`, and any other value is refused. |
| `--saml-issuer` | `MANIFEST_SAML_ISSUERS` | Narrow which signed-allowlisted issuers this daemon serves. Repeatable; default is all of them. |
| `--saml-max-assertion-lifetime` | `MANIFEST_SAML_MAX_ASSERTION_LIFETIME` | Narrow the accepted condition window. Refused above 24h. |

**There is deliberately no trust-anchor flag.** Trust anchors are the entirety of a SAML deployment's security, and they live only in the owner-signed `manifest.identity-authority.v1` document, managed with `manifest identity saml-issuer add|list|remove`. A flag naming an anchor file would be a flag that can name a file that is not there, and the tempting reading of that — "no anchors configured" — is one missing branch away from "accept anything". Local daemon configuration can only ever *narrow* the signed allowlist; it can never add an issuer and never supplies an anchor.

Configuration failures are refusals to start, checked against signed state before any signer is connected: signed state allowlisting no SAML issuer, an issuer the owner never approved, a non-HTTPS entity ID, an assertion consumer service URL this daemon does not serve, and a negative or over-ceiling lifetime are each refused by name. `manifest identity saml-verify` answers "would this assertion be accepted, and if not which rule refused it" offline, creating no binding and spending no assertion, and exits non-zero on refusal so an integration gating on status agrees with the envelope it prints.

`nostrig-upnu` also fixed a defect that blocked the daemon entirely: `--oidc-client` was a pflag `StringSlice`, which splits on commas, so `--oidc-client issuer,client-id,secret-file` arrived as three separate entries and failed the three-part parse with a message quoting the syntax the operator had just typed. Since the flag is required, `manifest identity daemon` could not be started at all. Both it and `--saml-issuer` are string arrays now.

### Deferrals and follow-ups

- **SP-request signing.** The AuthnRequest is unsigned; see decision 3.
- **Refusing dual-signed documents.** Currently tolerated; see decision 1.
- **`nostrig-8959`** — `indexstore.IdentityAuthorityRecord.Clone()` deep-copies `OIDCIssuers` but not `SAMLIssuers`, so clones share a backing array. Latent rather than live, because no current path mutates a cloned `SAMLIssuers`, but it should be fixed for symmetry before anything relies on `Clone`'s independence.
- **`nostrig-tpo5`** — `web/src/domain/store/admin.ts` uses `exactFields()`, so any authority carrying `saml_issuers` decodes to `null` and the admin panel blanks; line 86 additionally requires a binding's issuer to appear in `oidc_issuers`, so SAML bindings will not render. It fails closed, but it is real TS/Go drift: **the daemon flow now works end to end while the admin panel cannot display its result.**
- **Acceptance coverage.** The hermetic identity journey composes the OIDC path. SAML is covered by the verification library's own tests, daemon-level tests, and CLI store-fixture tests including a real minted assertion driven through the real handler; it is not yet a leg of `make acceptance-identity`.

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
