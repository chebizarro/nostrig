# Routing rules rollout

## Wire contract

`manifest.routing-rule.v1` is a repository-wide signed ORDERED routing table
under the existing kind `30910`, one replaceable lineage per repository
(`routing-rules:<encoded-repository-coordinate>:current`), owner-or-admin
signed exactly like the sla-policy table. No new Nostr kind is introduced.

Each rule is `{id, disabled?, match, route}` with a deliberately small,
closed match vocabulary — customer directory ID, customer tier, intake
source — every present field must hold (AND), and an empty match is the
catch-all. **First-match-wins in authored order**: canonicalization preserves
rule order exactly because reordering would change what the table says. A
disabled rule is skipped entirely and never consumes a match. At most 64
rules, unique IDs.

## Route targets and the frozen queue vocabulary

The applied wire operation is always the EXISTING certified `triage/route`
queue decision. This item does not extend `IntakeRouteTargetTypeV1`: that
vocabulary is deliberately queue-only ("only a queue exists in this
revision"), the intake fold is certified against the web reducer corpus, and
smuggling a team or principal into it would change what the two languages
must agree on. Instead, each rule's route names the queue **and binds the
queue's owner as signed state**: `owner_type: team|principal` with a
repository-anchored team coordinate or a triager public key. The binding is
what "routed to the platform team" means; the wire stays frozen. The rule
also states the route reason from the frozen route-valid subset
(out-of-scope, capacity, owned-elsewhere; defaulting to owned-elsewhere).

## The applying principal

Routing is applied by the **established development-automation principal**,
not a new actor. That runtime already has everything a routing robot must
have and that we refuse to duplicate: the exact-artifact journal (signed
bytes retained and republished byte-for-byte across restarts),
ACK≠materialization reconciliation with exact-result verification, the
closed suppression vocabulary, and grant-scoped NIP-46 signing where the
configured grant must admit the exact method and repository. A second
granted robot would be a second identity to audit with no new power. The
route is an ordinary caller-signed `triage/route` operation carrying the
automation grant reference — never a silent state mutation.

The planner (`routing` digest planner) consumes observations from a local
index source that emits one observation per admitted, undecided,
customer-linked request. The observation digest is the composite revision of
everything routing may lawfully depend on: routing-table revision, request
current and disposition revisions, decision state, and every linked customer
revision. Any of them moving re-evaluates; nothing else does. The pure
decision (`PlanIntakeRouting`) yields exactly one planned action or one
stable suppression:

- `routing-evidence-incomplete` (retryable), `routing-request-ineligible`,
  `routing-already-decided`, `routing-customer-unlinked`,
  `routing-no-rule-match`, `routing-target-invalid`, and the existing
  `grant-ineligible`.

Target validity is checked against projections at plan time: a team target
must exist in the team projection; a principal target must hold an active
role grant. Multiple linked customers resolve to the first unarchived
customer by coordinate order (documented determinism).

## Idempotency and races

The action key digests exactly the frozen tuple: routing-rules revision,
request coordinate, request current revision, admission (disposition)
revision, and customer revision. A rule change, customer change, or
admission change is a different question with a different key and is
re-evaluated; an unchanged tuple is already answered. A manual route wins by
ordinary signed-operation rules: once it folds, the request leaves the
source's question set and the planner suppresses `routing-already-decided`;
if two routes truly race in flight, both are ordinary pinned triage
decisions and the intake fold's dominance decides — the loser's exact-result
verification reports the conflict instead of pretending it won. The planner
never cancels or rewrites anything silently.

The decision event itself is built and signed inside the CommandSubmitter —
the runtime's only signing seam — from the planner's exact pins (intake
revision, queue, reason, frontier digest); `manifest routing test --request`
answers the identical question through the identical shared loader and
signs nothing.
