# V3 coordination contract (frozen Phase 0)

Status: **frozen for Phase 0**. Changes to the event shapes, authority rules,
claim ordering, ACK meaning, or recovery invariants in this document require a
new protocol/contract revision and migration plan. This contract composes with
the frozen [V3 materializer](./v3-materializer-contract.md),
[V3 indexer/storage](./v3-indexer-storage-contract.md), and
[dual-write runtime](./dual-write-runtime-contract.md) contracts.

## Scope

Phase 0 coordinates only task claims and releases. It does not define a general
workflow policy engine, threshold authorities, leader election, or shared-key
multi-process exclusion. Exactly-one confirmation assumes every claim for a
coordinated repository reaches the single active policy authority instance.

## Policy evidence and trust

Repository policy is a typed `RepositoryPolicy` payload in the generic kind
30910 collaboration entity. Its repository scope is a canonical kind-30617
address. A usable policy event must:

- have the exact policy entity `d`, repository `a`, and policy topic tags;
- have a valid event ID and signature;
- be signed by the repository owner (the owner component of the address);
- pass strict schema decoding with sorted, unique canonical pubkeys; and
- declare either `coordinated` with at least one authority or `eventual` with no
  authorities.

Current-policy resolution queries every configured policy relay independently.
If any current query fails, the result is unresolved; an older permissive event
must not become an allow. Exact immutable revisions may be used when their
signed event is available from any relay and are cached without expiry. Local
ACLs are a deny/identity overlay only and cannot add on-Nostr authority.

Every operation and checkpoint pins both the policy coordinate and exact policy
event ID. Once a mutation bundle is persisted, recovery uses that stored
revision and the stored immutable authorization decisions. It never re-resolves
current policy and changes an in-flight command. New commands resolve current
policy after the cache TTL and therefore observe authority additions, changes,
or removal. Historical grants remain replayable under their formerly valid
pinned revision.

## Coordinated claim transaction

`task/claim`, canonical `queue/claim-next`, and compatibility alias
`queue/dequeue` enter the same method-registry handler and coordinator seam. The
coordinator locks resources in this order:

1. repository coordination lock;
2. queue lock, when claim-next is used;
3. selected task lock.

The callback sees one exact queue/task/materializer snapshot. A successful
claim-next derives both its queue lease projection and task grant from that
snapshot; there is no independent queue reservation followed by a task claim.

A new coordinated claim bundle contains, in causal order:

1. `claim/request` kind-1900 operation;
2. `claim/grant` kind-1900 operation signed by a declared authority;
3. the lifecycle compatibility operation used by the existing task contract;
4. the V3 checkpoint;
5. the kind-30900 V2 compatibility projection; and
6. for claim-next, the queue projection carrying the identical lease tuple.

The grant identifies the task and carries worker, lease ID, expiration,
request-event reference, and the pre-request frontier. Lease IDs are
deterministic over the pinned policy revision, repository, task, worker, and
request event. A lease is active only while `now < expires_at`. At the exact
expiration boundary a re-grant first emits an explicit release of the old lease,
then a new request and grant. Explicit release is allowed only to the lease
worker or a coordinator declared by the current policy.

## Race, conflict, and idempotency semantics

Grant issuance is serialized per repository. For equal command timestamps,
event IDs provide the stable tie-break where ordering is required. Racing direct
and queue claims for the same task share the same active-grant check.

Exactly one contender receives `confirmed=true`, `claim_status="confirmed"`, a
lease ID, grant event ID, expiration, and grant frontier. Every loser receives a
structured `active_claim` conflict naming that same worker, lease ID, grant event
ID, and expiration. Re-delivery of one command identity returns the same stored
bundle and ACK. It must not sign or publish a second grant event.

## Publication and crash recovery

The complete signed bundle is journaled before publication. Publication then
follows the frozen order:

`operations -> materializer apply -> checkpoint -> V2 projection -> queue auxiliary -> ACK`

The outbox records receipts per `(bundle, stage, ordinal, event ID, relay)` and
restarts at the first missing receipt. A request or grant already acknowledged
by a relay is not sent to that relay again. A crash after request quorum, after
grant quorum, before checkpoint, or before ACK resumes the same event IDs from
the journal/outbox. No partial bundle is acknowledged. The ACK is cached before
publication, so response loss followed by replay returns the exact signed ACK.

A successful ACK preserves every legacy V2 field and additively includes the
Part-A proof fields (`operation_id`, `operation_ids`, `v3_revision`,
`compatibility_revision`, and `frontier`) plus coordination proof
(`confirmed`, `claim_status`, `worker`, `lease_id`, `lease_expires_at`,
`request_event_id`, `grant_event_id`, and `grant_frontier`). The parsed V2 event,
`ProjectV3ToV2` of the acknowledged checkpoint, and legacy ACK fields must be
equivalent.

## Eventual mode

Eventual repositories emit only `claim/request`. They never emit
`claim/grant`, a queue lease reservation, a safe V2 assignee, or
`confirmed=true`. Every result is explicitly
`claim_status="unsafe_until_confirmed"` and carries the current candidate
request/worker. Given the same request set, all arrival permutations select the
same greatest `(created_at,event_id)` candidate and produce byte-equivalent
checkpoint and claim-stream output. An eventual candidate is not exclusive and
may change after partition healing.

Missing or unverifiable policy is **unresolved**, not eventual. No request or
other bundle event is published when current-policy resolution is unresolved.

## Operator invariants

Before failover or policy-authority rotation, fence the old active coordinator,
then require `manifest outbox status`, `bundles`, and `journal` to show no
unexplained pending claim bundle. A pending bundle keeps its old pinned policy
meaning and must be completed or explicitly reconciled before the new authority
accepts claims. Never delete a quorate grant to roll back; restore the matching
journal, outbox receipts, exact materializer state, and policy evidence as one
generation.

Phase 0 acceptance is:

- three workers racing through direct, queue, and mixed registry paths produce
  exactly one confirmed grant and two conflicts naming it;
- restart at request and grant boundaries produces no second grant;
- an expired lease can be explicitly released and re-granted;
- policy additions/changes/removal affect only new commands while pinned history
  remains replayable; and
- eventual-mode permutations converge without manufacturing safe V2 claim state.

## Deferred work

Threshold authorities, election, cross-host coordinator exclusion, revocation
chains, delegated roles, clock-skew policy, and indexed read-path claim exposure
are intentionally deferred beyond this frozen Phase 0 contract.
