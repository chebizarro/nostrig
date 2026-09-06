# SCIM provisioning to signed grants

## Boundary

SCIM provisions authorization intent; OIDC provisions identification. They are deliberately separate. A SCIM User creates owner-local pending-grant intent keyed by the existing salted identity subject hash. No grant is signed until the Item 2 OIDC plus Nostr-challenge flow has materialized an active binding for that issuer and subject hash. The bound pubkey is the only grant target. The optional Manifest SCIM extension `pubkeyHint` is informational: a mismatch is reported as `pubkeyHintMismatch`, and the challenge-proven bound key wins.

SCIM never writes a Manifest projection directly. Grants, revocations, and private-team key rotations are ordinary caller-signed coordinator operations from the identity-authority principal. Existing grant authorization remains authoritative. Identity bindings are looked up only by this provisioning worker to obtain a proven target pubkey; no authorization resolver consults them.

## Signed mapping state

The existing owner-signed `manifest.identity-authority.v1` singleton has an optional `scim` object:

- `issuer`: an issuer also present in the signed OIDC allowlist. A SCIM User `externalId` is that issuer's OIDC subject.
- `groups`: rules containing only the hashed SCIM group external ID, an anchored team coordinate, grantable roles, and repository/project/method scopes.

A group hash is lowercase SHA-256 over u32be-length-framed values in this order: `manifest.scim-group.v1`, decoded repository salt, issuer UTF-8 bytes, and raw group externalId UTF-8 bytes. Raw user/group IDs and display names never enter signed state or relays. Local SCIM resources retain the raw values because RFC 7644 GET and `externalId eq` require them; the owner-only daemon database and authenticated SCIM endpoint are therefore PII-bearing operational surfaces.

## Supported SCIM 2.0 subset

Base path: `/scim/v2`.

Supported endpoints:

- `GET /ServiceProviderConfig`
- Users: `POST`, `GET` collection/resource, `PATCH`, `DELETE`
- Groups: `POST`, `GET` collection/resource, `PATCH`, `DELETE`

Users accept the core User schema, required `externalId` and `userName`, optional `active`, and optional Manifest identity extension `pubkeyHint`. User PATCH supports only `replace active`. Groups accept the core Group schema, required `externalId` and `displayName`, and member references. Group PATCH supports `add members`, `replace members`, and `remove members[value eq "<user-id>"]`.

List filtering supports exactly `userName eq "..."` and `externalId eq "..."` for Users, and `externalId eq "..."` for Groups. Pagination supports `startIndex` and `count`, with count limited to 100. Sorting, PUT, bulk, passwords, `/Me`, arbitrary enterprise extensions, and compound filters are out of scope. Unsupported syntax returns the RFC SCIM error schema with an applicable `scimType`.

Resources expose weak ETag-style versions in the response `ETag` and `meta.version`. PATCH and DELETE honor `If-Match` when supplied. Byte-equivalent POSTs and no-op PATCHes preserve the existing version and create no new signed work.

The Manifest User extension reports `binding` (`pending` or `bound`), `grants` (`pending`, `provisioned`, or `deprovisioned`), and `pubkeyHintMismatch`. Writes with outstanding signed work return 202; an ACK alone never changes `grants` to `provisioned`.

## Authentication and listener

SCIM requires one bearer credential loaded from a bounded regular owner-only file. The daemon stores only its SHA-256 digest in memory and compares presented tokens in constant time. Authentication occurs before request-body parsing. Responses use `Cache-Control: no-store` and `Pragma: no-cache`; errors never include tokens, secret-file paths, signed artifacts, or raw request bodies.

The daemon defaults to `127.0.0.1:8091`. Enabling SCIM on a non-loopback listener requires `--allow-external-listen`; such deployment assumes a trusted reverse proxy terminates TLS. Request bodies are limited to 1 MiB, compressed request bodies are refused, and write content types must be `application/scim+json` or `application/json` for common Okta/Azure clients.

## Durable effects and deprovision

Users, groups, desired memberships, managed grants, and exact prepared mutation artifacts live in the daemon SQLite journal. The worker processes one membership change at a time against current team-policy evidence. It stores the prepared inner and gift-wrap bytes before publication. Restart and retry restore those exact bytes; they never regenerate a signed attempt.

After publication, the worker checks the grant projection. For a private team it additionally checks the exact epoch-rotation event produced by the existing grant workflow. Only those projection matches mark a step materialized. This preserves the distinction between relay/coordinator acknowledgement and signed-state materialization.

`active=false`, User DELETE, Group member removal, and Group DELETE cancel any unbound pending intent. For an already managed grant they publish the existing `security/revoke` workflow. Private teams use the existing membership-change rotation and NIP-59 epoch-key distributions, whose post-removal recipient set excludes the deprovisioned principal. The daemon does not implement a second epoch mechanism.
