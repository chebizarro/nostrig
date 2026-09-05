# Per-tier SLA policies and breach alerts rollout

## Wire contract

`manifest.sla-policy.v1` is a repository-wide signed table mapping customer
tiers to SLA targets, under the existing kind `30910` with `d` value
`sla-policy:<encoded-repository-coordinate>:current` — one replaceable lineage
per repository, exactly like conversation-origins. Each entry is
`{tier, response_seconds, resolution_seconds}`: at most 32 tiers, canonical
lowercase tier identifiers matching the customer-tier discipline, targets
between one second and ten years, resolution never shorter than response,
sorted and deduplicated. No new Nostr kind is introduced.

**Calendar seconds only.** A v1 target is elapsed wall-clock time from the
clock-bearing intake revision's signed instant. Business-hours windows,
working calendars, and time zones are deliberately inexpressible: a deadline
whose meaning depends on a calendar would make two honest derivers disagree
unless the calendar itself were signed state. That extension therefore
requires a NEW schema name (for example `manifest.sla-policy-business-hours.v1`)
under the frozen-rules discipline — never new fields on this schema.

**Authority.** The repository owner or a granted administrator signs the
table (`sla/policy-set` registry method, admin roles). Unlike
conversation-origins there is no protocol-level signer pin, because a grant
question is the coordinator's and indexer's to answer, not the validator's;
the indexer re-authorizes every revision fail-closed through
`SLAPolicyAuthorizer` during ingest and replay. A missing tier means no
customer SLA — nothing inherits a default. An absent table denies scheduling.

## Timer source v2

Customer-tier deadlines travel through the existing durable timer machinery
(`timer_scheduler` + SQLite lease sidecar) as a **new versioned timer fact**:
`manifest.notification-timer-source.v2` with its own framing domain
(`manifest.notification-timer-source-id.v2`). The frozen v1 identity bytes and
timer IDs never move — a v1 source refuses customer-tier fields, a v2 source
refuses intake-configuration fields, and the two digest families can never
collide.

A v2 identity pins: the intake coordinate and retained revision, the
sla-policy revision, the customer coordinate and revision, the tier, the
deadline kind (response|resolution), the threshold (breach|approaching), and
the absolute deadline instant. Because every one of those is identity, a
policy revision change, tier change, customer revision change, or link change
yields different timer IDs — and the scheduler's complete-snapshot
reconciliation then cancels the superseded timers by key (including ones
already due but unclaimed) and schedules the corrected set. Nothing is ever
orphaned and no superseded clock can fire; the end-to-end test proves a due
breach under the old tier cancels instead of firing.

The approaching threshold is frozen at 80% (`NotificationTimerApproachingPercentV1`);
`CustomerSLATimerDeadlineAt` is the single deadline function every honest
deriver shares. A different percentage is a new derivation vocabulary, not a
knob.

## Derivation and idempotency

The four rules — `customer-sla-{response,resolution}-{breached,approaching}` —
live in a new evaluator revision `manifest.notification-rules.v3` with a new
source type `customer-sla-timer`, keeping the V1 and V2 vocabularies and
their rule revisions frozen. The V3 pins add `sla_policy_event_id`,
`customer_event_id`, `tier`, and `threshold`, required for exactly these rules
and forbidden for every other. The rule revision digests the pins, so
**rule_revision commits to the policy revision, the tier, and the threshold**;
the frozen four-field idempotency key (recipient, source_event_id,
rule_revision, channel) is unchanged, and `source_event_id` remains the real
retained intake request event — a timer identity is never disguised as an
event ID. A mid-clock policy or tier change therefore produces an honestly
separate alert stream with keys that cannot collide with the old one, while
the old stream's unfired timers are cancelled by reconciliation: exactly one
correct stream results.

Satisfaction is not re-invented: the worker derives responded/resolved
instants from the same signed triage decisions n75 credits — the frozen
qualifying operation sets (`IntakeSLAResponseOperations` /
`IntakeSLAResolutionOperations`, withdrawal satisfies both), restricted to
applied decisions at or after the clock-bearing revision's instant, earliest
`(created_at, event_id)` first — and gates every accusation on n75's settled
flag. Breach mirrors n75's frozen rule (nothing is missed until the deadline
passes; a late answer is a breach answering does not erase); approaching
fires only while the clock is entirely unanswered. No materializer or intake
fold changed: the derivation reads indexed evidence and recomputes at
scheduling time and at claim time, and every relevant materialization
(customer link, tier, policy revision, satisfaction, withdrawal, admission
change) re-evaluates through the next reconciliation snapshot.

Delivery is unchanged: candidates flow through the same idempotent submitter,
inbox channel, and webhook/Slack adapter queue as every other notification.
