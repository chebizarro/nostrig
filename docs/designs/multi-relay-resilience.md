# Multi-relay resilience and failover discipline

Status: landed (nostrig-yvad, Phase 3 operational hardening workstream nostrig-3j4).

## 1. Failover is a policy name, never an authority claim

This is the load-bearing sentence of the whole workstream.

Skipping relay A and reading relay B changes which sockets this process opens.
It does not change:

- what any principal signed,
- which events exist,
- how any event is authorized,
- what the materializer folds them into,
- what any projection says.

A relay is a cache of signed events. A pool with different membership answers
the same questions with **different completeness**, never with different facts.
There is no quorum of relays that can make an unauthorized event authorized,
and no number of acknowledgements that means anything about content: an
acknowledgement says a relay stored bytes.

Two mechanisms in this workstream could have violated that, and both are built
so they cannot:

- A **circuit breaker** could have manufactured completeness by making a
  withheld relay invisible. It does not: a withheld scan returns the same
  `RelayUnreachableError` a refused connection returns, so the coverage row and
  the open gap the index records are byte-for-byte the ones an outage records.
  `TestWithheldScanRecordsTheSameGapAnOutageWould` holds that.
- **At-least-one-ACK-is-published** could have been read as "the pool agrees".
  It is not: `Published` and `QuorumReached` are separate fields, and the report
  names exactly which relays acknowledged.

## 2. Per-relay state machine

`internal/nostr.PoolHealth`. The closed vocabulary is
`connected | degraded | failed`, and **every state is reported with a reason**.

There is deliberately no boolean. "healthy" cannot be true or false, because the
failures that matter are not each other's opposite: a relay that answered part
of a query is not unreachable, and a relay nobody has tried is not working. The
old `RelayCircuitSnapshot{Open bool}` was exactly that lie; `Open` survives as a
derived field for existing observability consumers, with `State` and `Reason`
beside it.

| State | Admitted? | Means |
| --- | --- | --- |
| `connected` | yes | proved something recently, nothing outstanding contradicts it |
| `degraded` | yes | qualified evidence: never observed, answered incompletely, failed recently without tripping, or half-open |
| `failed` | **no** | breaker open; attempts withheld until `RetryAfter` |

Reasons: `proven`, `never_observed`, `connect_refused`, `subscribe_refused`,
`stream_lost`, `closed_by_relay`, `truncated`, `timeout`, `publish_rejected`,
`circuit_open`, `recovering`.

`never_observed` matters: a fresh pool reports every relay as degraded, not
connected. A snapshot listing only relays with recorded trouble would read as
"no problems" when it means "no evidence".

### Time decay, not a counter

Failure evidence accumulates at +1 per failure and **decays exponentially**,
halving every `DecayHalfLife`. An outage an hour ago stops being an argument
against a relay that has worked since, without pretending it never happened.

A success **dampens** the accumulated weight (×0.5) rather than erasing it. The
previous breaker deleted the record on any success, which is precisely how a
flapping relay — fail, fail, succeed, fail — reported as pristine. A zero
`SuccessDamping` is corrected to the default rather than honoured, because the
zero value of a field must not silently reinstate the bug the field exists to
fix.

A **truncation is a partial outcome, not a failure**: the relay answered, within
a bound it stated. It adds doubt (`PartialWeight`) and never counts as a failed
attempt, so a relay paginating exactly as configured cannot trip its own breaker.

### Circuit breaker and jitter

The breaker trips when decayed weight reaches `FailureLimit`, opens for a
cooldown that doubles per trip up to `MaxCooldown`, then **half-opens**: one
probe is admitted, reported as `degraded`/`recovering` — distinct from merely
flaky, because an operator reading it is looking at a half-open circuit.

Jitter is **equal jitter** (`bound/2 + rand·bound/2`), a deliberate divergence
from the browser pool's full jitter. Full jitter is right for a *reconnect
delay*, whose worst case is retrying immediately — merely wasteful. Full jitter
on a *cooldown* would sometimes produce nearly zero, which is not a cooldown.

The weight is **not** reset when the breaker trips. That is what makes repeated
trips escalate: after the cooldown, one proof dampens below the limit and the
relay recovers; one more failure re-trips with a longer cooldown.

### Durability

`RelayHealthStore` persists breaker state as a versioned JSON document under an
advisory file lock, in the same state directory as the outbox
(`relay-health.json` beside `outbox.json`), and `NewReliablePublisher` defaults
to it. A circuit breaker that forgets on restart is not a circuit breaker: a
crash-looping process would hand every tripped relay a clean slate on every
start and hammer an outage exactly as hard as if nothing had ever been learned.
An unknown document version is refused rather than reinterpreted — guessing at a
breaker record is guessing at which relays are safe to hammer.

The publish path and the read path share **one** machine, resolved to one file.
Two independently maintained opinions would let a publish keep hammering a host
a scan had already given up on.

## 3. Publish semantics

`PublicationReport` answers two questions and never collapses them:

- **`Published`** — at least one relay acknowledged. The write exists in the
  network, another peer can read it, and republishing it would be a duplicate
  rather than a new mutation. This is the criterion for *"the write happened"*.
- **`QuorumReached`** — the configured durability target was met. Stricter,
  operator-chosen, about how many independent relays hold the event.

`Published: true, QuorumReached: false` is the honest description of a partially
available pool. The coverage evidence is `AcknowledgedRelays` and
`PendingRelays`: a workspace that has only seen one acknowledgement **says so**
rather than implying pool-wide reach. `QuorumError` states where the write
landed, because "quorum not met" alone cannot distinguish a write that landed
nowhere from one that landed on two of three relays, and those call for
different actions.

The configured quorum default was **not** weakened to one. Changing it would
have relaxed a shipped durability guarantee; adding `Published` answers the
brief's question without touching what any deployment already relies on.

## 4. Read fan-out and coverage aggregation

`Client.FetchManyWithEvidence` returns the events **and** `FetchEvidence`: one
`RelayQueryOutcome` per relay with `Proven`, stage, reason and contribution.
`FetchMany` delegates to it, unchanged for existing callers.

The aggregate result and the coverage evidence are two different answers.
"One relay proved this and the other was never reached" is a usable set of
events *and* an open gap; collapsing it to either half is how a workspace
records completeness it never had. `Complete()` is deliberately strict: a pool
answer is complete only when every relay in the pool proved every filter.

`Proven` means a relay proved **every** filter the fan-out asked it. A relay
that proved three of four has not proven the query.

At the index layer, `indexer.HealthGatedSource` decorates `RelaySource`. It is a
decorator rather than a change to `BackfillStream` because the gate is a policy
about which relays to spend time on, while `BackfillStream` owns what a scan
proved. Keeping them apart is what guarantees the gate cannot invent
completeness.

## 5. The digest-is-cursor rule

Unchanged from cuo.2 and re-asserted here: a disconnect **never mints a new
coverage digest**. `persistSessionCoverage` closes and reopens the `scan-gap:`
keyed by the same `(repository, relay, stream, filter_digest)` cursor identity,
so a flapping relay cannot accumulate a fresh gap per disconnect and strand the
old ones; replacement EOSE closes that same gap.
`TestDisconnectUpdatesTheExistingCoverageDigestRatherThanMintingOne` holds it,
including that recovery closes the gap rather than leaving it open forever.

## 6. Two vocabularies, one bridge

`indexstore.ReasonCode` and `nostr.RelayReason` stay separate, bridged only by
`indexer.HealthReasonForCoverage`.

A **coverage reason** answers "what qualifies this recorded evidence" — a
durable fact about a filter digest that outlives every connection. A **health
reason** answers "what is this host doing to us lately" — a decaying opinion
about a socket. Collapsing them would make a permanent gap in the index decay
away with a breaker, or a recovered relay reopen a gap the evidence had already
closed.

`TestHealthReasonMappingIsTotal` asserts the mapping is total over
`ScanCoverageReasons()` and that no failure reason maps to `proven`;
`TestRelayStageReasonMappingIsTotalAndDistinct` asserts every failure stage maps
to a distinct reason, so a stage added later cannot fall through to a default
meaning something else.

## 7. Go and Web: separate, deliberately

The browser pool (`web/src/domain/relay/pool.ts`, cuo.2) and `PoolHealth` are
**not** unified, and the boundary is:

| | Web `RelayPhase` | Go `RelayState` |
| --- | --- | --- |
| Question | what is this socket doing | should we attempt this relay, on what evidence |
| Values | `idle`/`connecting`/`subscribed`/`backing-off`/`offline`/`stopped` | `connected`/`degraded`/`failed` |
| Lifetime | one long-lived socket | across processes, persisted |
| Driven by | `navigator.onLine`, `setTimeout`, socket events | attempt outcomes |

They are different questions. The web side owns long-lived browser sockets with
a persistent subscription set; the Go side has no long-lived subscription pool
to unify with — it has a bounded request/response fetch (connect, REQ, EOSE,
done) and a durable publish spool. Porting either to the other would mean
inventing a lifecycle neither runtime has.

What **is** unified is the discipline, and it is unified by rule rather than by
shared code: full-jitter reconnect vs equal-jitter cooldown with the reason
stated above; the digest-is-cursor rule; a disconnect marking existing evidence
rather than minting new evidence; and no boolean standing in for a reason.
`RelayHealth.openGapCodes` on the web side and `RelayStatus.Reason` here carry
the same `relay-disconnected`/`stream_lost` distinction.

If a later workstream gives the Go side a long-lived subscription pool, that is
the moment to reconsider: at that point the two would be answering the same
question, and a shared vector corpus (the pattern used for the reducer cores)
would be the way to hold them together.

## 8. What this does not do

- It does not retry on the read path. `HealthGatedSource` withholds and reports;
  scheduling a re-scan belongs to the caller that owns the scan loop.
- It does not probe relays in the background. Health is evidence from attempts
  actually made, never from synthetic traffic.
- It does not change quorum defaults, publish ordering, bundle staging, or any
  authorization decision.
- Metrics are the next workstream's business (nostrig-9s6k) and remain, as
  always, never Manifest authority.
