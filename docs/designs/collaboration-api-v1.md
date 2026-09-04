# Manifest Collaboration API v1

**Status:** landed (Phase 2, `nostrig-4e9`).
**Binary:** `manifest-api`.
**Contract:** `internal/api/graphql/schema.graphql`, plus the generated
`mutationCatalog` and `readCatalog`.

---

## 1. What this is, and what it is not

This API is **for third-party integrations only.**

The Manifest web client is a Nostr peer. It reads relays and signs events, and
nothing in it depends on this process. That is not a convention to be relaxed
later: it is the reason the system is Nostr-first at all. If the web client
depended on this API, then this API — and the machine it runs on, and whoever
operates it — would be authority, and the signed events would be a log of what
that authority decided. The directive stands as written: **every web-app
capability remains expressible in signed Nostr events**, and this service is a
convenience for programs that would rather speak HTTP than Nostr.

Consequences that follow, and that the code enforces:

- **This is a facade, never a second semantic model.** Every field delegates to a
  landed read service. It does not decode a projection row itself, does not own
  a filter language, and does not resolve a visibility rule of its own.
- **Everything here is also reachable relay-direct.** A client that speaks Nostr
  can rebuild every answer this API gives. Nothing is exclusive to it.
- **Nothing here is canonical.** The index is a disposable projection; the
  answers carry the generation they came from precisely so a caller knows they
  are reading a projection and not a source of truth.
- **This process holds no signing key.** It cannot author a mutation. See §5.

## 2. Transport

One endpoint, `POST /graphql`, `application/json`.

- Queries and mutations: `POST`, one operation per request. Batching is refused.
- Subscriptions: `GET` with `Accept: text/event-stream`, document in the `query`
  parameter, resumed with `Last-Event-ID`. See §6.
- `GET` without that `Accept` header is refused: a query in a URL is a query in
  a proxy log.
- `GET /livez` on the API listener. Readiness is on the separate operational
  listener, because readiness names the repositories an instance serves.

### Request bounds

| Bound | Value | On exceeding |
|---|---|---|
| HTTP body (variables included) | 256 KiB | `413`, `BAD_USER_INPUT` |
| GraphQL document | 64 KiB | `BAD_USER_INPUT` |
| Selection depth | 12 | `BAD_USER_INPUT` |
| Resolver parallelism | 8 | — |
| Request cost budget | 10 000 units | `QUERY_COST_EXCEEDED`, `data: null` |
| Root mutation fields per operation | 1 | `BAD_USER_INPUT`, **before the first is applied** |

Cost is charged by the resolver that incurs it — a root field charges a fixed
cost plus the page, depth, or result ceiling it asked for — because the honest
cost of a facade field is the page it asks its landed service for. Every root
field is non-null, so exhausting the budget refuses the whole response rather
than returning a truncated one.

A deployment may narrow any of these. Nothing can widen them: a configuration
that tries is refused at startup.

## 3. Authentication

Exactly one credential per request. There is no anonymous path and no fallback
between schemes: an endpoint that answered when authentication was merely
unrecognized would answer whenever an attacker could make it unrecognizable.

### NIP-98 (`Authorization: Nostr <base64 kind-27235 event>`)

The verifier requires, in order, and refuses on any failure:

- kind 27235, valid NIP-01 event id, valid signature;
- exactly one `u` tag and one `method` tag, and no duplicate `payload` or
  `grant` tag — a duplicate is two claims about one request, and whichever a
  verifier happens to read is the one an attacker did not intend it to;
- the uppercase HTTP method, compared exactly;
- a `u` compared against a URL built **only** from the configured
  `public_base_url` and the canonical request target. Proxy headers and the
  request `Host` are ignored: if they were consulted, anybody able to set a
  header could choose the string the signature is compared with;
- exactly one lowercase SHA-256 `payload` tag for a body-bearing request, and
  **no** payload tag without a body;
- an age no greater than 60s and a future skew no greater than 10s. A deployment
  may narrow both; nothing widens them, because every extra second is an extra
  second of replay window;
- admission to a bounded replay cache, taken **last**, so a malformed or
  wrongly-targeted event never consumes a slot.

An optional `grant` tag pins the exact grant the request claims.

### Derived credentials (`Authorization: Bearer manifest_api_<id>.<secret>`)

A credential is **never a principal**. It names the principal it may present and
the exact on-Nostr grant it was issued against; both are re-resolved on every
field of every request, so revoking the grant revokes the credential. There is
no issuance endpoint — a credential this service could mint for itself would be
authority this service holds. Records are provisioned locally as an owner-only
file holding an id, a SHA-256 secret digest, a root principal, and a mandatory
grant reference.

Every invalid presentation is indistinguishable from every other, so the id
space is not an oracle for which credentials exist.

## 4. Authorization

Authentication establishes **which key is asking**. What that key may do is
resolved separately, per root field, against current on-Nostr grants, through
`taskfabric.Handler.AuthorizeMethod` — the same resource, role, scope, and
overlay rules ContextVM dispatch uses. Reimplementing them beside that seam is
how two authorization paths over one method surface come to disagree.

- A request is authorized against the **canonical registry method** the field
  calls. Aliases are refused: a grant scope may only name canonical methods.
- A query about the repository as a whole cannot be answered by a grant narrowed
  to one team or project.
- Local overlay narrowing runs before the role is chosen, so a ceiling can
  remove the very role that would have satisfied the descriptor.
- The service refuses to run in legacy static-ACL mode. A local file is exactly
  the thing an HTTP identity must not be able to outrun an on-Nostr revocation
  with.

Two outcomes stay distinguishable, because collapsing them is how an incomplete
projection comes to read as a denial:

| Outcome | Code | Meaning |
|---|---|---|
| The evidence says no | `FORBIDDEN` | Final. |
| The evidence does not support a decision | `INCOMPLETE_AUTHORIZATION` | Retryable; fail-closed, never a fallback. |

**An object the caller may not see is reported as absent, never as forbidden.**
Personal saved views, quarantined intake, and every landed narrowing rule hold
here exactly as they do over dispatch — and are proven to change no visible row,
count, order, or cursor.

## 5. Mutations

**This service cannot author a mutation.** That is structural, not a policy: the
package contains no signing call, no private key type, and no path to the
signing publisher, and a test asserts all of that over the source as well as
over the behaviour.

| Flow | What the service does | Effective signer |
|---|---|---|
| `prepareMutation` | Returns the exact unsigned kind-25910 rumor the shared CLI transport would have built, a preparation token, and signing instructions. Signs nothing, wraps nothing, publishes nothing. | The client, outside this service |
| `submitSignedMutation` | Verifies signature and every correlation fact, re-authorizes the current identity and bound grant, then forwards the caller's bytes unchanged via `PublishSigned`. | The client's own key |
| `executeDelegatedMutation` | Selects an explicitly configured NIP-46 signer, proves through the grant chain that its key belongs to the authenticated principal, then enters the shared mutation transport. | The principal's own remote signer |

Notes an integrator needs:

- The event returned by `prepareMutation` carries no id, no pubkey and no
  signature, because this service produces none of the three. Sign it exactly as
  given: change no tag, no content byte, no `created_at`.
- A preparation is **not a capability**. It expires (5 minutes), is bound to the
  principal it was issued to, and a grant revoked in between stops the
  submission.
- Submission authorizes against the parameters **inside** the signed command,
  not the repository alone.
- Zero relay acceptances is a clean failure you may retry with the same signed
  artifact. Partial acceptance returns `partial: true` with the **unchanged**
  event id, so the retry is the same command rather than a second one somebody
  has to triage.
- Wrap-only (NIP-59) submission is not supported in v1: correlating a gift wrap
  needs the coordinator's key, and this service does not hold one. Submit the
  signed inner command; the coordinator consumes it on the ordinary path.
- Parameters are validated against the registry descriptor **before** you sign,
  so an undeclared parameter is caught while it is still private rather than
  after it is a durable public artifact.

## 6. Subscriptions

`Subscription.indexGeneration` reports **observations of a repository's active
projection generation**. It reports nothing else, and deliberately so: this
service keeps no ordered log of generation transitions, so claiming to have
replayed the ones you missed would be a claim it cannot support.

Served over Server-Sent Events. WebSocket is not offered: this stream is
one-directional, resumable by an identifier the protocol already carries, and
survives an ordinary HTTP proxy. A WebSocket would add a second framing, a
second keepalive, and a second authentication moment for no capability.

Records carry `event:` = `current` | `recovery-required` | `unavailable`, and
`id:` = the resumable cursor.

| `Last-Event-ID` | Behaviour |
|---|---|
| Absent | One `current` with complete evidence and a new cursor |
| Valid, matches the active generation and input digest | `current`, as confirmation |
| Valid but stale | **`recovery-required` first, then `current`** |
| For another repository, tampered, or unauthentic | Terminal `recovery-required`, stream closes, **no current state reported** |
| Repository has no readable active generation | Retryable `unavailable`, **no cursor** |
| Generation advances while connected | `recovery-required`, then `current` |

Recovery always precedes current. A `current` record first would give a client a
moment in which its stale data looked confirmed — which is the one thing a
freshness signal must never do.

The cursor names the **input set digest** as well as the generation: a rebuild
producing the same generation identifier from different durable input is a
different projection, and a client resuming across one would believe it had
missed nothing.

**On receiving `recovery-required`, refetch your queries at the reported
generation.** The stream never claims to have delivered the change itself.

Idle connections receive an SSE comment heartbeat every 15s. A client that
cannot keep up is disconnected rather than buffered; its missed interval is
recovered by the cursor comparison on its next connection, which is exactly what
the cursor is for.

## 7. Evidence

Every result carries one top-level `IndexEvidenceV1`: the repository, the active
generation (`generationId`, equal to `indexRevision` in v1), the generation
record's `inputSetDigest`, coverage and completeness, open gaps, and whether the
answer is `authoritative`.

A result that spans two generations is discarded with `STALE_INDEX_SNAPSHOT`:
half a page from a replaced projection is not a slightly stale page, it is two
answers spliced together. A generation whose record is missing cannot prove its
provenance, so it is reported as non-authoritative with an integrity error
rather than with a silently blank digest.

Unproven evidence refuses by default. Pass `allowIncomplete: true` to receive
the qualified answer instead.

## 8. Errors

Stable codes travel in `extensions.code`, never parsed from a message:
`BAD_USER_INPUT`, `NOT_FOUND`, `UNAUTHENTICATED`, `FORBIDDEN`,
`INCOMPLETE_AUTHORIZATION`, `INCOMPLETE_EVIDENCE`, `STALE_INDEX_SNAPSHOT`,
`INTEGRITY_VIOLATION`, `QUERY_COST_EXCEEDED`, `UNAVAILABLE`, `CONFLICT`,
`CANCELED`, `INTERNAL`.

## 9. Pagination

Cursor-paged: `tasks`, `search`, `taskHistory`, `taskGraph`. Every cursor is
opaque and bound to version, field, repository, generation, and query digest; a
cursor presented anywhere else is refused rather than reinterpreted, and one
from a replaced generation is `STALE_INDEX_SNAPSHOT`.

Bounded lists without cursors in v1: `projects`, `cycles`, `views`, `comments`,
`taskConflicts`, `intakes`. The landed services behind them have no page cursor,
and inventing one in this facade would be a second pagination semantics over the
same rows. **A request beyond the documented maximum is refused rather than
silently truncated** — a silently clamped page is a caller believing it received
everything it asked for.

## 10. The published contract

Three artifacts, and they are generated rather than restated:

1. `internal/api/graphql/schema.graphql` — the schema document, embedded in the
   binary. What the service serves and what this file says cannot differ,
   because the service refuses to start if the schema does not compile against
   its resolver.
2. `mutationCatalog` — every publishable method, derived from
   `taskfabric.MethodDescriptors()`. A checked-in golden
   (`internal/api/graphql/testdata/mutation-catalog.v1.json`) asserts it, so a
   registry change that alters what third parties may publish has to be
   acknowledged.
3. `readCatalog` — the read scopes this facade authorizes against, derived from
   the same registry and the projected read gateway, so a published scope is one
   the gateway actually answers.

`make api-contract` is the gate. Generate your client from these; do not
hand-transcribe them.

## 11. Operational limits

- **The replay barrier is process-local.** Run a single instance behind one
  ingress, pin sessions to an instance, or terminate authentication at a shared
  barrier. Several instances behind a round-robin would each admit the same
  captured request once. A distributed replay backend is deliberately not
  implemented rather than approximated: an approximate replay barrier admits
  replays under exactly the conditions an attacker chooses.
- **Secrets are paths, never values**, and must be `0400` and non-empty. A
  secret in an environment variable is disclosed by process listings, container
  inspection, and any log that records how a process was started.
- `MANIFEST_ENV=production` requires an `https` public origin.
- The repository allowlist is required. A service that served every repository it
  could read would have the whole index as its blast radius.

## 12. Deliberately out of scope for v1

Web-client consumption (permanently — see §1); WebSocket; OAuth, app
marketplace, and token issuance; webhooks and outbound delivery (`nostrig-i0z`);
GraphQL federation; arbitrary SQL; a GraphQL-only filter language (use a saved
view — its AST is signed); `bd` exposure; any new canonical Nostr schema.
