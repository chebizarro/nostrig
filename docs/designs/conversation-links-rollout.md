# Conversation links rollout

## Wire contract

Conversation references are bounded, public link metadata attached to an
intake request or to a customer-linked task:
`{"kind":"email|slack|url","label":"<bounded>","url":"https://..."}`. They
travel as caller-signed `manifest.operation.v1` operations in the new
`conversation` domain (`conversation/link`, `conversation/unlink`) under the
existing operation kind — no new Nostr kind is introduced. The mutation value
is `manifest.conversation-mutation.v1` and every operation is submitted by a
granted principal through the coordinator, then folded by the CRDT
materializer like every other operation stream.

References are references only. Nothing in the manifest codebase ever
dereferences a conversation URL: validation is syntax-only (`net/url`
parsing), the materializer folds retained signed bytes, and projections
expose kind/label/normalized-URL for CLI and web rendering as outbound
anchors. Content ingestion is explicitly deferred (nostrig-8h5). Tests assert
zero outbound requests during validation against a live listener.

## Origin allowlist is signed state

The per-repository origin allowlist is a **small signed config entity**, not a
customer-family extension and not local configuration:
`manifest.conversation-origins.v1` under kind `30910` with `d` value
`conversation-origins:<encoded-repository-coordinate>:current`, signed by the
repository owner. The alternatives were rejected deliberately:

- Local config would make link admissibility a per-node opinion; replay on a
  fresh index could not reconstruct why a link was accepted or refused.
- A customer-family extension would couple repository-wide egress policy to
  one directory record's revision lineage and would leave intake-target links
  (which carry no customer evidence) without an anchor.

A standalone owner-signed entity gives the allowlist its own replaceable
lineage, lets every `conversation/link` pin the exact origins revision it was
validated against (`origins` + `origins_event_id`), and folds fail-closed: an
absent or unresolved allowlist denies every new link. Entries are canonical
HTTPS origins only (`https://host[:port]`, no path, no default port), at most
64, sorted, deduplicated.

## URL discipline

`NormalizeConversationURL` is the single normalization and safety gate:

- HTTPS only, absolute, no opaque form, no fragment, at most 2048 bytes.
- Lowercased scheme and host; default port `443` stripped; trailing slashes
  stripped from the path; query re-encoded canonically.
- Userinfo credentials are refused outright.
- Secret-ish query parameters are refused: any key containing `token`, `key`,
  `secret`, or `signature` (case-insensitive, substring match — deliberately
  overbroad in the safe direction).
- Refusal errors never echo the offending URL or any part of it; redaction
  tests prove rejected URLs and embedded secrets never appear in errors.

Deduplication is by `reference_id` = SHA-256 of the normalized URL, so the
same conversation cannot be attached twice under different labels or kinds.
Each target holds at most 64 references, enforced at prepare time and again
in the fold.

## Fold semantics

Per target (task or intake coordinate) the reference set is an observed-remove
set over link/unlink operations ordered by `(created_at, event_id)`:

- A link is applied only when its target exists, its pinned origins revision
  is retained and allows the URL's origin, and — for task targets — the pinned
  customer revision is retained, unarchived, and actually links the task.
  Missing evidence leaves the operation pending; failing evidence rejects it.
- An unlink removes only the link dots in its ancestry, so a concurrent
  re-link survives. An unlink that removes nothing is rejected.
- The projection records applied/pending/rejected event IDs and the frontier
  digest used for CAS by the next mutation.

Rebuild replays the same retained inputs: origins projections rebuild first,
intake precedes the conversation refresh, and permutation tests hold the
projection identical across arrival orders.

## Authority

`conversation/origins-set` is repository-owner only. `conversation/link` and
`conversation/unlink` require triage-capable grants resolved through the same
signed grant snapshots as every other registry method; the indexer
re-authorizes independently during ingest and replay via
`ConversationAuthorizer`, fail-closed.
