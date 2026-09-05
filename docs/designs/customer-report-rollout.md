# Customer/SLA report rollout

## Reports are derivations

`manifest.customer-report.v1` is a derived shape, not an entity: nothing is
published, nothing is stored, no dashboard table exists to drift. A report is
recomputed from retained canonical history on demand, cites the evidence
frontier its numbers were read at, and any reader replaying the same signed
events at the same frontier recomputes byte-identical facts. The whole item
follows the cycle close-facts discipline (§5.3.3) with the same three
commitments: per-fact frontier pins, a facts digest over the canonical facts
and every aggregate, and a verifier that recomputes before it compares.

## Revision pinning — honestly stated

Attainment is judged against the sla-policy revision **in force when each
request's clock started**: the latest retained revision signed at or before
the clock-bearing submission instant, under the same `(created_at, event_id)`
order every replaceable winner uses. Today's policy is never applied
backwards, and a policy signed after a clock started never judges it — a
request submitted before any policy existed has `no-target` clocks, not
retroactive ones. This is possible precisely because revisions are retained
history, not just a current projection.

Tier attribution has the same shape: the current projection decides WHICH
customer owns a request (its links, first unarchived customer by coordinate
order — the same determinism the routing planner uses), while the retained
revision history decides WHAT tier it had **at the admission cut** — the
latest customer revision signed at or before submission, falling back to the
customer's root revision when the whole customer was created later. A
mid-window tier change never rewrites the attribution of requests that
arrived under the old tier.

## Attainment semantics

Clocks are evaluated at the window end — an explicit instant, so the report
is a pure function of corpus and question. Per clock:

- **attained** — satisfied at a signed instant at or before the target;
- **breached** — the target passed unanswered, or was answered late (the
  late-answer-still-breaches rule, identical to the breach alerts);
- **open** — unexpired and unanswered: neither attained nor breached;
- **withdrawn** — counted in its own bucket, never as attainment success;
- **no-target** — no revision in force declared a target for the tier;
  excluded from attainment denominators.

Satisfaction instants are derived exactly as n75 and the breach worker derive
them: applied decisions only, the frozen qualifying operation sets
(withdrawal satisfies both clocks), measured against the revision whose clock
is running, earliest `(created_at, event_id)` first.

## Honest evidence

Per-relay coverage is consulted first (`AggregateCoverage` over coverage rows
and open gaps). Anything short of proven completeness flips the report to
`bounded_incomplete` with every reason named — the gap's relay and ID, an
unsettled request's coordinate — never a silently smaller number.

The facts digest covers the canonical request facts, the per-customer,
per-tier, and total aggregates, the window, and the evidence frontier. Three
things are deliberately outside it: `evidence_generation` (the jfn rule — a
generation identifier is workspace-local and no two workspaces ever share
one), the completeness statement (relay coverage is this workspace's
operational state, and two honest derivers of one corpus must agree on the
digest even when their relay health differs), and the digest field itself.
`VerifyCustomerReportFacts` mirrors `VerifyCloseFacts`: frontier equality,
then the submitted digest recomputed over the carried facts (an inflated
aggregate or stripped fact list cannot travel under an honest digest), then
digest equality against the local derivation.
