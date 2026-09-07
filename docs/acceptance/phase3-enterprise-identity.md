# Phase 3 — enterprise identity lifecycle

Workstream `nostrig-cu2` (Enterprise identity bridge), acceptance journey
`nostrig-gnpu`.

Journey: [`test/acceptance/identity`](../../test/acceptance/identity) ·
Gate: `make acceptance-identity`, in `make check`.
Unit tier: [`internal/identitydaemon`](../../internal/identitydaemon) — in `make test`.

Identity is **IDENTIFICATION, never AUTHORIZATION**. A binding says which pubkey
an external subject controls. It confers nothing. Everything a principal may do
still comes from signed grants, resolved per request, exactly as it does for a
principal who never touched an IdP. This journey is the end-to-end proof that
the two stay separate while an employee's whole lifecycle plays out.

## What this journey adds over the unit tier

cu2 items 2–4 proved the sub-journeys and item 5 tied them together inside
`internal/identitydaemon`. That test is real about the daemon and deliberately
synthetic about everything around it:

- the binding "materializes" because the test writes a pubkey into a map;
- the coordinator "admits" the user's operation against a `TeamPolicySnapshot`
  the test hand-builds with `indexstore.Canonical*Record`;
- the epoch recipient set is a literal the test chose.

A hand-built snapshot cannot fail — it says what the test said. That is the same
stubbed-context blindness that hid the member-scan and facts-digest defects in
Phase 2, and it is the reason this journey exists.

**Every claim below is asserted against state the real indexer derived, through
the real reducers, from real signed events.** The binding is read back from the
projection. The grant is folded by the security reducer. The admission is the
real `teampolicy` resolver and the real `taskfabric` seam. The epoch recipient
set is derived by `teampolicy.RecipientsFromSnapshot`.

## The eight claims

| # | Claim | Proven by |
|---|---|---|
| 1 | SCIM provision creates a **pending intent** and no grants | No change prepared, no grant in the projection, and reconciling again still produces none. An IdP has stated an intention, not an authorization; inventing a pubkey here would be the whole vulnerability |
| 2 | OIDC login + pubkey challenge, verified as a **dual proof** | Real discovery, real JWKS, real RS256, real PKCE. Two independent facts must hold: the IdP asserts the subject, and the pubkey holder signs a challenge naming that subject hash |
| 3 | The binding materializes as a **signed** identity/bind operation | Read from the projection: bind action, proven pubkey, complete evidence, and `Author` equal to the identity authority — which only ever signs through the NIP-46 seam |
| 4 | Grants materialize **automatically to the proven pubkey** | Nothing restates the key; the daemon resolves it from the binding projection. The folded grant carries guest role and exactly the mapped project scope, and no grant exists for any unproven principal |
| 5 | The user signs an operation the coordinator **admits** | Real resolver over the real projection, plus the ceiling: the same signature outside the granted project is refused |
| 6 | SCIM deactivate materializes **revocation + epoch rotation** | Grant no longer active, projected epoch advanced, and the coordinator now refuses what it admitted a moment earlier under the same signature |
| 7 | **jfn reused**: a removed member cannot open the next epoch | The recipient set is derived from the projection, the removed member is absent from it, the attempt is made and fails, and the retained member opens it normally |
| 8 | SCIM reflects **materialized** state, never an ACK | Asserted over the wire at every step: pending → bound/pending → bound/provisioned → bound/deprovisioned |

## Plus

| Property | Proven by |
|---|---|
| Restart mid-provision resumes **byte-identically** | The publication fails, the artifact is journaled, the daemon is destroyed and rebuilt from disk, and the resumed bytes are compared with `bytes.Equal`. Equivalence is not enough: a rebuilt operation would be a second authorization the coordinator could not tell from a retry |
| A token replayed for a **different pubkey** refuses | The victim's genuine token is presented under another flow's nonce and rejected; the projected binding still names the victim's key; and a challenge signed by a key other than the one being bound is refused at the daemon boundary |
| A guest-mapped SCIM group produces **guest-scoped visibility** | The cu2 item-4 matrix, cross-checked behaviourally through the real coordinator seam — see below |

## The guest matrix cross-check, and the layer it belongs at

`internal/taskfabric.TestGuestRoleIsClosedToExplicitTaskProjectReadsAndComments`
asserts the matrix at the **registry** level: which methods admit a guest.

This journey cross-checks it **behaviourally**, for a real guest whose grant was
materialized from the signed SCIM group mapping, through
`taskfabric.Handler.AuthorizeMethod`. The surface list is derived from the
shipped registry rather than retyped, so the two cannot drift.

The layer matters and was got wrong first. `teampolicy` answers *which grant,
which roles, which scopes*; `taskfabric` applies the method registry's role gate.
A cross-check written against the resolver reads a scope decision as a
capability decision and reports leaks that are not there.

**Enumeration is contained by narrowing, not by refusal.** `project/list` IS
admitted to guests, deliberately: a guest gets an answer filtered to its grant
rather than an error. So the journey asserts the narrowing is present — the
authorization the coordinator returns must carry the project scopes that drive
it, because a listing authorized with an empty scope set would be an unfiltered
enumeration — and that a repository-wide question is refused outright.

## Declared boundary

The production adapters (`identityDaemonPublisher`, `manifestSCIMProvisioner`)
live in `cmd/manifest`, which is `package main` and cannot be imported. This
journey therefore supplies its own. They are not a second copy of the decision
logic — the daemon is the real one — but they do build the signed events the
shipped adapters build, with the same builders and payloads.

**What that costs:** the lines in `cmd/manifest` that wrap a signed operation in
the ContextVM transport envelope are not exercised here. They are exercised in
`internal/taskfabric`'s restart and gift-wrap suites and in the live tier.

`TestTheAdapterBoundaryIsNoWiderThanDeclared` pins this. It parses both sides and
compares the signed-event builders each calls, with `BuildMutationCommand` as the
single enumerated exception. A shipped adapter that grew a new signed family
fails the journey rather than silently shrinking what it covers — and an
exception that stops being needed must be removed rather than left as a
permanent hole.

**Follow-up:** extracting those adapters into an importable package would remove
the boundary entirely. It is deliberately not done here: a multi-file refactor of
the CLI's security-event construction is exactly the change this journey could
not see itself break, and it belongs in its own review.

## Other stubs, and what they cost

- **The indexer's authorizer admits every family this walk publishes.** Who may
  sign an identity binding, an authority, or a grant is decided in
  `internal/coordination` and proven adversarially there. Admitting every event
  keeps "who signed it" separate from the question this journey is about, which
  is what the resulting projected state then permits. This is the same bounded
  stub the Phase 2 team walk uses.
- **The IdP authenticates nobody.** There is no password and no consent screen.
  Everything the daemon actually verifies — discovery, JWKS, RS256, nonce, PKCE
  — is genuine, and the fake would fail those checks if it cut a corner.
