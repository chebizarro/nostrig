# Operational metrics and abuse budgets

Status: landed (nostrig-9s6k, Phase 3 operational hardening workstream nostrig-3j4).

Two things ship here that look similar and are opposites. Metrics are
**operational telemetry that is never authority**. Abuse budgets are **signed
authority that is never telemetry**. Keeping them apart is the whole design.

## 1. Metrics are never Manifest authority

Nothing signed depends on any metric, and no metric is read to make a decision.
The dependency is one-way by construction: `internal/metrics` imports nothing
from the authority path, and the packages that report into it never read a value
back. That is what makes it safe for the package to be deliberately lossy — a
collapsed label or a dropped series costs an operator a graph, never a decision.

The one place this could have leaked is the abuse budget, which *does* refuse
work. It reads the signed ceiling and the local token bucket; it never reads a
counter. `Guard.observe` is a one-way callback.

### Prometheus, not OpenTelemetry

Chosen for three reasons, in order of weight:

1. **It is already the format here.** The coordinator has served
   `text/plain; version=0.0.4` from `/metrics` since the automation daemon
   landed. Matching it means one scrape config, not two, and no migration for
   anything already pointed at the endpoint.
2. **No new dependency.** The existing exporter is hand-rendered with no client
   library. OpenTelemetry would add a module and an SDK lifecycle to a repo that
   already cannot be `go install`ed from a public proxy because of a private
   dependency.
3. **Pull fits the process.** OTel's value is push to a collector; this is a
   long-lived process an operator scrapes. Adding a push pipeline would add a
   failure mode (collector unreachable) to a subsystem whose entire job is to
   report failure modes.

The exported prefix stays `nostrig_` even though the binary is now `manifest`.
Renaming a scraped metric silently breaks every dashboard and alert built on it;
the Go module path was kept unchanged for the same reason.

## 2. Bounded cardinality is a security property

A Prometheus series is created per distinct label tuple and lives until the
process exits. An unbounded label is therefore a remote memory-exhaustion
primitive wearing an observability costume — and the labels that matter here are
attacker-reachable in more places than they look: a relay URL comes off the
wire, a rejection reason comes from a relay, a grant identity comes from whoever
installed an app.

Every dimension is bounded in exactly one of two ways, and there is no third:

| Mode | Used for | Behaviour |
| --- | --- | --- |
| `Closed(values…)` | values this codebase defines: states, reasons, resolutions, outcomes, budget operations | anything else becomes `other` |
| `Capped(n)` | values an operator legitimately controls with no compile-time list: repositories, relays, grants | first *n* distinct kept, rest become `other` |

**Collapsing is never silent.** `nostrig_metric_label_overflow_total{metric,label}`
counts it, so an operator reading `other` knows it is a bucket rather than a
value. Its own labels are compile-time constants, so it cannot itself grow.

`TestRogueLabelCannotExplodeSeries` writes 30 000 hostile label tuples and
asserts the series count stays bounded and that no invented value reaches the
exposition. `TestAuditReasonCannotExplodeSeriesThroughTheEndpoint` does the same
through the *real* audit sink, because a bound that only holds in a unit test is
a bound on the unit test.

### Two vocabularies, duplicated on purpose

`internal/metrics` restates the resolution and relay-state vocabularies as
string literals rather than importing `indexstore` and `internal/nostr`.
Importing them would invert the dependency that keeps telemetry out of the
authority path. `TestMetricVocabulariesAgreeWithTheirOwners` asserts the copies
match, in both directions and by count, so drift fails a build rather than a
dashboard.

The coverage-reason label set is deliberately the **scan-and-authorization
subset**, not every `ReasonCode` in the package. A label vocabulary is a
cardinality budget; spending it on dozens of family-specific succession and
identity reasons that no operational dashboard groups by would crowd out the
ones that explain why work is being refused.

### Sampled, not instrumented

`nostrig_relay_state_seconds_total` is sampled on the monitor tick that already
runs, not instrumented inside the relay health machine's transitions. Pushing
telemetry into the path that decides whether to attempt a relay would put a
metric on the wrong side of the authority boundary. A sample is accurate to the
probe interval, which is what a graph resolves to anyway.

### Endpoint exposure

`ValidateObservabilityListen` refuses a non-loopback bind without
`--observability-allow-external`, matching the established webhook listener
discipline. The empty host (`:8080`) is treated as external, because it is the
spelling an operator is least likely to read as "publicly reachable". The
endpoint's contents are redacted, but they still describe a repository's shape —
relay identities, queue depths, denial rates — to anyone who can reach the port.

## 3. Abuse budgets are signed, and why

`internal/api/graphql/ratelimit.go` carries a DECISION comment concluding that
per-installation API rate limits are **operational configuration, not signed
state**, on three tests. The abuse budget is the other side of each one, and the
existing comment anticipated it exactly:

> If a future revision needs PER-APP limits that a repository owner sets and
> every coordinator must honour, that is a different claim — it *grants* an app
> more than the default — and it belongs in signed state under a new schema name.

| Test from the API decision | Per-installation limit | Abuse budget |
| --- | --- | --- |
| Whose capacity does it describe? | this service's | the repository's, honoured identically by every coordinator |
| What moves it? | capacity planning | the owner's policy about expensive operations |
| Can it grant? | no — it only refuses | **yes** — raising a ceiling above the built-in behaviour grants capacity, and a grant is what signed state exists to make verifiable |

The third row settles it, so the budget is signed.

### A new entity, not a field on `RepositoryPolicy`

`RepositoryPolicy` was the tempting host: it is already owner-signed, already
pinned by every operation, already carries operational ceilings
(`MaxLeaseSeconds`). It was rejected on blast radius.

`DecodeRepositoryPolicy` uses `DisallowUnknownFields`. Adding a field means any
binary that predates it **refuses the policy entirely**, and a repository whose
policy will not decode is a repository nothing can authorize. Publishing a *rate
limit* would therefore be able to make a repository unauthorizable for every
not-yet-upgraded coordinator. A separate entity degrades to "budgets are not
enforced by that build", which is the correct failure for an operational
ceiling.

Two further reasons: a budget change would otherwise force a new pinned policy
revision behind every subsequent operation, dragging replay and archive weight
behind a capacity decision; and every recent owner-signed per-repository setting
(sla-policy, routing-rules, intake-configuration) is already its own entity for
these reasons.

**No new Nostr kind.** `manifest.abuse-budget.v1` is a kind-30910 collaboration
entity, the established extension mechanism — the same one cycle, saved-view,
dashboard and app-registration used.

### Owner-only, deliberately narrower than sla-policy

`DecideAbuseBudget` has no grant path at all, where `DecideSLAPolicy` admits a
delegated administrator. The budget bounds how often the repository's most
expensive operations may run — including the rebuild and verification an
administrator reaches for while investigating an incident. A limit its subjects
can raise is not a limit. `TestAbuseBudgetIsOwnerOnly` asserts the *absence* of
that path, because absences are what quietly grow back.

### Frozen maxima

`MaxAbuseBudgetPerHour` and `MaxAbuseBudgetBurst` cap any signed budget. A
ceiling is only protection if it cannot be removed by the same signature that
sets it: an owner key that leaks must not be able to publish an unbounded budget
and switch enforcement off. The worst a leaked key achieves is a ceiling this
build still refuses to exceed.

### Absent means unlimited

An operation with no declared ceiling is **not enforced**, and `Decision.Enforced`
reports that separately from `Allowed`. Inventing a default would start refusing
work operators do today, on nobody's signature. A budget is opt-in protection,
and its absence is the statement that the owner has not asked for any.

## 4. Ceiling signed, spend local

The ceiling is signed state; the token bucket is a local file beside the outbox.
They answer different questions with different truth conditions:

- *"How often may this repository be rebuilt?"* — a shared fact two coordinators
  must agree on. Disagreement is a bug.
- *"How many rebuilds has this machine run in the last hour?"* — a local fact two
  coordinators are **expected** to disagree about, because they ran different
  work.

Signing the spend would need a consensus round per expensive operation; deriving
the ceiling locally would let any operator opt out of the owner's limit.

The bucket is deliberately **not** in the index: it is not a projection of
anything signed, and a generation-scoped table would let an ordinary rebuild
silently refund every token the machine had spent.

Spending is a locked read-modify-write (`BucketStore.Update`) holding the flock
across the read, the arithmetic and the write. Doing the read and write under
separate locks would let two processes each observe the same remaining token and
each spend it. `TestConcurrentGuardsCannotDoubleSpendOneToken` runs eight guards
over one document and asserts exactly `burst` spends succeed.

A ceiling change **clamps rather than refills**: narrowing takes effect
immediately, and widening does not retroactively refund spending already done
under the old ceiling.

## 5. Enforcement points

Checked before any work, so a refusal leaves nothing half-done:

| Operation | Entry point |
| --- | --- |
| `backup-create` | `manifest backup create`, before the refresh, the scan, or the archive file |
| `index-rebuild` | `history.DiffActiveWithRelay`, before the local snapshot, the transient index, or any relay query |
| `epoch-rotation` | vocabulary declared; `grant/rotate-key` is the enforcement point |
| `index-verify-deep` | vocabulary declared; enforcement lands with the verification workstream |

Argument validation runs **before** the budget check: a malformed request that
was never going to run must not spend a caller's allowance.

The **incremental rebuild that an ordinary `manifest sync` performs is
deliberately not budgeted.** Budgeting it would convert routine synchronisation
into a refusal, which is not abuse protection — it is an outage with a policy
document attached. Only explicit, operator-invoked whole-corpus work is bounded.

Publishing a budget is itself not budgeted: a ceiling that could rate-limit its
own replacement would let an owner who set a limit too low lock themselves out
of raising it.

A refusal names the operation, the exact signed ceiling, the budget revision
that set it, the repository, and a retry-after. "Rate limited" without a number
is not actionable.

## 6. Interfaces

- `manifest abuse-budget set <file|->` — owner-signed publication through
  `abuse-budget/set` (owner-only `AllowedRoles`, independently re-authorized by
  the indexer on every retained revision).
- `manifest abuse-budget show [--buckets]` — the signed ceiling, and with
  `--buckets` this machine's local spend, reported as separate labelled things
  because they are different kinds of fact.
- `abuse-budget/get` — the read method.
- Metrics endpoint address stays local, unsigned configuration
  (`--observability-addr`), because it genuinely is this service's property.

## 7. What this does not do

- No metric influences any authorization, projection, coverage qualification, or
  refusal.
- No budget grants anything; passing a check does not authorize an operation.
- Per-installation API rate limits are unchanged and remain operator
  configuration.
- Relay state durations are sampled, not exact, and say so.
