# Manifest Task Collaboration Protocol

`draft-manifest-task-collaboration-protocol-02`  
Status: Draft for external review  
Protocol version: `2`  
Last updated: 2026-09-04

## Abstract

This document defines the versioned Manifest Task Collaboration Protocol (MTCP), a Nostr protocol for multi-writer task operations, collaboration entities, materialized task checkpoints, and ephemeral presence. MTCP deliberately uses four event kinds, chosen by relay storage behavior rather than business domain. Indexed tags and namespaced `d` values discriminate schemas within those kinds.

The protocol is designed for deterministic replay across relays and clients. Durable task state is an operation DAG. Checkpoints name a causal frontier and are accelerators, not independent sources of truth. Unknown schemas and unknown operations fail closed.

The key words **MUST**, **MUST NOT**, **REQUIRED**, **SHOULD**, **SHOULD NOT**, and **MAY** are to be interpreted as described by BCP 14.

## 1. Scope and non-goals

MTCP specifies:

- the four event kinds and their storage classes;
- versioned JSON content envelopes;
- indexed tag/content agreement;
- durable operation and collaboration-entity vocabularies;
- `TaskCheckpointV3` and ephemeral presence;
- structural limits and fail-closed behavior; and
- causal-frontier and deterministic merge semantics.

MTCP does not define relay authorization, a service API, a UI, or signature algorithms beyond NIP-01. Authorization is derived from valid signatures and the referenced policy, never from kind membership. Relays remain transport; materializers and indexers enforce protocol and policy semantics.

## 2. Kind allocation and collision review

### 2.1 Final draft allocation

| Kind | NIP-01 storage class | Name | Purpose |
|---:|---|---|---|
| `1900` | regular, immutable | `MANIFEST_OPERATION` | All durable task, comment, memory, gate, security, project-health, and notification operations |
| `30910` | parameterized replaceable | `MANIFEST_ENTITY` | Collaboration entities distinguished by namespaced `d` and `t` values |
| `30911` | parameterized replaceable | `MANIFEST_TASK_CHECKPOINT_V3` | Current materialized task state at a causal frontier |
| `20900` | ephemeral | `MANIFEST_PRESENCE` | Presence and frontier hints; never canonical state |

Kinds `30910` and `30911` replace the design's provisional `30901` and `30902`.

### 2.2 Collision review

The review was performed on 2026-08-29 against the requested local sources:

- `/Users/bizarro/Documents/Projects/nips` did not exist. The available local upstream NIPs checkout was `/Users/bizarro/Documents/Dev/nips`, commit `fe7f138`.
- `/Users/bizarro/Documents/Projects/cascadia-nips` was reviewed as the Cascadia convention and allocation source.

| Provisional kind | Upstream NIPs checkout | Cascadia conventions | Decision |
|---:|---|---|---|
| `1900` | no allocation found | no allocation or reservation found | retain `1900` |
| `30901` | no allocation found | **collision**: Cascadia reserves `30900–30909`; its taxonomy explicitly describes `30901` as a possible infrastructure-state split | move to `30910` |
| `30902` | no allocation found | **collision**: same Cascadia reserved range; explicitly described as a possible worker/runtime-state split | move to `30911` |
| `20900` | no allocation found | no allocation or reservation found | retain `20900` |
| `30910`, `30911` | no allocation found | outside Cascadia's `30900–30909` reservation; no allocation found | use as draft alternatives |

The checked upstream registry is a local snapshot, not a global reservation service. Implementations MUST treat all four numbers as draft until the NIP allocation is accepted and MUST collision-check again before public freeze.

Kind `1900` is intentionally below `10000`; immutable operations MUST NOT use `10000–19999`, which NIP-01 treats as replaceable. The addressable kinds are dedicated because collaboration entities and checkpoints have latest-wins relay behavior. Checkpoints have a separate kind because they are the dominant hot query and require independent retention and compaction.

## 3. Common event rules

All content is UTF-8 JSON. Known schema envelopes reject unknown top-level fields. Domain-specific extension data is permitted only inside fields explicitly typed as JSON values or objects.

### 3.1 Common indexed tags

| Tag | Meaning |
|---|---|
| `s` | exact content schema identifier |
| `t` | exact `manifest:<domain-or-entity>` discriminator |
| `o` | exact durable or ephemeral operation discriminator |
| `a` | addressable repository, policy, scope, or target coordinate |
| `d` | parameterized-replaceable key |
| `p` | optional presence recipient |

A protocol event MUST contain exactly one `s` tag equal to `content.schema`. It MUST contain exactly one `t` value beginning `manifest:` and that value MUST agree with the content. Other non-Manifest `t` tags MAY be present.

Where this document requires `o` or `d`, that tag MUST occur exactly once. Indexed `a`, `p`, and checkpoint query-tag values MUST equal the corresponding content sets exactly: no missing, extra, empty, or duplicate values are permitted.

Single-letter `t`, `o`, `s`, `a`, `d`, and `p` tags provide portable generic-tag filters. Multi-character checkpoint query tags are denormalized hints; interoperability and bootstrap MUST NOT depend on relays indexing them. The baseline query profile is `kind + #t + #o + #a` as applicable.

### 3.2 Coordinates and actors

An addressable coordinate has NIP-33 form `<kind>:<64-lowercase-or-uppercase-hex-pubkey>:<non-empty-d>`, with kind in canonical base-10 form in `30000–39999` (no leading zeroes). A repository coordinate MUST use kind `30617`.

The actor is always the outer event signer. Content MUST NOT contain a trusted actor field. The durable operation ID is the outer event `id`; duplicating it inside content would create a hash self-reference and is forbidden.

A policy coordinate uses kind `30910` and canonical `policy:<encoded-repository>:current`; the separate `policy_event_id` pins the immutable policy revision used to validate an operation or checkpoint. Structural validation proves only that these references are well formed; authorization MUST additionally fetch that event and prove that the signer and policy chain are valid.

### 3.3 Namespaced `d` values

Manifest `d` values use exactly three colon-delimited components:

```text
<namespace>:<percent-encoded-scope>:<percent-encoded-id>
```

Scope and ID are encoded byte-for-byte using RFC 3986 unreserved bytes (`ALPHA`, `DIGIT`, `-`, `.`, `_`, `~`); every other byte is `%HH` with uppercase hexadecimal. Empty components, non-canonical escaping, additional unescaped colons, and values over 512 bytes are invalid.

Examples:

```text
project:30617%3A<repo-pubkey>%3Anostrig:manifest-protocol
policy:30617%3A<repo-pubkey>%3Anostrig:current
org:30617%3A<repo-pubkey>%3Anostrig:cascadia
team:30910%3A<owner-pubkey>%3Aorg%3A30617%253A<repo-pubkey>%253Anostrig%3Acascadia:fleet
grant:30910%3A<owner-pubkey>%3Ateam%3A...%3Afleet:<principal-pubkey>
task:30617%3A<repo-pubkey>%3Anostrig:nostrig-b93
```

Organization, team, and grant coordinates nest, so escaping compounds at each level. A grant `d` therefore carries a re-escaped team coordinate, which itself carries a re-escaped organization coordinate. Organization and team IDs are canonical lowercase identifiers of at most 64 bytes for that reason, and a nesting that still exceeds 512 bytes MUST fail closed rather than truncate.

The complete scope coordinate remains in an `a` tag because prefix filtering on `d` is not portable.

## 4. Durable operations: kind 1900

### 4.1 Envelope and tags

Kind `1900` is regular and immutable. Its required tags are:

```text
["s", "manifest.operation.v1"]
["t", "manifest:<domain>"]
["o", "<operation>"]
["a", "<repository-coordinate>"]
["a", "<policy-coordinate>"]
["a", "<target-coordinate>"]  // repeated for every content target
```

The set of all `a` tag values MUST equal `repository + policy + targets` in content, plus `workflow` when the operation pins one.

`workflow` and `workflow_event_id` are additive: operations written before this contract revision carry neither and remain valid. When present they MUST both be present, the operation MUST be in the `task` domain, the coordinate MUST be a `workflow:<scope>:current` entity coordinate anchored in the operation's repository, and the revision MUST be a lowercase event ID. A repository whose pinned policy revision declares `workflow_mode: "required"` refuses a governed task operation that carries no resolvable pin; unresolvable workflow evidence is unresolved, never a silent fallback.

The `manifest.operation.v1` content envelope is:

| Field | Type | Requirement |
|---|---|---|
| `schema` | string | MUST be `manifest.operation.v1` |
| `domain` | enum | REQUIRED; must agree with `t` and `op` |
| `op` | enum | REQUIRED; must agree with `o` |
| `repository` | kind-30617 coordinate | REQUIRED |
| `targets` | addressable coordinate array | optional, maximum 32 |
| `task_id` | string | required for task, comment, and gate domains |
| `policy` | addressable coordinate | REQUIRED; canonical `policy:<repository>:current` entity coordinate |
| `policy_event_id` | event ID | REQUIRED; immutable policy revision used for validation |
| `parents` | sorted unique event-ID array | optional, maximum 256 |
| `base_checkpoint` | kind-30911 coordinate | optional |
| `grant` | event ID | optional security-grant reference |
| `workflow` | kind-30910 coordinate | optional workflow-configuration pin; task domain only |
| `workflow_event_id` | event ID | optional exact workflow revision; set with `workflow` or not at all |
| `field`, `element_id`, `observed_adds` | typed mutation selectors | operation-dependent |
| `edge_id`, `edge` | dependency selectors or record | operation-dependent |
| `value` | JSON value | operation-dependent authoritative value |
| `import` | object | optional deterministic `batch_id`, `source`, and `source_id` |

Domains are `task`, `comment`, `memory`, `gate`, `security`, `project-health`, `notification`, and `triage`. Domain and operation combinations are closed:

| Domain | Operations |
|---|---|
| `task` | `field/set`, `field/clear`, `set/add`, `set/remove`, `dependency/add`, `dependency/remove`, `checkpoint/append`, `lifecycle/transition`, `claim/request`, `claim/grant`, `claim/release`, `review/request`, `review/approve`, `review/reject`, `evidence/attach`, `execution/start`, `execution/update`, `execution/end`, `session/start`, `session/update`, `session/end`, `quality/require`, `quality/respond`, `delete/soft`, `delete/restore`, `delete/purge-marker` |
| `comment` | `comment/append` |
| `memory` | `memory/append` |
| `gate` | `gate/respond` |
| `security` | `security/grant`, `security/revoke`, `security/delegate`, `security/key-rotate`, `security/key-distribute` |
| `project-health` | `project-health/append` |
| `notification` | `notification/deliver` |
| `triage` | `triage/accept`, `triage/decline`, `triage/merge`, `triage/snooze`, `triage/route`, `triage/admission-set`, `triage/withdraw` |
| `retention` | `retention/compact` |

The operation family is the component before `/`. Unknown domains, operations, or domain/operation combinations MUST fail closed.

### 4.2 Operation-family structural rules

- `field/set` requires `field` and `value`.
- `field/clear` requires `field` and forbids `value`.
- `set/add` requires `field`, stable `element_id`, and `value`. The outer event ID is the add dot.
- `set/remove` requires `field`, `element_id`, and a non-empty sorted `observed_adds` list of add event IDs. It cannot remove unseen concurrent additions.
- `dependency/add` requires an `edge` with stable `id`, `source`, `target`, and `type`; `gate_mode` and object `metadata` are optional.
- `dependency/remove` requires `edge_id` and removes only that edge.
- `set/add` and `set/remove` naming `field=project_ids` additionally obey the project membership convention in section 5.2.2: the element ID, the single target, and (on add) the JSON string value are all the same stable project coordinate.
- `project-health/append` carries the closed typed value defined in section 5.2.1 and is validated strictly rather than by the generic value rule below.
- Every `triage/*` operation carries the operation-specific closed typed value defined in section 4.9, is validated strictly rather than by the generic value rule below, requires exactly one intake-request target anchored in the operation's repository, and forbids every task-only selector and the workflow pin.
- Every other currently defined operation requires a typed JSON `value`. Policy narrows the allowed value schema, lifecycle transition, dependency type, role, and authority.

Comment, memory, health, and checkpoint operations are append-oriented. A correction is another immutable operation; it does not mutate the earlier event.

### 4.3 Typed comment append values

`comment/append` uses one closed typed value for creates and immutable corrections. The create operation's outer event ID is the stable comment or note ID; edit and delete outer event IDs are revision IDs. Actor identity and operation time come exclusively from the outer signer and outer `created_at`. Payload assertions never confer authority.

| Value field | Type | Requirement |
|---|---|---|
| `action` | `create\|edit\|delete` | REQUIRED |
| `mode` | `comment\|note` | REQUIRED |
| `comment_id` | lowercase event ID | required only for edit/delete; identifies the create event |
| `parent_id` | lowercase event ID | optional only for comment create; identifies a parent comment create |
| `body` | string | required and non-whitespace for create/edit; forbidden for delete; preserved byte-for-byte |
| `format` | `plain\|markdown` | optional for create/edit and defaults to `plain`; forbidden for delete |
| `evidence` | task-artifact array | optional for create/edit, maximum 32 valid artifact references; forbidden for delete |
| `asserted_author` | string | optional only for imported creates |
| `asserted_created_at` | positive Unix seconds | optional only for imported creates |

The allowed shapes are fail-closed:

- `create,comment` forbids `comment_id` and may name one `parent_id`;
- `create,note` forbids both `comment_id` and `parent_id`;
- `edit,comment` requires `comment_id` and forbids `parent_id`;
- `delete,comment` requires `comment_id` and forbids body, format, evidence, parent, and asserted identity fields; and
- edit or delete with `mode=note` is invalid. Notes are immutable create-only progress records.

Every `comment_id` or `parent_id` MUST also occur directly in the operation's sorted `parents`. Missing targets therefore use the ordinary pending-parent quarantine and cannot partially mutate comment state. Stateful materialization additionally requires the target or parent to be a create event for a comment in the same task. Imported asserted identity requires envelope `import` metadata with a non-empty `source_id`; the full `batch_id`, `source`, `source_id`, migration signer, and outer time remain provenance. Duplicate `(source, source_id)` identities within one task fail closed.

A comment edit or delete is authorized only for the original create signer or for an authorization decision carrying the fixed `comment-moderation` capability. Moderation is retained on the immutable revision audit record. Policy/runtime role mapping for that capability is outside this signature-agnostic structural layer.

### 4.4 Typed memory append values

`memory/append` carries `manifest.memory-append.v1` with action `remember` or `forget`. Every action carries a canonical key, deterministic `mem-<full-sha256>` memory ID, semantic scope (`personal`, `agent`, `team`, or `repository`), scope reference when required, and a lowercase public-key owner. Actor and operation time come only from the outer event. Personal and agent owners MUST equal the outer signer.

Explicit keys are trimmed/lowercased ASCII matching `[a-z0-9][a-z0-9._/-]*`. The memory ID is the full SHA-256 over canonical JSON of repository, semantic scope, scope reference, owner, and key. Content-derived auto keys use the full SHA-256 over those identity fields plus title, body, and sorted tags/source references. The authoritative identity/reducer formulas and scope-reference rules are frozen in [the memory runtime contract](../designs/memory-runtime-contract.md).

A remember is full state, requires non-whitespace title or body, sorted unique bounded collections, and plaintext sensitivity `public` or `internal`. Reserved `private`, `secret`, and `encrypted-required` values fail closed in Phase 1. A forget retains identity and forbids content, collections, expiration, and sensitivity. Unknown parents remain pending. Concurrent ready remembers resolve by `(created_at,event_id)` after causal descendants eliminate ancestors; a tombstone can be recreated only by a remember causally descending from the winning forget.

Notifications use no dedicated kind. A private notification is an inner kind-1900 `t=manifest:notification`, `o=notification/deliver` event wrapped using existing NIP-59 kind `1059` delivery.

### 4.5 Typed security domain values

Every security operation carries a typed value; the generic "operation requires value" rule no longer applies to this domain. Each one names exactly one team coordinate in `targets`, pins `repository` to that team's anchor repository (derivable from the coordinate itself), pins an immutable `policy_event_id`, and forbids task selectors, `base_checkpoint`, and `import` metadata. If the envelope names a `grant`, that event ID MUST also appear in `parents`.

| Operation | Schema | Required signer | Causal pins |
|---|---|---|---|
| `security/grant` | `manifest.security-grant.v1` | coordination epoch authority | indirect grants pin `parent_grant_id` and `delegate_event_id`, both in `parents` |
| `security/revoke` | `manifest.security-revoke.v1` | coordination epoch authority | `grant_id` in `parents` |
| `security/delegate` | `manifest.security-delegate.v1` | parent principal or its certified delegated key | `parent_grant_id` in `parents` |
| `security/key-rotate` | `manifest.team-key-rotation.v1` | coordination epoch authority | `previous_rotation_event_id` in `parents` for every epoch after 1 |
| `security/key-distribute` | `manifest.team-key-distribution.v1` | the rotation signer | `rotation_event_id` in `parents` |

The grant ID is the outer event ID of the `security/grant` that created it; duplicating it inside content would be a hash self-reference and is forbidden. A grant ID is immutable, any valid revoke is terminal for it, and reinstating a principal requires a new grant. A `security/delegate` is a scoped proposal only: it never activates a grant.

Roles are the closed set `admin`, `operator`, `maintainer`, `dispatcher`, `worker`, `reviewer`, `read-only`, `organization-owner`, `organization-admin`, `team-lead`, `team-member`, `team-guest`, `triager`, `integration-bot`, `notification-worker`. `organization-owner` is implicit anchor-repository-owner authority and MUST NOT appear in a signed grant; synthesizing it would let a grant manufacture the authority that authorizes grants. Roles, repository/project/method scopes, and grant frontiers are sorted and unique; method scopes are canonical registry method names (`family/name`, lowercase), never aliases.

A delegated device key always requires `expires_at` strictly after its issuing event and at most 24 hours later. Security-sensitive commands are evaluated against a resolver clock with a maximum tolerated skew of 300 seconds; deployments MAY configure less, never more. A delegation chain is at most 4 edges after the implicit repository-owner root, and organization/team ancestry is at most 8 levels; cycles, repeated grant IDs, scope expansion, issuer impersonation, and depth overflow terminally deny the affected chain.

`security/key-rotate` is public metadata: it commits to a strictly incrementing epoch, a rotation reason (`membership-change`, `delegated-key-change`, `manual-recovery`), a `recipient_count`, and a `recipient_digest`. The digest is SHA-256 over the decimal epoch and each sorted lowercase recipient key, every component followed by one LF byte. The membership list itself is never published. Concurrent same-parent rotations are a deterministic unresolved fork rather than an authorization input; a later coordination-authority event resolves it by naming every fork head as a parent.

`security/key-distribute` exists only as an inner rumor inside NIP-59 gift wrap; publishing one directly is a contract violation. Its `key_ciphertext` MUST be a NIP-44 version-2 payload encrypted to the named recipient, so no epoch key ever appears in plaintext in an event body, journal, outbox record, index, audit trail, log, or fixture. `not_after` bounds replay to at most 24 hours after the issuing instant. A consumer that observes a published key distribution MUST refuse it; it never becomes projected state.

### 4.6 Security reduction and convergence

A team's security operations form an append-only DAG that every consumer reduces the same way. The reduction repeatedly applies the ready operation with the smallest `(created_at, event_id)` whose causal parents are all already applied, so any permutation of the same input set yields byte-identical state.

- An operation whose parent has not been observed stays **pending** and changes nothing. Missing evidence is never folded around.
- A grant's identity is its own event ID. Issuing a new grant for a principal **supersedes** that principal's previous grant, so a principal holds at most one live grant per team and a projection keyed by principal is unambiguous.
- Revoking a grant is terminal for that grant ID and cascades to every grant delegated from it: capability cannot outlive the grant it was derived from.
- A delegation hop must narrow. A committed grant's roles and repository, project, method, worker, and reviewer scopes must be a subset of its delegate proposal's, which must be a subset of its parent's, and it may not outlive its parent.
- A delegate proposal is authorized only when signed by the parent principal or by a delegated device key that grant still certifies at the proposal's instant.

The **recipient set** for an epoch is derived, not declared: every active unexpired principal of the team plus each of their still-certified device keys, sorted and deduplicated. A `security/key-rotate` is applied only when its `recipient_digest` and `recipient_count` equal what the reduced grant state produces at that point in the DAG; a rotation committing to any other set is refused rather than applied. When the derived recipient set has changed since the current epoch was committed, a private team's authorization state is **unsettled**: consumers report it unresolved until a rotation commits the new set.

**Delivery deduplication.** A recipient identifies a delivery by `(rotation_event_id, recipient)`. A second envelope for the same pair is a duplicate and yields no second key, so retries and relay duplication cannot be mistaken for a new distribution. A delivery whose `not_after` has passed is refused even by its rightful recipient. Whether a recipient actually received its envelope is reported separately from authorization completeness: a dropped distribution grants nothing and exposes nothing.

### 4.7 Publication ordering

One security workflow may carry several signed events. They are published in a fixed order, independent of any RPC that carries them, so a partially published workflow is always a prefix of a valid one rather than an arbitrary subset:

1. the `security/delegate` proposal, when present;
2. the `security/grant` or `security/revoke` that commits the change;
3. the `security/key-rotate` that commits the next epoch;
4. the coordination-authority `role-grant-snapshot` entity;
5. the owner-signed `team` entity carrying the new epoch reference; and
6. the encrypted NIP-59 deliveries.

Every event in a workflow is signed by its own author before submission and is published byte-for-byte; a service never signs, rewrites, or reorders one. The command signer MUST equal the signer of the primary security operation. The owner-signed team snapshot is the one deliberate exception: its signer differs, and it is admitted only when it matches the repository owner that authored the indexed team and names this workflow's rotation.

**Partial publication.** Publication is resumable, and repeating the same command with the same signed events is idempotent: identical event IDs, identical signatures, identical proof IDs. A workflow interrupted after stage 3 leaves a valid public rotation whose epoch reference has not yet been republished by the owner; that state is reported as **staged**, and the private team's authorization stays unresolved until stage 5 lands. A workflow interrupted before stage 6 leaves some recipients without their envelope; those recipients report unavailable key material, which is separate from authorization completeness and confers nothing on anyone.

A `security/key-distribute` event MUST NOT occupy a public publication slot under any circumstances. Only a kind-1059 gift wrap may carry one.

### 4.8 Typed notification delivery values

`notification/deliver` carries `manifest.notification-delivery.v1`. Like `security/key-distribute`, it exists **only** as an inner rumor inside a NIP-59 gift wrap; publishing one directly to a repository stream is a contract violation. Its outer wrap carries exactly one `p` tag, equal to the payload `recipient`, and that is the only routing metadata the transport is given. The inner operation MUST NOT carry a task ID, any task field/set/dependency selector, a base checkpoint, a workflow pin, import metadata, or any `a` target beyond the repository and policy coordinates: a target becomes a public tag, and the whole point of the domain is that a relay cannot learn who is being told about what.

A notification is **derived**, never authored. A delivery is the conclusion of a rule applied to an authoritative source event, and it carries the evidence of that derivation so a recipient checks it rather than trusts it. There is therefore no title, body, summary, or preview anywhere in the schema: a delivery names identifiers and revisions, and whoever reads it already has — or does not have — the right to read the source it points at.

| Field | Meaning |
|---|---|
| `repository`, `recipient`, `worker_identity` | the anchor repository, the recipient's root principal, and the worker accountable for publishing |
| `source_type`, `source_event_id`, `source_created_at` | the exact authoritative event and its signed instant |
| `rule`, `rule_revision` | the closed rule and the digest of the pins it was decided under |
| `channel`, `target_ref` | `inbox` (no target) or `push`/`email`/`slack`/`webhook` with an opaque target |
| `subject_type`, `subject`, `team` | what the notification is about, which is not what caused it |
| `idempotency_key` | recipient + source event + rule revision + channel |
| `derivation_evidence` | `manifest.notification-derivation.v1`: source pin, rule pins, evaluation instant, completeness |

Rule vocabulary is closed per evaluator revision. `manifest.notification-rules.v1` contains `task-assigned`, `task-comment-created`, `view-task-entered`, `view-task-left`, `project-health-updated`, and `grant-changed`. `manifest.notification-rules.v2` is the additive timer evaluator and contains exactly `intake-sla-response-breached` and `intake-sla-resolution-breached`; both are about an `intake` subject and derive only from an `intake-sla-timer` source. A rule may be asserted only under its owning evaluator revision, so V2 cannot reissue a V1 event notification under a different key. Explicit rule filters in `manifest.notification-preferences.v1` remain limited to the six V1 rules; an empty filter retains its frozen meaning of all rules and therefore also routes V2 SLA breaches. **Mentions are deliberately absent**: no canonical mention grammar is landed, so text containing an at-sign produces no notification at all.

An SLA timer is the independently versioned derived artifact `manifest.notification-timer-source.v1`. It carries `timer_id`, repository, full intake coordinate, the real retained `intake_event_id` and its signed `intake_created_at`, the pinned `configuration_event_id`, SLA policy ID, deadline kind (`response` or `resolution`), and `deadline_at`. `timer_id` is SHA-256 over the canonical artifact without `timer_id`, prefixed by `manifest.notification-timer-source-id.v1\n`. It is scheduler identity, **not an event ID**. A timer delivery keeps `source_event_id=intake_event_id` and `source_created_at=intake_created_at`; hashing an intake/deadline tuple into an event-shaped value is a provenance violation. Response and resolution remain distinct because their different rules produce different `rule_revision` values inside the unchanged four-field key.

Timer evaluation consumes the deadlines and satisfaction facts already derived by the intake fold. A deadline is due only in the first whole second strictly after `deadline_at`; equality is not breach. An unsettled SLA derives no delivery and remains retryable, because a pending decision may be the in-window answer. Given the same explicit evaluation instant and the same signed/indexed facts, timer enumeration and the breach set are identical. The repository owner is the V2 recipient; ordinary visibility, self-suppression, preferences, mutes, routes, and schedule precedence then apply unchanged.

**Idempotency framing.** The key is lowercase hexadecimal SHA-256 over the UTF-8 bytes of

```text
manifest.notification-idempotency.v1\n
recipient=<decimal-byte-length>:<value>\n
source_event_id=<decimal-byte-length>:<value>\n
rule_revision=<decimal-byte-length>:<value>\n
channel=<decimal-byte-length>:<value>\n
```

Length prefixes make the framing unambiguous: no two different component tuples can concatenate to one string. `rule_revision` is itself the SHA-256 of the canonical JSON of the rule pins — evaluator revision, rule, subject type and subject, team, route target, actor root, policy revision, preference revision and digest, and for the two view rules the view coordinate, view revision, intent revision, membership-delta digest, and transition direction. That indirection is what keeps the four-field key honest: one source event can legitimately produce several distinct notifications for one recipient on one channel — two tasks crossing one view boundary, or one channel routed to two opaque targets — and without a commitment to the discriminating pins those would collide into one key and one of them would silently disappear.

The recipient's **visibility revision** is deliberately *not* one of those pins. It travels in `derivation_evidence` instead, beside the pins rather than inside them. Everything in the identity is signed state that every deriver reads identically, and the visibility revision is the one input two honest derivers legitimately differ on: a relay-direct client decides its own readability from the events it holds, while a worker decides everyone's from projected grants. Putting it in the key would give the two different keys for one notification, and their results would stop coalescing — which is the exact failure the key exists to prevent. A difference in evidence stays visible without becoming a difference in identity.

Delivery is **at least once**. A recipient will sometimes see one key twice; it must never see two different notifications under one key. Nothing in this contract claims exactly-once delivery.

**Delivery transport.** A delivery travels as an *unsigned* NIP-59 rumor inside a signed seal inside a kind-1059 wrap. The sender's signature is on the seal, which unwrapping verifies; the rumor carries the sender's public key and its own event ID so the payload still names an author, and it is never signed, because a signed rumor would be publishable on its own. A consumer that observes a published notification delivery MUST refuse it; it never becomes projected state.

**Dual derivation.** The same rules are evaluated two ways. A relay-direct client reads the source events, its own preferences, and its own subscriptions, and derives its own inbox with no worker involved. A server-side worker evaluates the identical rules for recipients who are offline and for push and email adapters. Because both produce the same idempotency key, a client-derived notification and a delivered one coalesce into one inbox entry. The reference implementation is `internal/notification`; its golden vectors in `internal/notification/testdata/v1` are the corpus any other implementation, including a browser port, is proven against. The evaluator is pure: it reads no clock, file, network, or index, and its evaluation instant is supplied.

**Completeness fails closed and totally.** Unlike a saved-view run, there is no qualified notification answer. If the recipient enumeration is unsettled, the source event was not authorized at its own instant, a source projection is incomplete, a recipient's visibility cannot be decided, or membership evidence does not match the revision it claims, the evaluation produces **zero** candidates and says why with stable reason codes. A partial answer would publish the notifications it managed to derive and leave the ones it missed to nobody.

**Visibility is checked twice.** A recipient must be provably able to read the source both at the source's signed instant and now. The first refuses a notification about something they were never allowed to see; the second refuses one to somebody since removed from the scope. Removal stops the next delivery; it cannot unsay one already delivered, and this contract does not claim otherwise while task content itself remains plaintext to authorized readers.

**Self-notification** is suppressed by comparing resolved root principals, so acting from a delegated device is still yourself.

### 4.9 Typed triage decision values

This section is frozen alongside §5.6. Revision 1 remains closed. Protocol revision 2 adds exactly one operation, `triage/withdraw`, under exactly one new payload schema; it does not extend or reinterpret the V1 payload.

`triage/accept`, `triage/decline`, `triage/merge`, `triage/snooze`, `triage/route`, and `triage/admission-set` carry `manifest.intake-decision.v1`.

`triage/withdraw` carries `manifest.intake-decision.v2`. A V1 operation under V2 and a withdrawal under V1 both MUST fail closed. Its payload uses the common `intake`, `intake_event_id`, `previous_frontier_digest`, and `reason` fields from the table below. `reason` MUST be the fixed code `requester-withdrawal`; `note` and every action-specific field MUST be absent. The operation MUST NOT carry `grant` or `import` metadata. Its outer signer MUST equal the submitter encoded in the targeted intake coordinate exactly: repository ownership, writer status, and triager grants do not substitute and cannot withdraw another requester's intake.

This is the narrow second non-writer operation. It is published directly like submission rather than registered as a role-gated service method, but it remains bounded by the request's exact revision pin and observed causal frontier. A projection that cannot resolve the pinned policy or request evidence MUST retain the event as unresolved and retryable rather than dropping it or treating it as a permanent denial.

**A triage transition is an operation, not a revision of the request, and the first reason is structural rather than a preference.** An intake request is authored by its requester, who may be an outside non-writer, so its replaceable coordinate is `30910:<requester>:intake:<repository>:<intake-id>` and replaceability is keyed on `(kind, author, d)`. A triager cannot publish a successor revision there at all; the alternative — letting a triager rewrite somebody else's signed statement — is what a signature exists to prevent. A *triager-authored* replaceable record keyed on the triager fares no better: two triagers deciding at once would each hold their own coordinate with no total order between them.

The second reason is audit. A decision is a fact about who decided what, when, against which revision, and why, and the sequence of those facts is what triage is accountable for. A replaceable entity retains only its latest revision and relays drop the predecessors, so `new → snoozed → declined → accepted` would reduce to `accepted` with no way to recover the rest. This is the same reasoning that made project health an append-only stream rather than a field (section 5.2.1). A repository-owner-authored replaceable *triage record* remains available as a future rebuildable checkpoint over this stream; it can never be the authority for it.

| Field | Type | Requirement |
|---|---|---|
| `schema` | string | MUST match the operation: `manifest.intake-decision.v1` for the six V1 actions, `manifest.intake-decision.v2` for `triage/withdraw` |
| `intake` | kind-30910 coordinate | REQUIRED; MUST equal the operation's single target |
| `intake_event_id` | event ID | REQUIRED; the exact intake revision decided |
| `reason` | enum | REQUIRED closed reason code; MUST be one this operation admits |
| `note` | string | optional, trimmed UTF-8, maximum 4 KiB |
| `linked_task` | task identifier | required for `triage/accept`, forbidden elsewhere |
| `merge_target` | discriminated union | required for `triage/merge`, forbidden elsewhere |
| `snooze_until` | Unix seconds | required for `triage/snooze`, forbidden elsewhere |
| `route_target` | discriminated union | required for `triage/route`, forbidden elsewhere |
| `disposition` | enum | required for `triage/admission-set`, forbidden elsewhere |
| `previous_frontier_digest` | digest | REQUIRED; MUST equal the frontier digest of `parents` |

Actor identity, repository, policy and grant evidence, signed instant, and causal parents all come from the outer event and are never restated. The parent frontier *is* restated as a digest, for the same reason a health update restates it: a truncated or reordered parent list becomes a refusal rather than a silently different position in the stream.

**Every decision pins the exact revision it decided.** A decision naming only the coordinate would silently change meaning if a later event were published at the same address, so a decision made about one set of words can never be inherited by different words. A projection MUST refuse to apply a decision whose pinned revision it cannot resolve; it MUST NOT fall back to whichever revision is current.

Structural validation can only prove a pin is a well-formed event ID — proving it belongs to the coordinate beside it needs an index. A conforming projection MUST therefore bind every decision's pins to the revisions it resolved before folding it: the subject's coordinate and event ID, and, for a merge into another intake, the surviving revision's. A decision targeting one request while pinning another's event would otherwise be applied to the first and audited against the second, and that failure is silent.

`reason` is a closed code rather than prose, because a triage report counts them and a client localizes them, and each code names the operations it may accompany. `actionable` accompanies only an acceptance; `duplicate` a merge or a decline; `out-of-scope` a decline or a route; `not-reproducible` a decline; `needs-more-information` a snooze or a decline; `deferred` a snooze; `capacity` a snooze or a route; `owned-elsewhere` a route; `spam` and `abuse` a decline or a quarantining `triage/admission-set`; `false-positive` only a releasing `triage/admission-set`. "Spam" beside an acceptance and "actionable" beside a decline are not statements anybody meant to make.

A `merge_target` is a discriminated union of `{"type":"intake","intake":...,"intake_event_id":...}` and `{"type":"task","task":...}`, never one string that might hold either: an intake coordinate and a task identifier are validated by different rules, and a single field would eventually be handed the wrong one. A `route_target` is `{"type":"queue","queue":...}`. Queues remain ordered work containers; they are not overloaded to represent the triage lifecycle, and a routed request is still owed an answer.

`triage/snooze` requires `snooze_until` strictly after the decision's own signed instant and within 365 days of it. An unbounded snooze is a silent decline that no report would count.

**Accepting converts through the ordinary task-creation path.** The task an acceptance produces is created by the same operations, the same checkpoint, and the same compatibility event as any other task; the acceptance names it in `linked_task`, and the task names the request back in its `intake_request_refs` set. The two travel as one durable group ordered task first and acceptance last, so a failed conversion leaves a task whose back-link names a request still `new` rather than a request that claims a task nobody made. Nothing here requires atomic relay publication, and no conforming implementation may assume it.

`triage/admission-set` is the moderation override, and it is deliberately not a synonym for accepting. Baseline admission is derived from owner-signed policy (section 5.6.1), so two honest evaluators agree on it; a triager still needs to release a false-positive quarantine without creating a task, and to quarantine an allowlisted submission that turned out to be abuse. Folding either into `triage/accept` would make the audit trail say a team took on work when all it did was moderate a queue. It establishes no triage state.

**Projected triage state.** The state vocabulary is `new`, `accepted`, `declined`, `merged`, `snoozed`, `routed`, and `withdrawn`. These are projected states, never authored ones: `manifest.intake-request.v1` has no field for a state, a decision names an action rather than a state, and `new` is the fold's identity element. `accepted`, `declined`, `merged`, and `withdrawn` are terminal; `snoozed` and `routed` defer a request and still owe an answer. Withdrawal participates in the ordinary causal state fold: descendants dominate ancestors and genuinely concurrent heads use the existing `(created_at, event_id)` tie-break. It changes no admission disposition, so a quarantined request remains quarantined. If it supersedes an acceptance it clears the projected link but does not delete, close, or otherwise undo the task already created.

### 4.10 Typed compaction record values

`retention/compact` carries `manifest.compaction-record.v1`. It is the signed record of one completed index compaction: which retained events the repository owner authorized deleting, which checkpoints made deleting them safe, and which repository projection the deletion preserved.

The record is an append-only operation rather than a replaceable entity, and this is a correctness requirement rather than a preference. A replaceable coordinate retains only its latest revision, so a backup archive of a repository compacted three times would carry only the third record; a reader restoring it would reproduce only the third pruning, and every event the first two removed would be re-admissible. The audit argument points the same way: a compaction is a fact that accumulates, and "what was deleted, when, by whom" MUST stay recoverable.

The payload fields are `schema`, `repository`, `retention_policy_event_id`, `basis_checkpoints`, `pruned_events`, `projection_digest`, and `compacted_at`. `retention_policy_event_id` names the kind-30910 `retention-policy` revision whose windows admitted the events; it is deliberately NOT named `policy_event_id`, because the operation envelope already uses that name for the repository policy revision the operation is authorized under, and one name meaning two documents at two nesting levels is how a reader comes to check the wrong one.

`pruned_events` and `basis_checkpoints` MUST be sorted, unique, lowercase event IDs, non-empty, and disjoint: a record that prunes a checkpoint it cites removes the basis it names as the reason its own pruning was safe. `pruned_events` is bounded at 512 entries and `basis_checkpoints` at 128, so one record fits one kind-1900 event. `projection_digest` MUST be a lowercase SHA-256 digest and `compacted_at` MUST be positive. The operation MUST NOT name a task: the deletion set routinely spans every task a window admitted, so a task ID would suggest an authority the record does not have. The envelope `repository` and the payload `repository` MUST agree.

**Authority.** A compaction record is admitted only from the repository owner, with no grant path, on the same terms as the retention policy of section 5. Folding a record deletes nothing; what it does change immediately is what every subsequent fold sees, because a reader MUST exclude the union of every accepted record's `pruned_events` from its folds. That exclusion is what makes a compaction reproducible: a reader that still holds a pruned event — because it was compacted elsewhere, or because a relay served the event again — folds the same corpus as one that does not, and both reach byte-identical projections.

**A record is authority, never proof.** An implementation MUST NOT delete an event on the strength of an accepted record alone. Before removing bytes it MUST independently establish that removing them leaves every current projection unchanged, against its own corpus, because a record signed against one corpus says nothing about a reader whose corpus holds history the compacting node never saw. Retention-domain operations are themselves never prunable: a compaction that removed an earlier compaction record would erase the statement that made its own history reproducible.

## 5. Collaboration entities: kind 30910

Kind `30910` stores `manifest.collaboration-entity.v1`. Its tags are:

```text
["s", "manifest.collaboration-entity.v1"]
["d", "<canonical namespaced d>"]
["t", "manifest:<entity-type>"]
["a", "<scope-coordinate>"]
```

Content contains `schema`, `type`, `scope`, `id`, and `data`. `data` MUST be a JSON object. The `d` value is derived from the type namespace, the exact content scope coordinate, and content ID.

| Entity type | `t` value | `d` namespace |
|---|---|---|
| policy | `manifest:policy` | `policy` |
| project | `manifest:project` | `project` |
| initiative | `manifest:initiative` | `initiative` |
| cycle | `manifest:cycle` | `cycle` |
| saved view | `manifest:saved-view` | `view` |
| view user intent | `manifest:view-user-intent` | `view-intent` |
| organization | `manifest:organization` | `org` |
| team | `manifest:team` | `team` |
| role-grant snapshot | `manifest:role-grant-snapshot` | `grant` |
| template | `manifest:template` | `template` |
| intake | `manifest:intake` | `intake` |
| intake configuration | `manifest:intake-configuration` | `intake-config` |
| formula | `manifest:formula` | `formula` |
| molecule run | `manifest:molecule-run` | `molecule` |
| memory snapshot | `manifest:memory-snapshot` | `memory` |
| notification preferences | `manifest:notification-preferences` | `notification-prefs` |
| inbox state | `manifest:inbox-state` | `inbox` |
| workflow configuration | `manifest:workflow-configuration` | `workflow` |

A policy entity MUST use ID `current`, as MUST a workflow-configuration and an intake-configuration entity; policy history remains available by event ID and relay history. Replaceability is only `(kind, author, d)`, so implementations MUST NOT omit the encoded scope or assume author alone provides tenancy. The single scope `a` tag MUST exactly equal content `scope`.

A `memory-snapshot` entity always uses the repository coordinate as generic `scope`, the deterministic memory ID as generic `id`, and `d=memory:<encoded-repository>:<memory-id>`.

A `formula` entity carries closed `manifest.formula.v1` declarative data, uses the repository as `scope`, its formula ID as `id`, and `d=formula:<encoded-repository>:<formula-id>`. The caller signs the complete entity before submitting `formula/publish`; the service verifies authorization and expected-event CAS, then journals and publishes that exact event without rewriting or re-signing it.

An `organization` entity and a `team` entity share the closed `manifest.organization-team.v1` payload. An organization is rooted in exactly one anchor kind-30617 repository: its generic scope is that repository, its generic ID is the organization ID, and its `d` is `org:<encoded-anchor-repository>:<organization-id>`. It is a hierarchy root, so it declares no parent. A team's generic scope is its owning organization coordinate, its generic ID is the team ID, and its `d` is `team:<encoded-organization-coordinate>:<team-id>`; its `parent` is either that organization coordinate or another team coordinate in the same organization. Both carry `authority_repository`, non-empty sorted `repository_scopes` containing that repository, optional sorted kind-30910 `project_scopes`, and a `policy`/`policy_event_id` pin identifying the exact repository-policy revision that authorizes them, so every later decision is reproducible. Both MUST be signed by that repository's owner; a delegated key can never author one.

`visibility` is `public` or `private`. A private team MUST carry `current_group_key_epoch`, an `{epoch, rotation_event_id}` pair naming the `security/key-rotate` operation that committed the epoch; a public entity MUST NOT carry one. Organizations MUST be public in this contract revision, because group-key rotation is defined only for teams; privacy is expressed by making the teams private. A private-team membership or delegated-key change is not effective until a causally linked rotation increments the epoch by exactly one and an owner-signed team snapshot points at that rotation event.

A `role-grant-snapshot` entity carries closed `manifest.role-grant-snapshot.v1` data, or `manifest.role-grant-snapshot.v2` when `task_scopes` is present; v1 rejects that field. Its generic scope is the team coordinate and its generic ID is the principal's public key, so `d` is `grant:<encoded-team-coordinate>:<principal-pubkey>` and the projection identity is logical `(team, principal)` rather than the outer author. It records `grant_id`, `active` or `revoked` state, sorted roles and repository/project/task/method scopes, optional worker/reviewer identities, an optional delegated key with expiry, an optional `parent_grant_id`, the policy pin, and a non-empty sorted `grant_operation_frontier`. It MUST be signed by the coordination epoch authority of its pinned policy revision. A snapshot is a projection of the append-only security operation DAG; it never confers authority by itself.

### 5.1 Workflow configuration

A `workflow-configuration` entity carries closed `manifest.workflow-configuration.v1` data. It is the team-configurable presentation of the fixed task vocabulary; it introduces no second status-category vocabulary and no new stored priority values.

Its generic ID is always `current`, and its generic scope is exactly one of:

| Governs | `scope` | `d` |
|---|---|---|
| tasks with no team | the kind-30617 repository coordinate | `workflow:<encoded-repository>:current` |
| tasks naming a team | that kind-30910 team coordinate | `workflow:<encoded-team-coordinate>:current` |

A task selects exactly one configuration: its `team_id` when non-empty, otherwise its repository. A teamed task never falls back to the repository configuration, and two configurations are never merged, so no precedence rule is required. The scope's team MUST be anchored in the payload's `repository`.

The payload carries `repository`, optional `team`, a `policy`/`policy_event_id` pin identifying the exact repository-policy revision that authorizes it, an optional `previous_event_id` naming the revision it replaces, a required `initial_state_id`, and the collections below. Every collection is sorted by its stable identity and every empty collection is absent: the wire form is canonical, so one configuration has exactly one encoding.

| Field | Requirement |
|---|---|
| `states` | 1..64 entries sorted by `id`; each has a canonical lowercase `id`, a display `name` unique case-insensitively, exactly one fixed `category`, and optional `disabled` |
| `priorities` | exactly 5 entries sorted by `value`, covering `0..4` once each, with a display `name` and optional lowercase `alias`; names and aliases are unique case-insensitively |
| `labels` | 0..512 entries sorted by `id`; each has a canonical `id`, a unique `name`, an immutable single-token `compatibility_label`, and optional `disabled` |
| `label_groups` | 0..64 entries sorted by `id`; each names 1..128 existing labels and optional `required_one`. Groups are disjoint |
| `transitions` | 0..512 entries sorted by `(from_state_id, to_state_id)`; endpoints must exist, self-loops and duplicates are invalid, a destination may not be disabled, and `actors` is a non-empty sorted set of actor requirements |

`category` is one of the six fixed values `triage`, `backlog`, `unstarted`, `started`, `completed`, `canceled`. A configuration MUST NOT introduce a category outside that set.

Configuration graph cycles are legal: reopening work is an edge back to an earlier state. Only self-loops, dangling endpoints, duplicate edges, and edges into disabled states are invalid.

Actor requirements are the closed set `any-authorized`, `assigned-worker`, `reviewer`, `maintainer`, `coordinator`. The listed requirements are an OR within the configuration, and the matched requirement is ANDed with every existing layer: registry roles and field constraints, signed grant scopes, the local narrowing overlay, and the materializer's protected-transition capability. Configuration can require more authority than those layers; it can never make a protected lifecycle action ordinary.

Priority `name` and `alias` are display metadata. The stored task priority remains the canonical numeric P0-P4 value, and an alias is never accepted as a mutation input value.

A label group constrains an authorized mutation batch: after the complete requested batch is applied, at most one label of a group may be selected, and exactly one must be selected when `required_one` is set. Group rules do not change OR-set convergence; they constrain what a coordinator will sign at a proven task and configuration frontier.

Across revisions, state IDs and their categories, and label IDs and their compatibility labels, are immutable and MUST NOT be removed: existing checkpoints already record them, so redefining or dropping one would restate settled task data. Retiring a state or label is expressed by disabling it.

Enforcement is what a coordinator does with a configuration, and it is gated by the anchor repository's policy revision. While `workflow_mode` is absent, a published configuration governs nothing: mutations behave exactly as they did before configurable workflows, and no operation carries a pin. Once a pinned policy revision declares `workflow_mode: "required"`, the coordinator resolves exactly one configuration for the task, validates the destination state, the legal edge, the actor requirement, the priority level, and the post-batch label-group cardinality before signing, and pins the exact revision onto every governed operation. A refusal names a stable reason (`workflow_transition_denied`, `workflow_actor_denied`, `workflow_label_group_exclusive`, `workflow_label_group_required`, `workflow_priority_invalid`, `workflow_state_unknown`, `workflow_state_disabled`, `workflow_category_mismatch`, `workflow_config_required`, `workflow_config_unavailable`, `workflow_config_incomplete`) and publishes nothing. Activation, preflight, and rollback are specified in [`docs/designs/configurable-workflows-rollout.md`](../designs/configurable-workflows-rollout.md).

A workflow scope's projection is a fold over every retained authorized revision, not an incremental edit of the previous one, so it does not depend on arrival order. A revision whose `previous_event_id` names a revision the index has not observed is retained and left pending; the predecessor's later arrival releases it. A revision that loses replaceable resolution to the predecessor it claims to replace, or that violates the succession rules above, is retained and refused. Among eligible revisions the current one is the winner under `(created_at, event_id)` — the same revision a relay keeps — so two revisions extending one predecessor converge deterministically and the loser stays readable. While any revision in a scope is pending, the current projection is qualified rather than reported as settled, because the missing predecessor could still supersede it.

Every retained revision remains addressable by exact event ID after the configuration has moved on. That is what keeps an operation's `workflow`/`workflow_event_id` pin verifiable at index time: a pinned operation is admitted only when the exact revision resolves, belongs to the pinned coordinate and scope, and its evidence is complete; otherwise it is unresolved or refused, never assumed.

The caller signs the complete entity before submitting `workflow/publish`; the service verifies authorization, that the payload's `previous_event_id` and the caller's expected event ID both name the projected current revision, and that the succession rules hold, then journals and publishes that exact event without rewriting or re-signing it. The authority is the anchor repository owner, or a signer holding an active, unexpired grant for that repository (and team) whose method scope admits `workflow/publish` and whose effective roles are administrative. A local static ACL can narrow that authority; it can never supply it.

### 5.2 Project family: projects, initiatives, and milestones

This section is frozen. `manifest.project.v1` and
`manifest.project-health-append.v1` are closed schemas: a field may not be added,
removed, or given a second meaning without a new schema name.


A `project` entity and an `initiative` entity share the closed `manifest.project.v1` payload. The payload's `variant` is `project`, `initiative`, or `milestone`, and it selects the entity type the payload is published as:

| Variant | Entity type | `d` namespace | Parent |
|---|---|---|---|
| `project` | project | `project` | Optional project or initiative; never a milestone |
| `initiative` | initiative | `initiative` | Optional initiative only |
| `milestone` | project | `project` | Required project or initiative |

There is no milestone namespace: a milestone is a project with a mandatory parent and no project-family children, and a third discovery topic would split one roadmap across two queries without telling any reader more.

Every project-family entity is anchored at its repository. Its generic scope is the kind-30617 repository coordinate, its generic ID is the project ID, and its `d` is `project:<encoded-repository>:<id>` or `initiative:<encoded-repository>:<id>`. A `team`, when present, is planning metadata the project MAY change; it MUST be a team anchored in the same repository and it is never the entity scope, because a coordinate that moved with the team would break every task, parent, and dependency already naming the project.

`project_coordinate` is the stable identity fixed by the root revision. On a root revision it MUST equal the coordinate the signing author produces for that entity type, repository, and ID. A later revision MAY be signed by a different authorized key — a new owner or a delegated device — but MUST carry the same `project_coordinate` and an explicit `previous_event_id`. The logical projection key is `(repository, variant, id)`; concurrent roots for one key converge under `(created_at, event_id)`, and non-winning roots and their lineages are retained and marked `project_identity_conflict` rather than discarded.

Bounds and normalization:

- `id` uses the team-policy identifier rule and its 64-byte bound; `name` uses the team-policy display-name rule; `description` is canonical UTF-8 of at most 16 KiB.
- `owner` is a required lowercase public key; `lead` is an optional one. Neither confers authority: a signed grant does.
- `priority` is a required numeric P0–P4 level (`0..4`). Names and aliases are never accepted on the wire.
- `status` is `backlog`, `planned`, `in-progress`, `completed`, or `canceled`. It is a project planning state and adds no task workflow state. For rollup counting only, it maps to the frozen categories: backlog→`backlog`, planned→`unstarted`, in-progress→`started`, completed→`completed`, canceled→`canceled`.
- `start_at`, `target_at`, `completed_at`, and `archived_at` are Unix seconds. `start_at` MUST NOT be after `target_at`; `completed_at` is required for `completed` and forbidden otherwise, and MUST NOT precede `start_at`.
- `roadmap_rank` is a required integer in `0..1_000_000_000`. Collisions are legal and tie-break by canonical project coordinate.
- `depends_on` is sorted, unique, at most 256 project-family coordinates in the same repository, and excludes the project itself and its `parent`. It is directional: `A depends_on B` means A waits for B. The reverse `blocked_by` view is derived at query time and is never stored, so the two cannot disagree.
- `rollup_policy` carries `include_tasks`, `subprojects` (`none`, `direct`, or `recursive`), and `include_archived_subprojects`. Admitting archived subprojects requires subprojects to be rolled up at all; the inapplicable combination is refused so one rollup has one encoding.
- `archived_at` is one-way. A successor MAY set it once; an archived project accepts no further revision, so it can neither be unarchived nor edited afterwards.

`health` in the entity is the immutable initial value. It is the effective health only until the first valid health update exists; from then on the append-only health stream is authoritative, and a later revision MUST preserve the initial value. Across a succession, `project_coordinate`, `variant`, `id`, `repository`, and `health` are immutable, because tasks, parents, and dependencies already name them.

The caller signs the complete entity before submitting `project/create`, `project/update`, `project/archive`, `initiative/create`, or `initiative/update`; the service verifies authorization, that the payload's `previous_event_id` and the caller's expected event ID both name the projected current revision, and that the succession rules hold, then journals and publishes that exact event without rewriting or re-signing it. A `project/*` command MUST carry a project entity and an `initiative/*` command MUST carry an initiative entity.

#### 5.2.1 Project health: `project-health/append`

A project's health is an append-only kind-1900 stream in the `project-health` domain, not an entity field. A field would make the newest revision authoritative and silently lose one of two concurrent updates; a stream keeps both and lets a deterministic causal fold say which is current.

`project-health/append` carries the closed `manifest.project-health-append.v1` value. Its `targets` MUST be exactly one stable project coordinate anchored in the operation's `repository`; task ID, task fields, set and dependency selectors, `base_checkpoint`, and import metadata are forbidden. The value carries `schema`, `project` (equal to the single target), `project_event_id` pinning the exact retained project revision the author described, `health` (`on-track`, `at-risk`, or `off-track`), a required canonical narrative of at most 8 KiB, `recorded_at`, and `previous_frontier_digest`.

`recorded_at` MUST equal the outer event `created_at`: the signed instant is the only timestamp a verifier can trust, and a second one that could disagree would let an author backdate a health call without touching the signature. `previous_frontier_digest` MUST equal `FrontierDigest(parents)`, so a truncated or reordered parent list is a refusal rather than a silently different position in the stream.

Applied frontier entries are the causally maximal health events: descendants dominate ancestors, and concurrent heads resolve by `(created_at, event_id)`. An update whose parents have not been observed is retained as pending, and pending or missing coverage qualifies the health evidence as incomplete rather than choosing an unqualified winner. Repeated event IDs are idempotent.

#### 5.2.2 Project membership

A task belongs to a project by naming that project's stable coordinate in its own `project_ids` observed-remove set. No project entity or projection stores member task IDs, so there is no second copy to disagree with the task.

Membership is written by exactly one convention:

- add: `set/add` with `field=project_ids`, `element_id=<project-coordinate>`, a JSON string value equal to that coordinate, and exactly that coordinate in `targets`;
- remove: `set/remove` with the same field, element ID, and target, all observed add event IDs, and no value.

The element ID, the target, and the value are each read by a different consumer — the OR-set converges on the element ID, a relay indexes the target, and the materializer writes the value — so an operation in which any two disagree is invalid. A task MAY belong to several projects.

`project_ids` is an ordinary rich string set on the task mutation surface, so a membership change travels the same signed, coordinated path as any other task write and is based on the task's own current revision. Two people moving one task at once therefore conflict on the task rather than both silently winning. A membership change additionally resolves against the named project's own scope and is refused for an archived project.

#### 5.2.4 Project authority

All positive authority comes from the repository owner or from a signed grant;
a local policy file can only narrow it. Beyond the grant, ownership narrows, and
narrowing is applied to the grant chain's resolved **root principal** rather
than to the key that signed: a delegated device acts as its principal, and
comparing the device key would refuse every legitimate delegation.

| Action | Requires | Additional narrowing |
|---|---|---|
| Create project/initiative/milestone | Repository-wide project authority | The payload's `owner` MUST be the resolved root principal |
| Update ordinary fields | Grant for the project | Current owner or lead |
| Change `owner` or `lead` | Grant for the project | Current owner only |
| Archive | Grant for the project | Current owner only |
| Add/remove task membership | Grant for the project, plus repository write authority for the task itself | Current owner or lead |
| Append health | Grant for the project | Current owner or lead |
| Get / rollup | Grant for the project, or repository-wide | — |
| List / roadmap | Repository-wide project authority | — |

A grant carrying no project scopes is repository-wide, which is the existing
meaning of an empty scope list everywhere else. A grant carrying explicit
project scopes is an exact-coordinate restriction: it covers a command naming
one of those coordinates and nothing else. Listing and roadmap ordering
therefore require repository-wide authority outright rather than filtering after
disclosure, because a filtered listing would still have disclosed which projects
exist.

An archived project is terminal for every action above except reading. Missing
or incomplete evidence — an unobserved predecessor, an unretained pinned
revision, an unsettled health fold — is unresolved and retryable, never a
denial and never an allow.

#### 5.2.3 Project graph, rollups, and roadmap order

The project graph is derived at read time from projected entities and task
membership; nothing about it is stored, so there is no second copy to fall out
of step with the signed state it summarises.

Two relations are maintained and checked independently. `parent` places a
project; `depends_on` sequences it. Cycles are detected separately, so a cycle
in one is never reported as a cycle in the other. `blocked_by` is derived by
reversing `depends_on` at query time and is never stored.

Three parent rules need a referenced project's projected `variant` and are
therefore enforced by the graph rather than by the coordinate:

- a project's parent is never a milestone;
- a milestone has no project-family children;
- an initiative's parent is another initiative — half of this is decidable from
  the namespace, and the graph enforces the rest.

An edge that fails a rule, a reference to a project that has not been observed,
a parent chain deeper than `16`, or a repository with more than `10,000`
projects each qualify the result rather than removing the edge: an edge silently
dropped would make a project look like a root, and no reader could tell that
from a project that genuinely has no parent.

Rollups are computed under the project's own signed `rollup_policy`, so two
readers of one project compute the same number. Tasks and subprojects are
deduplicated by canonical id: a task in a project and in its child is counted
once. The counters are:

- every included task's status category, plus separate deleted and archived
  counts;
- an actionable denominator that excludes deleted, archived, and canceled tasks,
  because none of them is work anyone can still do;
- a completed numerator that is both numerator and denominator;
- progress in parts per million, `floor(numerator × 1_000_000 / denominator)`,
  and zero when the denominator is zero.

Subproject counters use the status mapping in section 5.2. Archived subprojects
are excluded unless `include_archived_subprojects` admits them, and never enter
the denominator. Task progress and subproject progress are reported separately
and MUST NOT be combined into one figure: a blended percentage would count the
same finished work twice.

Roadmap order is `(scope, roadmap_rank, project_coordinate)`, where scope is the
project's team when it names one and its repository otherwise. Rank collisions
are legal — ranks are chosen by callers, not allocated — and tie-break by
coordinate, so two readers of one generation agree with no allocator and no
reservation. Archived entries are excluded by default.

A graph, rollup, or roadmap answer is authoritative only when the project
revisions, the health folds, the task membership, and the relay coverage it
rests on are all settled.

### 5.3 Cycles

This section is frozen. `manifest.cycle.v1` is a closed schema: a field may not
be added, removed, or given a second meaning without a new schema name.

A `cycle` entity carries the closed `manifest.cycle.v1` payload. A cycle is a timebox of one to eight whole weeks that work is planned into. Its generic ID is the cycle ID, and its generic scope is exactly one of:

| Plans for | `scope` | `d` |
|---|---|---|
| a team | that kind-30910 team coordinate | `cycle:<encoded-team-coordinate>:<id>` |
| a repository that runs no teams | the kind-30617 repository coordinate | `cycle:<encoded-repository>:<id>` |

The scope rule is the workflow-configuration rule. A task naming a team may join only that team's cycles; a teamless task may join only repository-scoped cycles. There is no fallback between the two and no merge, so no precedence rule is required. The scope's team MUST be anchored in the payload's `repository`.

`cycle_coordinate` is the stable identity fixed by the root revision. On a root revision it MUST equal the coordinate the signing author produces for that scope and ID. A later revision MAY be signed by a different authorized key — a new lead or a delegated device — but MUST carry the same `cycle_coordinate` and an explicit `previous_event_id`. The sequence number is deliberately not the identity: it is the human-facing ordinal, and every task's `cycle_id` names the coordinate. Concurrent roots for one logical identity converge under `(created_at, event_id)`; non-winning roots and their lineages are retained and marked `cycle_identity_conflict` rather than discarded.

Bounds and normalization:

- `id` uses the team-policy identifier rule and its 64-byte bound; `name` is canonical UTF-8 of 1–128 bytes with no NUL, CR, LF, or TAB; `description` is canonical UTF-8 of at most 4 KiB with no NUL or CR, and MAY contain LF.
- `creator` is a required lowercase public key. It is immutable and confers no authority: a signed grant does.
- `action` is one of `create`, `update`, `close`, `rollover-successor`, or `rollover-close`. It is signed rather than inferred, because a rollover's closing revision and an ordinary close are otherwise indistinguishable, and because the action selects the exact registry method a grant must scope to. A root action (`create`, `rollover-successor`) MUST NOT carry `previous_event_id`; every other action MUST.
- `time_zone` names are compared as strings. Two spellings of one zone — `America/Los_Angeles` and its legacy link `US/Pacific` — are therefore different values, and a scope's sequence chain MUST use one spelling throughout. A chain that changes spelling is refused rather than silently reconciled.
- `time_zone` is a canonical IANA zone name. `UTC` is allowed; `Local`, abbreviations, and unknown names are refused, because a zone that names the reader's machine would start the same signed cycle at a different instant for every reader.
- `start_date` and `end_date` are strict `YYYY-MM-DD` local dates. `end_date` is exclusive. The duration MUST be exactly 7, 14, 21, 28, 35, 42, 49, or 56 days.
- `cooldown_days` is `0..28`. It is the gap this cycle leaves before its successor starts.
- `sequence` is `1..2^31-1`. Sequence 1 MUST carry neither predecessor field; every higher sequence MUST carry both `predecessor_cycle` (a cycle coordinate in the same scope, and not itself) and `predecessor_event_id`.
- `capacity_points`, `scope_target_tasks`, and `scope_target_points` are optional, `0..1_000_000`. They are signed planning thresholds a reader reports against, never admission limits: a cycle over its target is a fact worth showing, not a reason to refuse the next task.
- `rollover_policy` is `none`, `unfinished`, or `unfinished-except-opt-out`. `auto_assignment` is `disabled` or `on-enter-started`.

The action is a tagged union over the optional structures, and each rule is enforced at validation rather than left to the publisher. Without this, an `update` carrying a `close_snapshot` would become terminal while being authorized under `cycle/update` rather than the separately scoped `cycle/close`:

| Action | `rollover_intent` | `close_snapshot` | `close_snapshot.rollover_result` |
|---|---|---|---|
| `create` | forbidden | forbidden | n/a |
| `update` | forbidden | forbidden | n/a |
| `close` | forbidden | required | forbidden |
| `rollover-successor` | required | forbidden | n/a |
| `rollover-close` | forbidden | required | required |

A `rollover_intent`'s `predecessor_cycle` and `predecessor_event_id` MUST equal the revision's own sequence-chain pins, so the chain and the rollover cannot describe two different transitions. A command and its signed action MUST agree, and an action whose command does not exist in this contract revision is refused rather than published under an adjacent authority.

There is no cycle archive, delete, cancel, reopen, or configurable cycle status in this contract revision. A close revision is terminal: only byte-identical resubmission is accepted afterwards. Across a succession, `cycle_coordinate`, `id`, `repository`, `team`, `creator`, `sequence`, both predecessor pins, `time_zone`, `start_date`, `end_date`, and `cooldown_days` are immutable — tasks were planned into these dates, and a revision that moved them would restate what "in this cycle" meant for work already done. A successor may change only planning intent: name, description, targets, rollover policy, and the auto-assignment rule.

#### 5.3.1 Phase

A cycle's phase is derived from its signed fields and the reader's evaluation instant, converted into the cycle's own `time_zone`. It is never stored, so no state change is published at midnight and two readers of one revision at one instant agree.

| Phase | Condition |
|---|---|
| `closed` | the revision carries a `close_snapshot` |
| `upcoming` | the local date precedes `start_date` |
| `current` | `start_date <= local date < end_date` |
| `past` | the local date is at or after `end_date` and the cycle is not closed |

`closed` supersedes every time-derived phase: the signed close states that the timebox is over, and a reader calling it `current` because today falls inside its dates would contradict the signature.

#### 5.3.2 Sequence chain

Sequence allocation is event-expressible and therefore verifiable. Each cycle past the first pins the coordinate and the exact retained revision of the cycle numbered one lower in its scope. Between a predecessor and its successor:

- the scopes MUST be equal;
- `predecessor_cycle` MUST name that predecessor;
- the successor's `sequence` MUST be exactly one higher;
- the chain MUST keep one `time_zone`, because adjacency is computed in local dates;
- the successor's `start_date` MUST equal the predecessor's `end_date` plus the predecessor's `cooldown_days`.

Two clients that both believe they are creating cycle 7 therefore produce two signed events whose conflict is visible to every reader, rather than two rows a database silently numbered 7 and 8. Duplicate claims on one sequence, gaps, and unresolved predecessors are retained and reported (`cycle_sequence_conflict`, `cycle_sequence_gap`, `cycle_predecessor_unresolved`); a deterministic display winner keeps readers agreeing on what to show but is never authoritative, and a mutation requiring settled cycle evidence fails closed on any of them.

#### 5.3.3 Close snapshot: velocity source facts

A closed cycle's velocity cannot be recomputed later, because membership is the task's own mutable scalar: by next quarter the tasks that were in this cycle have moved on, completed elsewhere, or been deleted, and a figure derived from today's membership would answer a different question every time it was asked. The terminal revision therefore signs `close_snapshot`, carrying `closed_at`, the exact `evidence_generation`, up to 1,000 canonically sorted per-task facts, the `initial_scope`, `final_scope`, and `completed_scope` aggregates, exclusion counts, the sorted evidence frontier with its digest, and a digest of the canonical facts.

Every aggregate carries all six fixed `StatusCategory` buckets in canonical order, each with a task count, an estimated-task count, and a point sum, and its totals MUST equal the sum of its buckets. Estimated tasks are counted apart from points because a nil estimate is not a zero-point task: it is a task nobody sized. Cycles introduce no status vocabulary of their own; the states their work moves through are the task states a configured workflow already governs.

The three aggregates are reductions of the same signed facts, all measured at the close cutoff, over exactly these task sets:

| Aggregate | Tasks |
|---|---|
| `initial_scope` | every task whose signed `cycle_id` names this cycle at the cutoff, in all six categories — the denominator |
| `final_scope` | those of them that are still live work: neither deleted, archived, completed, nor canceled |
| `completed_scope` | those of them that are completed and neither deleted nor archived |

All three are read at one cutoff rather than at the cycle's start, because membership is the task's own mutable scalar and this protocol revision defines no way to replay a task's membership at a past instant. A snapshot therefore states what the cycle held when it closed, what it did not finish, and what it did — each pinned to the frontier its numbers were read at, so any reader replaying the same events recomputes the same figures. Per-task "was this a member when the cycle started" evidence is the named extension point; it requires per-task replay and MUST arrive under a new schema name. That extension exists: `manifest.cycle-start-scope.v1` replays each candidate task's own retained operations through the same materializer the live projection uses, applying only what was signed at or before the cycle's start instant (midnight in the cycle's own zone), and reports the scope the cutoff narrowing hides as `departed_scope`. Candidates are discovered from the cycle's own membership operations — the §5.3.5 rule that a departure names its cycle in `targets` is what makes departed work discoverable. The record is derived and verified beside a close (`VerifyStartScopeFacts` mirrors the close's digest discipline, likewise excluding `evidence_generation`); it never alters a close snapshot, and a reader ignoring it recomputes byte-identical closes. A source that cannot replay simply omits it — the extension is never a precondition for signing a close.

Each task appears at most once in `task_facts`: the task ID is the unique key, duplicates are refused, and the facts are sorted by it. A fact is never both `eligible` and `excluded`, because a reader would otherwise have to guess which counter the task belongs in. A nil estimate contributes to the task and unestimated counts and zero points.

`facts_digest` covers the canonical facts, all three aggregates, the exclusion tallies, and the evidence frontier. A verifier MUST recompute it over the facts a snapshot actually carries before comparing it to its own: comparing the two digests alone would accept inflated aggregates carrying an honest digest copied from elsewhere.

`facts_digest` MUST NOT cover `evidence_generation`, and a verifier MUST NOT compare a submitted `evidence_generation` to its own. A generation identifier names a local projection: two workspaces holding the identical signed corpus name their projections differently and always will, because the name is a function of when the rebuild ran. A digest covering it would be a digest no two workspaces could agree on, and an equality check over it would refuse every close a coordinator did not itself derive — which is the opposite of what this section requires when it says any reader replaying the same events recomputes the same figures. `evidence_generation` remains in the payload as provenance: it says which local projection produced a reading, and it is not evidence any other reader is asked to check. What pins a reading across workspaces is content — the evidence frontier with its digest, and each fact's own final frontier digest.

`task_facts` holds at most 1,000 entries, and the entity as a whole is bound by the kind-30910 data limit. A cycle whose eligible membership exceeds either bound cannot be closed in this contract revision — it fails closed rather than publishing a partial velocity record. A chunked, content-addressed snapshot is the named extension point for that case, and it MUST arrive under a new schema name rather than as a new field on `manifest.cycle.v1`.

The exclusion vocabulary is `deleted`, `archived`, `completed`, `canceled`, `rollover-opt-out`. Missing evidence is deliberately not in it: a task whose history, checkpoint, workflow, or relay coverage has not arrived aborts the close or rollover before anything is journaled, because recording an unknown as an exclusion would bake a synchronization gap into a signed velocity fact forever.

#### 5.3.4 Rollover

A rollover is one transition published as three kinds of signed event: the successor cycle, one ordinary task operation per moved task, and the terminal revision of the source.

A `rollover-successor` revision carries `rollover_intent`, naming the predecessor being closed, the policy, and the manifest digest identifying the whole transition; its pins MUST agree with the sequence chain's, and its schedule MUST satisfy the chain rule, so a rollover cannot produce a successor the chain then refuses. The matching `rollover-close` revision carries `close_snapshot.rollover_result` under the same manifest digest, naming the successor's exact event and the sorted task IDs actually moved. The two revisions therefore point at each other, which is what makes a half-published rollover recognisable as one transition rather than two unrelated cycles.

The manifest digest is `FrontierDigest` over `["cycle-rollover.v1", source cycle, source revision, successor cycle, policy, sorted moved task IDs]`. It is a function of the decided plan, so a retry of the same plan produces the same digest and a changed plan cannot reuse it.

Eligibility is fixed and workflow-aware. Live work in `triage`, `backlog`, `unstarted`, and `started` moves; `completed`, `canceled`, deleted, and archived work does not, and each exclusion is named in the facts. The policy decides only whether anything moves at all (`none` moves nothing) and whether a task's own signed opt-out is honoured (`unfinished-except-opt-out`). A task opts out by carrying task metadata `manifest.cycle_rollover = "exclude"`; the key is task metadata rather than cycle state because the decision belongs to the task. A rollover moves at most 256 tasks; more fails before anything is signed rather than truncating the manifest.

Every moved task's operation carries import metadata with the manifest digest as its batch and `source = "cycle-rollover"`, so a reader recognises one rollover's children as one transition.

Publication is not atomic — no relay offers that. What atomicity exists is preparation and journaling: the group is decided against one complete generation and journaled whole or not at all, ordered successor first, task moves in task-id order, closing revision last. A reader that sees the closing revision knows every move it names was journaled before it; a reader that sees only the successor knows the source has not closed. A retry of the same command resumes the byte-identical children rather than deciding again, and a task that leaves the cycle after preparation makes the group incomplete rather than silently moving work somebody else reassigned — recovering from that needs a new command, not a regenerated plan.

#### 5.3.5 Cycle membership

A task belongs to a cycle by naming that cycle's stable coordinate in its own scalar `cycle_id`. No cycle entity or projection stores member task IDs, so there is no second copy to disagree with the task.

`cycle_id` is a scalar and not an observed-remove set, unlike `project_ids`. A task is in at most one cycle, so two concurrent assignments are a genuine conflict resolved by the task's own last-writer rule rather than a union that would put one task in two cycles' velocity at once. Moving a task between cycles is therefore one signed write, not a removal and an addition: a task is never in two cycles, not even for the instant between two operations.

Membership is written by exactly one convention:

- assign: `field/set` with `field=cycle_id`, a JSON string value equal to the stable cycle coordinate, and exactly that coordinate in `targets`;
- depart: `field/clear` with the same field, exactly the cycle being left in `targets`, and no value.

The target and the value are read by different consumers — a relay indexes the target, the materializer writes the value into `TaskStateV3.CycleID` — so an operation in which they disagree is invalid. A departure names the cycle it leaves so the change stays discoverable by that cycle at all.

A task may join only a cycle in its own scope: a task naming a team joins that team's cycles, a teamless task joins repository-scoped ones. Upcoming and current cycles accept membership; past and closed ones do not, because their velocity is about to be recorded or already has been.

#### 5.3.6 Auto-assignment

A cycle whose `auto_assignment` is `on-enter-started` claims an unassigned task when an authorized mutation moves it from a non-started category into `started`. The result is an ordinary signed `cycle_id` write in the same mutation, never a projection side effect: a reader verifying why a task is in a cycle sees one signed statement whether a person or the rule decided it.

The rule is consulted only when the mutation's own lifecycle decision crosses into `started`. An explicit `cycle_id` in the caller's mutation always wins and suppresses it; a task already in a cycle keeps it; a scope running no cycle at that instant assigns nothing. Each of those is a named skip. Evidence that has not settled aborts the whole mutation rather than silently skipping an enabled rule, because a quiet skip would leave the task outside its cycle with nothing downstream to notice.

#### 5.3.7 Cycle authority

All positive authority comes from the anchor repository owner or from a signed grant; a local policy file can only narrow it. The signed `action` selects the method:

| Action | Method |
|---|---|
| `create` | `cycle/create` |
| `update` | `cycle/update` |
| `close` | `cycle/close` |
| `rollover-successor`, `rollover-close` | `cycle/rollover` |

A non-owner signer needs a complete, active, unexpired grant intersecting the exact repository, the exact team when the cycle names one, and that method, whose effective roles are administrative (admin, operator, maintainer, organization admin, organization owner, or team lead). Beyond the grant, a root revision signed by a non-owner MUST name the grant chain's resolved **root principal** as its `creator`. Narrowing is applied to that principal rather than to the key that signed, so a delegated device acts as its principal instead of being refused for delegating, and a creator who never signed anything is refused. The rule applies to roots only: a later revision may legitimately be signed by another authorized key, and the `creator` it carries is the immutable record of who opened the cycle rather than a claim about who is writing now. Task membership and auto-assignment additionally require `cycle/add-task` or `cycle/remove-task` alongside ordinary task write authority: a signer able to edit a task must not thereby be able to move it between two teams' velocity records. Nothing in the payload — the team it names, the creator it names, the sequence it claims — confers authority.

The caller signs the complete entity before submitting `cycle/create`, `cycle/update`, `cycle/close`, or `cycle/rollover`; the service verifies authorization, that the payload's `previous_event_id` and the caller's expected event ID both name the projected current revision, and that the succession rules hold, then journals and publishes that exact event without rewriting or re-signing it. A command and its signed action MUST agree.

For `cycle/close` and `cycle/rollover` the service additionally re-derives the velocity facts and, for a rollover, the whole manifest from its own index, and refuses anything it does not compute identically. A velocity record is therefore a number both the author and the service derived from the same events, rather than one the author asserted.

A `molecule-run` entity carries closed `manifest.molecule-run.v1` data. It binds a stable run/instance identity to exact formula, proto, and plan digests plus immutable sorted step/edge bindings. Only lifecycle state and its strictly increasing revision evolve; task progress and readiness are derived elsewhere and are not embedded. Its generic identity is repository scope, run ID, and `d=molecule:<encoded-repository>:<run-id>`.

The agent-session family (`session/start`, `session/update`, `session/end`) is the execution family's counterpart for the session an agent works within: one session spans the attempts made inside it, so it starts, changes status, and ends on its own timeline. Update and end require a causal start, and a transcript is an ordinary artifact reference rather than an embedded log.

The quality family states a requirement and its answer separately, as the review family does. `quality/require` says a quality gate must be satisfied before the task closes and therefore carries no source, no evidence, and no checked instant; `quality/respond` names the source that decided and is stamped with when. Answering requires the gate capability; requiring does not.

A task artifact takes one of two forms. A **content-addressed** artifact carries a URL and the lowercase SHA-256 of what that URL serves, and both are required together. A **reference** artifact carries neither and names something this protocol does not host -- a commit, a test run, a review record, an event ID -- in a canonical UTF-8 `reference` of at most 512 bytes. The forms are distinguished structurally rather than by `kind`, which is a category; a partial content address is neither form and is invalid.

`gate/respond` retains the existing kind-1900 gate domain. Its typed value is `manifest.gate-response.v1` with run ID, gate ID, `approved` or `rejected`, bounded optional detail, and an expected proof revision. The operation task ID names the source task and its sorted `parents` are the asserted canonical gate frontier; task field, set, dependency, and checkpoint selectors are forbidden. The caller signs this operation, the command signer must match, and the service journals/publishes the exact unchanged event. Later responses must causally extend the indexed frontier; ordinary progress never creates a run snapshot.

When a task materializer observes that gate-domain event, it records a current `quality_gate` summary: `decision` becomes `state`, the authenticated event signer becomes `source`, `detail` becomes `reason`, and the event time becomes `checked_at`; the response establishes `required:true` and carries no task evidence. This is a projection, not a second wire shape. The canonical gate append stream remains authoritative for run ID, gate ID, and expected proof revision, while the dedicated gate projection owns frontier/proof applicability.

### 5.4 Saved views and per-user view intent

This section is frozen. `manifest.saved-view.v1` and `manifest.view-user-intent.v1` are closed schemas: a field may not be added, removed, or given a second meaning without a new schema name.

A saved view is a signed declarative question about tasks. It carries a bounded Boolean filter over materialized task state, an ordering, an optional grouping, and a display configuration. It MUST NOT carry executable code, a query language, SQL, a backend expression, or a credential: a relay-direct client is expected to evaluate the view itself, so everything needed to answer it is either in the signed payload or in the task state that payload names. A view never records its member tasks; membership is derived at an explicit evaluation instant from an explicit fact snapshot.

#### Identity, scope, and discovery

A saved view has exactly one immutable scope:

| Scope | `scope_token` (generic `scope` and `a` tag) | `team` | `visibility` | Opened by |
|---|---|---|---|---|
| `personal` | the kind-30617 repository coordinate | absent | `personal` | `create` |
| `team` | that kind-30910 team coordinate | equals `scope_token` | `team` | `share` |
| `repository` | the kind-30617 repository coordinate | absent | `repository` | `share` |

The generic entity ID is `<scope>.<view-id>`, so `d` is `view:<encoded-scope-token>:<scope>.<view-id>` and the single `a` tag equals content `scope` exactly as for every other family — this family takes no exception to that rule. The scope prefix is required: a personal and a repository view are both anchored at the repository, so without it one author's `view:<repo>:triage` would be a single replaceable event that two different authorization rules claim to govern.

`view_coordinate` is the stable identity. Its author component is the root principal, which need not be the signer of a later revision, and `owner` MUST equal it. Payload fields never confer capability: anchoring a personal view at the repository makes it discoverable there, and nothing more. A team view's team MUST be anchored in the payload `repository`.

Visibility is an authorization boundary, not encryption. A personal view is plaintext on the relay; the claim is that services and clients honouring this contract do not show it to others. Private task content remains client-side per §8 of the design; a reader that cannot decrypt a task's text reports that predicate as unknown rather than unmatched.

#### Lifecycle

`action` is `create`, `share`, `update`, or `delete`, and it is signed rather than inferred because it selects the registry method a grant must scope to.

- `create` opens a personal lineage; `share` opens a team or repository lineage and MAY pin `source_view`/`source_view_event_id` as provenance. Both provenance fields are set together or not at all, the cited view MUST be anchored in the same repository, and the shared entity carries its own complete filter — the citation is never a dependency.
- `update` and `delete` MUST name `previous_event_id`. Identity, scope, scope token, team, owner, and visibility are immutable across revisions: re-scoping a view changes which rule authorizes it, so it is a new identity created by `share`, never an update.
- `delete` is a terminal signed tombstone. Nothing is erased, the revision history stays readable, and the tombstone MUST NOT carry a filter, sort, group, display, or description. A deleted identity is spent: it accepts no successor and cannot be restored in v1; recreating means a new stable ID.

#### Bounds

| Element | Bound |
|---|---|
| `id` | canonical lowercase identifier, at most 64 bytes |
| `name` | trimmed non-empty UTF-8, at most 128 bytes |
| `description` | canonical UTF-8, at most 4 KiB |
| whole payload | at most 96 KiB canonical JSON |
| `filter` | at most 256 nodes, depth 16, and 64 KiB canonical JSON |
| `and` / `or` | 2..32 children, sorted by canonical subtree digest, duplicate subtrees refused |
| `not` | exactly one child |
| predicate value sets | 1..64 sorted unique values |
| full-text terms | 1..32 sorted unique normalized terms of at most 64 code points |
| `sort` | 0..3 keys, order significant, fields unique |
| `display.columns` | 1..16 unique columns, order significant, `title` exactly once |
| graph `depth` | 1..16 |
| relative date bounds | ±3650 local days |

Sets are sorted and duplicate-free; ordered collections — sort keys and display columns — keep their order and are only checked for duplicates. An empty collection normalizes to absent. Unknown schema versions, entity types, node kinds, fields, operators, enum cases, and top-level fields fail closed.

#### Filter grammar

`filter` is a tagged union of `and`, `or`, `not`, and `predicate`. An absent filter means every task in the repository; it is a documented meaning rather than an empty conjunction, because an `and` with no children would mean both "true" and "somebody dropped my predicates".

| Field | Operators | Value semantics |
|---|---|---|
| `status`, `issue-type` | `in` (`is-missing` for `issue-type`) | canonical lowercase text |
| `status-category` | `in` | the six fixed categories |
| `assignee` | `in`, `is-missing` | case-preserving bounded identity |
| `priority` | `in` (`numbers`), `is-missing` | P0..P4 |
| `labels` | `contains-all`, `contains-any`, `is-missing` | bounded label values |
| `created-at`, `updated-at`, `due-at` | `range`, `is-missing` | half-open `[from,to)` |
| `project`, `cycle`, `team` | `in`, `is-missing` | coordinates anchored in this repository |
| `full-text` | `all-terms` | normalized literal terms, never a query string |
| `dependency-to`, `dependency-from` | `traverse` | bounded reachability over a sorted relation set |
| `descendant-of`, `ancestor-of` | `traverse` | bounded task-hierarchy traversal, no relations |

A field/operator pair absent from this table is refused; there is no default operator. `dependency-to` MAY name an external addressable coordinate only at depth 1, because such a target is a leaf in the snapshot; `dependency-from`, `descendant-of`, and `ancestor-of` take local task IDs only.

Date bounds are absolute Unix seconds or an offset in local days, exactly one of the two, and at least one bound is required. A relative bound is resolved once, against one explicitly supplied evaluation instant, in the view's required canonical IANA `time_zone`; `Local` and non-canonical spellings are refused. Full-text terms are stored already normalized by the tokenizer in `internal/search`: matching requires every term, and ranking, matched fields, and snippets reuse that same package. `relevance` sorting is valid only when the filter contains exactly one full-text predicate and that predicate is not negated.

#### Evaluation semantics

Evaluation is three-valued: true, false, and unknown, composed by strong Kleene rules. Unknown means the facts in hand cannot settle the question — an incomplete task projection, an incomplete dependency snapshot, text the reader cannot decrypt, a hierarchy that leaves the snapshot or loops. Unknown is never rounded to false. A proven false still settles a conjunction and a proven true still settles a disjunction, so one unreadable task does not poison a whole result. A graph predicate's positive answer stands over an incomplete snapshot; its negative answer does not.

`is-missing` is true only for an absent scalar, a nil timestamp, or an empty collection, and it is not the negation of `in`: `NOT(in)` is also true for a present value that was not listed. A deleted task is out of every view and no negation resurrects one.

Ordering is total: the declared keys, each with a direction and an absolute `nulls-first`/`nulls-last` placement, followed by the mandatory `task_id` ascending tie-break that no view can override. An absent `sort` means `updated-at` descending, nulls last. Grouping places a task in one bucket, or in every project bucket it belongs to, without changing membership; the missing bucket always sorts last in either direction. Display configuration — layout, columns, density, subtask and empty-group hints — never affects membership. A `board` layout requires a grouping.

A run is complete only when no task is unknown, no coverage gap is open, and no entity family the view filters, sorts, or groups by is qualified. An incomplete run is refused unless the caller explicitly accepts a qualified answer, in which case it returns proven matches plus the sorted unknown task IDs and is never labelled exhaustive. Evaluation evidence (`manifest.view-evaluation.v1`) names the repository, generation, view coordinate, revision and payload digest, evaluation instant and zone, counts, completeness with stable reason codes, and the input and result digests. The reference implementation is `internal/savedview`; its golden vectors in `internal/savedview/testdata/v1` are the corpus any other implementation, including a browser port, is proven against. A SQL or full-text index may only produce candidates; it never defines matching, ranking, ordering, or completeness.

#### Per-user view intent

`manifest.view-user-intent.v1` holds one principal's own state about one saved view: whether they favorited it and whether they subscribed to it. It is a separate owner-authored entity because a shared view has one signed revision and many readers — a favorite stored inside the view would make marking your own favorite a rewrite of everybody else's view.

Its generic scope is the referenced view's anchor repository and its generic ID is the lowercase SHA-256 of `view_coordinate`, so `d` is `view-intent:<encoded-repository>:<intent-id>` and one principal has exactly one intent per view. `owner` equals the coordinate author. `action` is `favorite`, `unfavorite`, `subscribe`, or `unsubscribe`; only `favorite` and `subscribe` may open a lineage, because turning off something that was never on is not a statement anybody made. Every revision carries the complete state, so changing one half never silently clears the other.

A subscription pins the exact `view_event_id` it subscribed to and names one target: `principal`, which MUST be the owner, or `slack-channel`, which carries only an opaque lowercase `channel_ref` of at most 128 bytes matching `[a-z0-9][a-z0-9._/-]*`. The schema is closed, so there is no field a URL, webhook, or token could be written into. An unsubscribe retains the disabled target so "never subscribed" and "unsubscribed" stay distinguishable. This entity records intent only: delivery, inbox state, read marks, and worker cursors belong to the notification workstream.

Because a revision carries the complete state rather than a delta, a successor MUST restate the half its own action is not about: a `favorite` may not change the subscription, and a `subscribe` may not change the favorite. A service refuses such a successor rather than preserving the other half on the author's behalf, because preserving it would mean publishing bytes nobody signed.

#### Membership-delta evidence

`manifest.view-membership-delta.v1` is derived evidence, not signed state: it is recomputed from two evaluated states rather than published, and it is never a kind-30910 entity. It answers exactly one question — which tasks entered and which left one view revision's membership between two states of the world — and it is deliberately incapable of answering any other. There is no recipient, channel, schedule, delivery status, or cursor anywhere in its shape.

| Field | Meaning |
|---|---|
| `repository`, `view_coordinate`, `view_event_id`, `view_digest`, `time_zone` | the one revision both sides answer |
| `from`, `to` | each side's `generation_id`, `evaluated_at`, `input_digest`, `result_digest`, `task_count`, `match_count` |
| `entered`, `left` | sorted task IDs |
| `unchanged` | count of tasks that matched on both sides |
| `digest` | lowercase SHA-256 of the canonical JSON with `digest` empty |

Both sides MUST evaluate the same revision — same coordinate, same event ID, byte-identical payload — because a revised view asks a different question and the difference between two answers to two questions is not a delta. Both sides MUST be exhaustive: an incomplete side, on either end, is a refusal, since "this task entered" and "this task could not be read last time" are different facts and the consumer of this evidence notifies people. Neither side may be paged. The two sides may share a generation — a relative date such as "due today" changes membership with no index change at all — but `to.evaluated_at` MUST NOT precede `from.evaluated_at`, or every task that left would be reported as having entered. A recomputation of the same delta produces the same digest, which is what lets a consumer verify evidence it was handed instead of trusting it.

### 5.5 Notification preferences and inbox state

Both families are owner-authored, repository-anchored kind-30910 entities following the per-user view-intent precedent. The principal is carried exactly once, by the coordinate's author; repeating it in the `d` id would give one document two addresses and let a client address somebody else's state under its own key.

#### Notification preferences

`manifest.notification-preferences.v1` is one principal's own statement about what they want to hear about and where. Its generic scope is the anchor repository and its generic ID is always `current`, so `d` is `notification-prefs:<encoded-repository>:current`. `owner` equals the coordinate author. The only `action` is `set`: a revision always carries the complete state, because a partial "add a mute" would leave the meaning of every field it omitted undefined.

| Field | Rules |
|---|---|
| `enabled` | the master switch; enabled preferences MUST declare at least one route |
| `routes` | at most 8, sorted and unique by `(channel, target_ref)` |
| `mutes` | at most 128, sorted and duplicate-free |
| `task_subscriptions` | at most 512 sorted unique canonical task IDs |
| `project_follows` | at most 256 sorted unique project coordinates in this repository |
| route/mute `rules` | at most 6 sorted unique rules; **empty means every rule** |

A route names a `channel` and, for every channel but `inbox`, an opaque lowercase `target_ref` of at most 128 bytes matching `[a-z0-9][a-z0-9._/-]*` — the same grammar a view subscription's `channel_ref` uses, shared so neither can drift into accepting a URL. Signed preferences are readable by everyone who can read the entity, so a credential can never be written into one; an adapter resolves the reference out of band.

`schedule` is `immediate`, `paused`, `daily`, or `weekly`. `immediate` and `paused` forbid a zone, minute, and weekday. `daily` requires a canonical IANA `time_zone` and a `minute` in `0..1439`; `weekly` additionally requires a `weekday` in `mon`..`sun`. Only `immediate` executes in this contract revision: `paused` deliberately suppresses, and `daily`/`weekly` are frozen declarative extension points that produce a stable `schedule-not-supported` omission and no delivery. A batched preference that quietly behaved like `immediate` would deliver exactly the interruption its owner asked to have batched.

A mute's `subject_type` is `all`, `task`, `project`, `view`, `team`, or `actor`. `all` forbids a subject; every other type requires one matching its own grammar. Mutes are evaluated before routes, because turning something off is the statement a person expects to win.

**Absent preferences are not disabled preferences.** A principal who has published nothing is governed by a virtual default — enabled, one immediate `inbox` route, no mutes, no subscriptions, no follows — which is a real constructible document whose digest is pinned into the rule revision, so "derived under the default" is a checkable statement rather than a missing field.

#### Inbox state

`manifest.inbox-state.v1` is what one principal has done about their own notifications. It is **sharded**: one entity per notification plus one cursor entity per repository. A single mutable blob would make "I read this on my phone" and "I snoozed that on my laptop" contend for one replaceable revision, so one of the two would be lost rather than merged.

Its generic scope is the anchor repository and its generic ID is the bucket, so `d` is `inbox:<encoded-repository>:<bucket>`. A bucket is either `item-<64-lowercase-hex-idempotency-key>` or `cursor-inbox`. The item bucket is derived from the idempotency key, not from a delivery event, so a client-derived notification and a delivered one land in the same bucket.

`action` is `read`, `snooze`, `dismiss`, or `advance`. The first three require an item bucket; `advance` requires `cursor-inbox`.

The instant rule binds the field the revision's own action sets, and only that one. A `read` revision's `read_at` and a `dismiss` revision's `dismissed_at` MUST equal the outer event `created_at`; a `snooze` revision's `snoozed_until` MUST be strictly after it and at most 366 days later. A read mark that could name any instant would let a client backdate having seen something without touching the signature.

Every other timestamp a revision carries was set by an earlier revision and is being preserved, which succession requires. Those MUST NOT be later than the outer `created_at`: a snooze preserving a read mark it did not make must carry the one that was actually signed, not a fresher one. Binding them to this revision's own instant instead would make every legal successor impossible to write.

A cursor is the tuple `(occurred_at, source_event_id, rule_revision, channel, idempotency_key)` in that total order, where `occurred_at` is the **source** event's signed instant — so a worker catching up a day late does not reorder somebody's inbox around whenever it happened to run. A successor cursor MUST advance strictly; one that could stand still would re-deliver a prefix of the stream at every restart.

**Multi-device semantics.** Every mutation uses exact predecessor CAS, and a revision may only move the field its own action names — everything else it carries MUST equal what it replaced. A snooze published by a device that had not yet seen another device's read mark is refused rather than quietly rolling it back; the losing device rereads the winning revision and retries. Dismissal is terminal for its item: reviving a dismissed notification would put the same thing in one inbox twice with no way to tell which state is current. Absence means active and unread, so a notification nobody has touched costs no signed event at all.

**Presentation precedence** is frozen: `dismissed` → `snoozed` → `read` → `unread`. An item is read when it carries a read mark or when the last-seen cursor is at or beyond its position. Snooze expiry is a function of the evaluation instant and needs no successor event, and its boundary is half-open: at `evaluated_at == snoozed_until` the snooze has expired.

### 5.6 Intake requests and intake configuration

This section is frozen by revision. `manifest.intake-request.v1`, `manifest.intake-configuration.v1`, and `manifest.intake-decision.v1` remain closed schemas: a field may not be added, removed, or given a second meaning without a new schema name. Protocol revision 2 deliberately adds `triage/withdraw` with `manifest.intake-decision.v2` and no other V2 action. The resulting `triage` vocabulary is closed again — including `triage/admission-set`, which ships no command that builds one — because an operation-name addition is forward-incompatible for every deployed reader rather than silently additive.

An intake request is the submission surface, and it is **the only entity family a non-writer may author.** That is its purpose: a customer, an outside contributor, or an agent holding no grant must be able to state a request in signed form, or the only way into a repository's work queue runs through somebody who already has write access. The same requester may later author only the narrowly bounded `triage/withdraw` operation against that request. Submission is bounded by the repository policy's intake settings rather than by the writer list, it fails closed when no owner has opted in, and a submission that fails the admission test is quarantined rather than dropped.

An `intake` entity uses the repository coordinate as generic `scope`, its intake ID as generic `id`, and `d=intake:<encoded-repository>:<intake-id>`. It is anchored at the repository rather than at a team or a project because triage is where a request is assigned to either of those: anchoring at a destination would require a requester to know the answer to the question they are asking. Its author is the submitter, so the coordinate names them — which is exactly why triage decisions are operations (section 4.9).

`manifest.intake-request.v1` carries `schema`, `repository`, `policy`, `policy_event_id`, `intake_id`, `source`, `requester`, `title`, optional `body`, `form`, optional `sla_policy` with `configuration_event_id`, and optional `supersedes_intake`.

**The proposal/accepted distinction is structural.** There is no triage state in this schema, no disposition, no linked task, and no merged-into reference — not as fields that validation refuses, but as fields that do not exist. A document labelled `manifest.intake-request.v1` is a request and can only be a request, so there is no shape a requester can sign that asserts a triager accepted them. Decided state is the deterministic fold of the `triage` operation stream and lives only in the projection.

`intake_id` is the lowercase SHA-256 of the canonical payload with `intake_id` empty — it is **derived, not chosen**, and that is what turns the audit guarantee from a convention into a structural fact. Dropping in-place corrections is not enough by itself: with a chosen identifier nothing stops a submitter from publishing different words at the same replaceable coordinate, and relays retain only the newer event, so a decision pinning the revision a triager actually read would point at content nobody can fetch. Binding identity to content makes that impossible rather than merely discouraged: different words are a different coordinate, so a correction cannot displace the request it corrects.

Re-publishing the **same signed event** is idempotent. Re-*signing* the same payload is not: it yields the same coordinate and a new event ID with a later `created_at`, which wins ordinary replaceable resolution and may cause a relay to drop the earlier revision a decision had pinned. The identity binding stops different *words* from displacing a decided revision; it does not stop an author from re-signing identical words, and no conforming implementation may assume otherwise. Two submitters sending identical words derive the same identifier; that is harmless because the author participates in the coordinate, and it is why a projection MUST key on the coordinate and never on the identifier alone.

`source` is one of `self-service`, `agent`, `integration`, `email`, or `import`, and it is descriptive, never authorizing: an outside submitter choosing `integration` gains nothing, because admission is decided from the event's author. `requester` is a discriminated union of `{"type":"principal","pubkey":...}` and `{"type":"opaque","ref":...}` rather than two optional fields, which would admit a request naming both and leave a reader to decide which one counts. A `self-service` or `agent` request MUST name a principal requester equal to the event author — the rule is enforced at event validation, because a payload canonicalizer never sees who signed it. Every other source MUST name an opaque reference, precisely so nobody mistakes an unattested identity for a verified one: an adapter can assert any public key it likes and no signature stands behind it. An opaque reference uses the shared opaque-reference grammar, so it cannot express a URL, an address, a credential, or whitespace.

`form` carries at most 32 fields with lowercase machine-readable keys, values of at most 4 KiB each and 32 KiB together, and a complete canonical payload of at most 64 KiB. The aggregate caps exist because the per-field caps do not add up to a publishable event, and no protocol cap can promise that a given relay will accept one. Fields are sorted by key, so two clients that gathered the same answers in a different order sign the same bytes. When `template_ref` is present, `template_event_id` MUST pin an exact revision: form semantics resolved through a replaceable coordinate would let a later template revision retroactively change whether an already-signed request was well formed. Validating field keys and values against a template's definitions is specified in §5.7: the structural check here proves the pin, and conformance is evaluated only against that exact revision and never by falling back to the current one.

**There is no `previous_event_id` and no succession rule, and that omission is deliberate.** Nostr replacement is selected by `created_at`, not by a named predecessor, so an in-place correction would make the exact revision a triager decided unavailable from the relays that dropped it — precisely the audit property this family exists to have. A correction is therefore a new request under a new identity that MAY name the one it supersedes through `supersedes_intake`, and the derived identity makes that structural rather than advisory. A decision additionally pins the exact revision it decided, and a conforming projection MUST refuse a decision whose pinned revision it cannot resolve rather than applying it to whatever is current.

Whether `supersedes_intake` names *this* request is settled at event validation rather than in the payload canonicalizer, because only a full coordinate distinguishes a submitter's own earlier request from somebody else's request that derived the same content digest.

#### 5.6.1 Intake admission and quarantine

Admission is **derived, never authored.** Nothing in this contract lets anybody state that a submission is spam. A disposition is the conclusion of an owner-signed rule applied to a signed event, so a relay-direct client and a server-side projector reach the same conclusion from the same facts, and no reader has to trust a moderator's word for it.

Three outcomes stay distinct, because collapsing them is how a temporary indexing gap becomes a permanent accusation:

1. **Invalid** — malformed schema, tags, coordinates, or signature. Refused by structural validation.
2. **Unresolved** — structurally valid, but the applicable policy revision could not be resolved. An error, not a quarantine.
3. **Quarantined** — valid and evaluable, and it failed the owner's rule.

`manifest.repository-policy.v1` gains an additive `intake` object holding `mode`, an optional sorted unique `allowlist`, and an optional `min_difficulty_bits`. It is absent in policies written before this revision and resolves to `disabled`, so a repository accepts non-writer submissions only once its owner has said so. `mode` is one of `disabled`, `allowlist`, `anyone`, or `proof-of-work`; an unknown spelling is refused rather than degraded. Every field a mode does not use is forbidden rather than ignored, so a policy cannot carry an allowlist under `anyone` that a reader might one day start honoring. Because policy decoding is strict, a policy carrying `intake` is refused by binaries predating it: fail-closed, but a rolling-upgrade constraint.

Baseline admission is evaluated against **the policy revision in force when the request is projected**, not the revision the request pins. `manifest.repository-policy.v1` carries no repository field — the anchor is the entity scope — so a policy is supplied together with the claim about where it came from: the repository, the canonical policy coordinate, and the exact revision. That claim is checked as far as it is checkable (the coordinate must name the repository) and the resulting admission records the revision it was derived from, so a reader recomputes rather than believes it. A caller that cannot resolve the revision in force MUST report the admission unresolved rather than pass a guess. A request's own policy pin is audit evidence of what its submitter was told; deciding admission from it would let an outsider keep an obsolete permissive policy alive indefinitely by continuing to name it after the owner closed intake.

**Baseline disposition is therefore recomputed, not frozen at submission, and that cuts both ways deliberately.** An owner who closes intake re-quarantines requests already stored, and an owner who reopens it re-admits them. Disposition is a statement about what the repository allows *now*, not a mark burned into a submission; nothing in a submission's own past protects it from a later policy, and nothing in a past policy condemns it forever.

Repository owners and writers are admitted in every mode, including `disabled`: they can already author anything in the repository, so refusing their request would only move the same work to a different door. Otherwise `disabled` quarantines with `intake-disabled`, `anyone` admits, `allowlist` admits the event author when listed and otherwise quarantines with `submitter-not-allowlisted`, and `proof-of-work` evaluates NIP-13 evidence.

Proof of work is measured in leading zero **bits** of the event ID, never hexadecimal characters: counting nibbles would silently round every requirement to a multiple of four, making a declared difficulty of 21 either unreachable or trivially satisfied depending on which way an implementation rounded. A `nonce` tag MAY appear at most once and MUST carry exactly the nonce and the committed target difficulty — a bare `["nonce"]` is invalid rather than ignored; a commitment reporting only the difficulty a miner happened to reach would let luck stand in for intent. Quarantine reasons are `proof-of-work-missing`, `proof-of-work-target-too-low` when the declared target is below the repository minimum, and `proof-of-work-insufficient` when the event ID does not carry the work it declared. A malformed nonce tag is a refusal rather than a silently ignored one. Presence of work is never required for structural validity: whether it is required is a policy question, and failing it quarantines.

**Admission is derived once per projection pass.** A conforming projection resolves the policy revision in force once per repository and holds it immutable for the whole pass, rather than consulting a cache per request: an expiry partway through would judge some requests under the old policy and some under the new one, leaving one projection generation containing two policy epochs with nothing in the signed corpus to explain the difference. The projection records the exact policy revision admission was derived against, so a disagreement between two projections is attributable rather than mistaken for nondeterminism.

**"Quarantined, never dropped" has exact limits.** Admission failure does not make an event structurally invalid, and a conforming indexer retains it with its stable reason codes so a triager can list it and release a false positive. But quarantine is not deletion and not confidentiality: a quarantined request is a public kind-30910 event with public tags on every relay that stored it, no protocol can promise a relay retained it, and a node remains free to apply storage quotas and abuse controls. "Invisible to others" can only mean omitted from ordinary application queries; client-side filtering is not access control.

#### 5.6.2 Intake configuration and derived SLA

An `intake-configuration` entity uses the repository coordinate as generic `scope`, `current` as generic `id`, and `d=intake-config:<encoded-repository>:current`. It carries `manifest.intake-configuration.v1`: `schema`, `repository`, `policy`, `policy_event_id`, up to 16 `sla_policies` sorted unique by ID, and an optional `default_sla_policy` that MUST be one of them. Each policy declares `respond_within_seconds` and `resolve_within_seconds`, both positive, at most 365 days, and with resolution never shorter than response.

Service-level windows live here rather than in the repository policy for the same reason workflow configuration does: shortening a response window from three days to one is routine operational configuration, and folding it into the owner-signed authorization anchor would make every such edit a policy revision that every authorization decision then has to be re-pinned against. What stays in the policy is the part that is authorization — who may submit at all.

It MUST be signed by the repository owner. That is a structural check rather than a lookup: a kind-30617 coordinate names its owner, so a configuration signed by anybody else is refused without consulting any index, and a triager cannot set the windows they will be measured against. The coordinate is therefore fully determined by the repository, so a relay-direct client can ask for the configuration without first discovering who was allowed to write it.

**A requester does not choose their SLA.** When a request names an `sla_policy` it MUST be the configuration's default, and `configuration_event_id` MUST pin the exact revision it was read from, so the deadline an existing request is judged against cannot be changed by a later configuration. Free selection would let a hostile requester pick the slowest window to suppress a breach or the tightest one to manufacture it, and no owner-signed rule yet says which requester gets which window.

**A request that names no SLA has no deadline**, deterministically. It does not mean "apply whichever default is current": falling back would make the derived deadline depend on the configuration revision an evaluator happened to hold, so two projectors would derive different deadlines for one signed request and rebuild equivalence would fail. Nothing is dodged by omission, because an SLA is the repository's commitment to the requester rather than an obligation on them — a requester who omits it only deprives themselves of a deadline.

Deadlines are derived, not authored: `respond_by = submitted_at + respond_within_seconds` and `resolve_by = submitted_at + resolve_within_seconds`, computed with checked addition from the submission's signed instant. Breach is likewise derived, and nothing is breached until the deadline has passed: after that, a deadline is breached when the earliest qualifying decision was signed after it, or when no qualifying decision exists at all.

**Breach MUST NOT be stored as projected state.** Whether a deadline has been missed depends on when the question is asked, so a projection that recorded it would be wrong a moment later and — worse — would not be reproducible: a generation built at one instant and a rebuild of the identical signed corpus at a later one would disagree for no reason but the clock. A conforming projection stores the deadlines and the events that answered them; breach is derived by the reader at the instant they read. A projection holding decisions that could still answer a deadline MUST NOT report that deadline breached: a pending decision may be the very answer that arrived in time.

Satisfaction is measured against the revision whose clock is running. A decision that answered an earlier republication does not answer a deadline derived from a later one. A late answer is a breach that answering does not erase; an unanswered request that is not yet due is not a breach. Accepting, declining, merging, routing, snoozing, and requester withdrawal all answer the response window, because telling somebody "not now" within the window is what that window promises. Accepting, declining, merging, and withdrawal resolve; routing and snoozing defer. `triage/admission-set` does neither: moderating a queue is not answering the request.

**These are protocol-time targets, and that is all they claim.** The signed instant is chosen by the submitter, who is by construction an outsider, so a request can be backdated or future-dated; a deadline derived from it is not evidence that a repository received or answered anything within a real-world service commitment. Contractual compliance would need a trusted receipt event from somebody the repository trusts, and this contract deliberately does not imply that it has one.

### 5.7 Templates and recurrence

A `template` entity carries closed `manifest.template.v1` data. A template is a reusable, signed **prefill**; it is not a second way to create work. An issue template supplies the parameters an ordinary `task/create` then travels through, a project template supplies the parameters the ordinary caller-signed project entity is built from, and an intake-form template says what a submitted request's answers must look like. A template publishes nothing, authorizes nothing, and materializes nothing on its own.

Its generic ID is the caller-chosen `template_id`, and its generic scope is exactly one of:

| Scope | `scope` | `d` |
|---|---|---|
| repository | the kind-30617 repository coordinate | `template:<encoded-repository>:<template-id>` |
| team | that kind-30910 team coordinate | `template:<encoded-team-coordinate>:<template-id>` |

The scope is encoded exactly once, by the generic entity helper; a template MUST NOT carry a second scope token inside its ID. The scope's team MUST be anchored in the payload's `repository`. The author participates in the coordinate, so two signers publishing the same `template_id` are two templates.

The payload carries `repository`, optional `team`, `template_id`, `variant`, a `policy`/`policy_event_id` pin, an optional `previous_event_id`, a display `name`, an optional `description`, and exactly one variant body. Every collection is sorted by its stable identity and every empty collection is absent: the wire form is canonical, so one template has exactly one encoding.

`variant` is the closed set `issue`, `project`, `intake-form`. A template MUST carry exactly the one body its variant names; an unused body is rejected rather than ignored, because silently discarding it would let a signer believe they published rules nothing will read.

**An `intake-form` template MUST be repository-scoped.** An intake request is anchored at its repository and may be authored by a submitter holding no grant, so nothing in a request can prove that a team-scoped form was the one intended — the team is what triage decides afterwards.

**A `project` template prefills the existing project publication path.** It carries no identity, policy pin, predecessor, or completion timestamp, and it does not publish a project: project scope, hierarchy, owner/lead, and publication authority stay decided in exactly one place.

| Variant / field | Prefill or form behavior | Bounds and canonicalization | Instantiation-time check |
|---|---|---|---|
| common `name`, `description` | presentation only | name 1..128 B; description ≤16 KiB; trimmed UTF-8, no NUL | none |
| `issue.title_pattern` | default title; a stated `title` replaces it | 1..512 B; only the frozen occurrence tokens; one pass, no recursion | an occurrence token needs an occurrence context unless the caller states a title |
| `issue.description`, `issue_type`, `acceptance_criteria` | scalar defaults | ≤16 KiB; `issue_type` a canonical lowercase identifier | ordinary task normalization remains authoritative |
| `issue.workflow_state_id` | default destination | canonical identifier | must exist and be enabled in the exact workflow revision in force; empty resolves to that revision's `initial_state_id` |
| `issue.priority` | numeric default | integer `0..4`; names and aliases are never accepted | must be a configured level |
| `issue.label_ids` | default label set | sorted unique, ≤128 | every label must exist and be enabled; the resolved set must satisfy exclusive and `required_one` groups |
| `issue.project_ids` | default memberships | sorted unique, ≤64 project coordinates in the same repository | each must resolve in the reader's projection; a qualified projection is unproven, not absent |
| `issue.cycle_id` | optional default | one cycle coordinate in the same repository | same as project membership |
| `issue.recurrence` | permitted only for `issue` | the schedule below | only an enabled schedule instantiates |
| `project.*` | prefill of the ordinary project entity | reuses `ProjectV1` bounds; `depends_on` sorted unique ≤64 | existing project scope, graph, and publication authorization are unchanged |
| `intake_form.fields` | defines accepted answers | 1..32 fields sorted unique by key; name ≤128 B | see form conformance below |

Form fields are typed. Every answer travels as a string on the intake wire, so a type is a parse rule and a comparison rule rather than a second encoding.

| Type | Answer grammar | Permitted constraints |
|---|---|---|
| `string` | canonical non-empty trimmed UTF-8, ≤4 KiB | `min_bytes`/`max_bytes`, or `enum` |
| `integer` | canonical decimal int64 — no `+`, no leading zero, no `-0` | `min`/`max` in the same spelling, or `enum` |
| `boolean` | exactly `true` or `false` | none; it already has two values |
| `date` | strict `YYYY-MM-DD` | inclusive `min`/`max` |

A required field MUST NOT carry a default: a default always satisfies the requirement, so the pair would state two different things about one field. Type-inapplicable constraints and `enum` combined with range bounds are rejected rather than ignored. A `default` MUST itself satisfy its field's constraints.

**Exact provenance travels in the task's existing `template_id`.** A created task records `template-v1:<base64url-no-padding(template coordinate)>:<template event id>` — one atomic versioned token, because `template_id` is one opaque string and adding a second V3 field to carry a fact that fits in the field that already exists would have meant a schema change, a materializer change, and a migration. A value that does not begin with `template-v1:` is legacy, unpinned provenance and remains readable; a value that does begin with it MUST parse, so a well-formed-looking reference to a revision that does not exist cannot be written.

**Across revisions, only identity is immutable**: scope, `template_id`, and `variant`. Everything else may change freely, and that is safe rather than lax, because every consumer of a template pins the exact revision it used — a later revision cannot retroactively restate what an earlier one meant.

#### Recurrence

`issue.recurrence` is a bounded calendar vocabulary, not a scheduler. The subset is deliberately small because every reader must compute the same instants from the same signed bytes; RRULE's full grammar has well-known implementation divergences, and a rule two honest clients answer differently is not a rule.

| Field | Requirement |
|---|---|
| `enabled` | required boolean; pausing is a one-field revision that keeps the definition readable |
| `frequency` | `daily`, `weekly`, or `monthly` |
| `interval` | `1..365` daily, `1..52` weekly, `1..24` monthly |
| `start_date` | strict `YYYY-MM-DD` |
| `local_time` | 24-hour `HH:MM`, minute resolution |
| `time_zone` | canonical IANA name; `Local` is refused because it names the reader's machine rather than a place |
| `weekdays` | required by, and permitted only for, weekly schedules: 1..7 sorted unique ISO weekdays |
| `end_date` / `count` | exactly one; `end_date` inclusive and within 10 years of `start_date`, or `count` in `1..10000` |
| `missed` | `catch-up` or `latest-only` |

The series is a property of the schedule alone — not of when it was published, when it is evaluated, or what has already run — so an occurrence index means the same thing to every reader forever. Weeks are ISO weeks beginning Monday, counted from the week containing `start_date`; earlier weekdays of that first week are simply not in the series. A monthly schedule uses `start_date`'s day-of-month, and a month without that day is skipped and does not consume `count`.

Two civil-time cases are decided here rather than inherited, because Go's `time.Date` and most other libraries explicitly do not guarantee a choice for either:

- a local time that does not exist (spring forward) is shifted forward by the zone's exact gap — the occurrence happens, it does not vanish;
- a local time that exists twice (fall back) resolves to the **earlier** UTC instant.

A revision never generates occurrences before its own `created_at`: publishing a back-dated schedule must not invent a year of history. `catch-up` returns every missed occurrence oldest first; `latest-only` returns just the most recent — whether an unrun nightly job is seven pieces of work or one is the team's decision, not a worker's.

Occurrence identity is derived, never allocated. `occurrence_key` is the lowercase SHA-256 of a domain-separated, length-prefixed frame over the evaluator revision, the exact template coordinate and event ID, the occurrence's UTC seconds, and its zero-based series index; the task ID is `recurrence-<key>`. The framing is length-prefixed for the same reason the notification idempotency key is: no two different component tuples may concatenate into one string. Occurrences are ordered by `(occurrence_utc, occurrence_key)`.

**This is at-least-once, and it does not claim otherwise.** Derived identity means two runners that evaluated the same facts create the same task rather than two, and the materializer converges them; nothing here prevents two coordinators from publishing competing operation histories for one task ID. Whether an occurrence exists is decided by authoritative task state, never by a worker cursor — and suppression is keyed on `(template coordinate, occurrence instant)` rather than on the occurrence key, so editing a template, which changes every key, does not re-create work that already exists.

A recurring task records the canonical rule string `manifest.recurrence.v1;enabled=…;freq=…;interval=…;start=…;time=…;tz=…[;weekdays=…];end=…|count=…;missed=…` in `recurrence_rule` and its next scheduled instant in `next_occurrence`. The rule has exactly one spelling with a fixed component order, so a reader holding only the task can parse it back and recompute the same series.

#### Intake form conformance

Validating a request's answers against the definition it pinned is three-valued, and the three values are not interchangeable:

| Outcome | Meaning |
|---|---|
| `complete` | the request conforms to the exact revision it pinned, or pinned no template and therefore violates no definition |
| `invalid` | the pinned revision resolved and the request contradicts it — a settled fact about signed bytes that waiting will not change |
| `incomplete` | the pinned revision could not be resolved, or a different revision was supplied — the request is not wrong; the reader cannot yet tell |

**There is no current-revision fallback anywhere in this contract.** Validating a request against a revision its author never read would let a later edit decide whether already-signed words were well formed, which is precisely the property the exact `template_event_id` pin exists to prevent. A resolver that returns a different revision of the same coordinate produces `incomplete`, not a verdict.

Defaults appear only in the derived effective-answer view, labelled as defaults. The request's signed bytes are never modified: a validator that added fields to them would be asserting something the requester never said.

Conformance is **derived projection evidence, not a disposition**. An `incomplete` outcome qualifies the intake projection, so a reader is told the answer may still change and the definition's later arrival releases exactly the requests that pinned it. An `invalid` outcome changes neither admission nor disposition: a request whose answers contradict its definition is still a signed request from somebody who may hold no grant at all, and intake's central promise — quarantine, never drop — only means something if a badly filled form cannot make a submission disappear. What conformance governs is what a triager is told and what the conversion path will agree to do.

Instantiation, form conformance, and recurrence evaluation are specified as pure functions of (exact template revision, explicit evidence, explicit UTC instant) and are implemented in `internal/tasktemplate`, with a language-neutral golden-vector corpus under `internal/tasktemplate/testdata/v1`. A relay-direct client computes the same answers from the same signed bytes; a coordinator is a convenience, not a second source of semantics.

#### Publication, discovery, and projection

A template scope's projection is a fold over every retained authorized revision, not an incremental edit of the previous one, so it does not depend on arrival order. A revision whose `previous_event_id` names a revision the index has not observed is retained and left pending; the predecessor's later arrival releases it. A revision that loses replaceable resolution to the predecessor it claims to replace, or that changes scope, `template_id`, or `variant`, is retained and refused. Among eligible revisions the current one is the winner under `(created_at, event_id)` — the same revision a relay keeps. While any revision is pending, the current projection is qualified rather than reported as settled.

**Every retained revision remains addressable by exact event ID after the template has moved on**, and here that is load-bearing rather than tidy: a task's `template_id` provenance and an intake request's `template_event_id` both name an event, and if the revision behind one stopped resolving the only remaining answer would be "whatever this template says now".

The caller signs the complete entity before submitting `template/publish`; the service verifies authorization, that the payload's `previous_event_id` and the caller's expected event ID both name the projected current revision, and that the succession rules hold, then journals and publishes that exact event without rewriting or re-signing it. The authority is the anchor repository owner, or a signer holding an active, unexpired grant for that repository (and team) whose method scope admits `template/publish` and whose effective roles are administrative — deliberately the same narrow set workflow configuration uses, because a template decides the state, priority, and labels every task created from it starts in, and an intake-form template decides what an outsider may say. A local static ACL can narrow that authority; it can never supply it.

Templates are discovered through their own repository-anchored and per-team query rounds, separate from every landed round. A filter set's digest is its cursor and coverage identity, so folding a new topic into an existing round would discard the resumption evidence of everything already fetched through it and strand the superseded digest's coverage row as a permanently open incompleteness.

#### Where template content is validated

**Publication authorizes the signer and says nothing about content.** Whether the workflow state a template names still exists, whether its labels are enabled, and whether its projects resolve are all validated **at instantiation**, against the exact revisions in force at that moment.

This is a consequence of the two entities being independent. A template may be published before a workflow exists, survive a dozen workflow revisions, or be republished years later, and a workflow revision may disable the very state a template names — so "does this template name a state that exists" has no fixed answer, only an answer per instant. Validating at publication would freeze it on the day the template was signed, and would fail in both directions: a template naming a state that does not exist *yet* would be rejected though it would be valid by the time anyone used it, and a template accepted years ago would keep creating tasks in a state the team has since disabled. Neither is recoverable afterwards, because the signed bytes never change.

Missing or qualified workflow evidence therefore fails closed at instantiation: "I cannot tell whether this state is enabled" is never read as "it is". A repository whose pinned policy has not activated `workflow_mode` behaves exactly as it did before configurable workflows — the template's values pass through uninterpreted, precisely as they do for a hand-written create in the same repository.

#### Creating from a template

A template-backed create is an **ordinary `task/create`**. The coordinator resolves the exact revision, applies the override precedence, validates the result against the workflow evidence in force, and writes the resolved values back as ordinary creation parameters; everything after that — normalization, hierarchy, queueing, workflow enforcement, signing, publication — is byte-for-byte the path a hand-written create takes. There is no second creation contract, and deliberately no `task/instantiate`: a template is a prefill, and a prefill with its own creation path would be a second place every one of those rules could drift.

`title` is therefore **conditionally required**: an ordinary create must state one, and a template-backed create may instead let the pinned revision's title pattern supply it. A create that ends without a title is refused either way.

Provenance is written by the coordinator from the revision it actually resolved, never accepted as a parameter. A caller cannot claim a task came from a template that says something else.

#### Recurrence execution

Recurrence has **no method and no role of its own**. Every occurrence is an ordinary `task/create`, authorized by the caller's ordinary create authority, so a `recurrence/run` method would name no distinct handler and a `recurrence-worker` grant scope would confer no capability its holder did not already have.

What makes that safe is how little the caller supplies. Only the occurrence's UTC instant and its zero-based series index travel. The coordinator resolves the exact template revision, recomputes the occurrence key, derives the task identity from that key, derives the wall-clock label the title pattern expands with, and **proves the instant is a member of that template's own series** — recomputing the key alone would not be enough, since a key is a digest of whatever tuple it is given and every instant therefore has a self-consistent one. A caller can replay an occurrence the schedule genuinely produces; it cannot invent one. A revision also never produces an occurrence from before its own `created_at`.

A recurring instance records the canonical rule string in `recurrence_rule` and the next scheduled instant in `next_occurrence`, both written by the coordinator. Those two fields have always existed in `TaskStateV3` and have always been applied by the materializer; they become writable here so the answer to "when does this recur" lives in the task's own signed state rather than in a worker's cursor, where losing the cursor would lose the schedule.

Because identity is derived, a repeated run creates nothing: the second attempt collides with the task the first one made. Suppression is nevertheless computed from **authoritative task state** — whether the occurrence's derived task exists — and never from a cursor, so a lost cursor, a fresh workspace, and a rebuilt index all reach the same answer. Whether a `latest-only` schedule collapses a missed window before or after suppression matters, so prior instances are supplied to the evaluator rather than filtered out of its result.

## 6. TaskCheckpointV3: kind 30911

A checkpoint is a parameterized-replaceable, authorized materialization. It does not erase operation history and cannot legitimize an unauthorized operation.

Required discriminator and scope tags are:

```text
["s", "manifest.task-checkpoint.v3"]
["d", "task:<encoded-repository-coordinate>:<encoded-task-id>"]
["t", "manifest:task-checkpoint"]
["a", "<repository-coordinate>"]
["a", "<policy-coordinate>"]
["status", "<workflow-state-name>"]
["status-category", "triage|backlog|unstarted|started|completed|canceled"]
```

If their content values are non-empty, `team`, `workflow-state`, `assignee`, and `cycle` MUST each occur once and agree with content; otherwise they MUST be absent. Repeated `project` tags MUST exactly equal `task.project_ids`.

Content contains:

- schema, repository, policy coordinate, and immutable `policy_event_id` revision;
- protocol and materializer versions;
- a sorted causal frontier and its digest;
- the associated kind-30900 compatibility revision;
- a full `task` materialization; and
- unresolved field conflicts.

The task materialization includes identity, title, description, workflow status and derived category, priority, issue type, owner/assignee, lifecycle timestamps and reasons, acceptance criteria, notes, dependency projections and counts, bounded legacy checkpoint records, source-control artifacts, evidence, review and quality state, legacy project/epic/queue fields, execution attempts, agent sessions, metadata, `team_id`, `workflow_state_id`, optional signed 32-bit estimate, due/defer/archive/delete/recovery/expiry times, design, skills, spec IDs, parent, projects, cycle, label IDs and compatibility label strings, duplicate/supersession links, pinned/hooked flags, template, recurrence, customer/intake references, and aliases. All V3 timestamp fields are integer Unix seconds; V2 RFC 3339 values are converted during compatibility materialization.

Comments are not embedded indefinitely. V2 embedded comments remain readable; V3 query/export joins the comment operation stream.

A conflict record names `field`, `winner_event_id`, `loser_event_id`, and optional winner/loser JSON values. Losing concurrent scalar values remain visible and restorable.

### 6.1 Frontier digest

The frontier MUST be lexicographically sorted, lowercase, duplicate-free 32-byte event IDs. Its digest is lowercase hexadecimal SHA-256 over each event ID's 64 ASCII bytes followed by one LF byte, in frontier order:

```text
digest_input = id_0 || "\n" || id_1 || "\n" || ...
frontier_digest = lowercase_hex(SHA256(digest_input))
```

The empty frontier digest is SHA-256 of the empty byte string.

## 7. Ephemeral presence: kind 20900

Kind `20900` is ephemeral and MUST NOT be stored or materialized as canonical state. Required tags are:

```text
["s", "manifest.presence.v1"]
["t", "manifest:presence"]
["o", "viewing|typing|frontier"]
["a", "<scope-coordinate>"]
["p", "<recipient-pubkey>"]  // zero or more, exact content agreement
```

Content contains `schema`, `op`, `scope`, optional `target`, optional `recipients`, optional sorted `frontier`, and positive Unix-seconds `expires_at`. `viewing` and `typing` require a target. `frontier` requires a non-empty frontier. Clients MUST ignore expired presence regardless of relay delivery.

Presence may prompt a peer to fetch operations or a checkpoint. It MUST NOT advance a materializer frontier by itself.

## 8. Deterministic materialization and concurrency

### 8.1 Operation DAG and causal frontier

A durable operation causally descends from every event ID in its `parents` array. Duplicate event IDs are idempotent. A task frontier is the sorted minimal set of maximal known operation IDs whose causal closure represents the applied state; ancestors of another frontier member MUST NOT remain in the frontier.

An operation with any missing parent is quarantined as `pending-parent` and MUST NOT partially mutate state. When all parents arrive, it is validated and applied exactly once. A permanently missing parent leaves explicit incomplete state rather than causing an arbitrary winner.

Authorized checkpoints allow bootstrap without retaining all historical operations locally. An indexer rebuilds from an authorized checkpoint plus causally later operations. It MUST preserve whether its view is `complete`, `stale`, `pending_parents`, or `bounded_incomplete`. An exact replay basis reconstructs comment current state and full revision history. Checkpoint-only restoration preserves the aggregate `comment_count` but exposes no fabricated comment records or history and remains `bounded_incomplete`. Exact restoration treats any checkpoint count beyond replay-derived live V3 comments as a residual legacy baseline; a replay-derived count greater than the checkpoint count is corrupt.

### 8.2 Merge rules

1. **Different fields merge independently.** Operations on distinct scalar fields do not conflict.
2. **Scalars use causal last-writer semantics.** A causal descendant wins over its ancestor. Concurrent writes use the greater `(created_at, event_id)` tuple; event ID is compared lexicographically. The loser is retained in a conflict/audit record. Policy timestamp-skew checks remain mandatory for security-sensitive operations.
3. **Sets use observed-remove semantics.** Each add event ID is a unique dot. A remove eliminates only the add dots named in `observed_adds`; unseen concurrent adds survive.
4. **Dependencies are stable edge records.** Add creates the complete edge; remove addresses `edge_id`, never just the target.
5. **Append streams remain append-oriented.** Comments, notes, health updates, and checkpoint append operations are ordered by causality and the deterministic concurrent tuple without destructive replacement. Comment history retains every accepted create/edit/delete revision. The current comment body is the causally maximal create/edit, with concurrent maxima resolved by the greater `(created_at, event_id)` tuple. Any accepted delete makes the current record monotonically soft-deleted; a causal edit after a delete is invalid, while a concurrent edit remains audit-visible and cannot restore the body. `comment_count` is the number of live `mode=comment` creates only; notes and deleted comments do not count.
6. **Critical state is coordination-controlled.** Claim grants, display-number allocation, destructive purge markers, membership changes, and protected workflow transitions require the policy-declared coordination authority or threshold. Review and quality operations require policy-declared roles.

### 8.3 Claim semantics

A partitioned peer network cannot guarantee exclusive offline work. `claim/request` may be authored offline, but a coordinated repository MUST NOT treat editing as safely claimed until `claim/grant` is authorized. The grant value includes task, worker, lease ID, expiry, request event ID, and grant frontier. Coordinators serialize grants. Repositories without a coordinator use the deterministic eventual winner and MUST display the claim as unsafe until confirmed.

## 9. Validation and fail-closed behavior

Ingestion MUST perform validation in this order:

1. enforce raw event and transport limits;
2. verify NIP-01 event ID and signature;
3. apply per-kind content/tag limits;
4. parse the known schema with unknown top-level fields rejected;
5. require tag/content agreement and well-formed coordinates;
6. validate policy, grant chain, roles, timestamps, lifecycle transitions, and dependency types; then
7. apply or quarantine according to parent availability.

The structural profile is:

| Limit | Value |
|---|---:|
| tags per event | 128 |
| elements per tag | 8 |
| bytes per tag element | 1,024 |
| kind-1900 content | 64 KiB |
| kind-30910 content | 256 KiB; `data` at most 192 KiB |
| kind-30911 content | 512 KiB |
| kind-20900 content | 16 KiB |
| operation parents | 256 |
| operation targets / presence recipients | 32 |
| checkpoint or presence frontier IDs | 1,024 |
| checkpoint conflicts | 256 |
| task collection values per field | 512 |
| intake request typed payload | 64 KiB |
| intake identifier | SHA-256 of the canonical request |
| intake form fields | 32 |
| intake form value / all values | 4 KiB / 32 KiB |
| intake title / body | 512 B / 16 KiB |
| intake SLA policies per repository | 16 |
| intake SLA window / snooze horizon | 365 days |
| template typed payload | 128 KiB |
| template identifier / name / description | 64 B / 128 B / 16 KiB |
| template title pattern | 512 B |
| template label / project defaults | 128 / 64 |
| template form fields / enum values | 32 / 128 |
| template form string answer | 4 KiB |
| recurrence interval (daily / weekly / monthly) | 365 / 52 / 24 |
| recurrence count / horizon | 10,000 / 10 years |
| recurrence occurrences per plan | 256 |
| recurrence canonical rule string | 512 B |

Malformed coordinates, non-canonical `d` values, duplicate indexed values, tag/content disagreement, invalid JSON, duplicate JSON object keys, unknown top-level fields, unknown kinds, unknown schemas, unknown entity types, unknown operations, and illegal domain/operation pairs MUST be rejected. A rejected or unknown-schema raw event SHOULD be retained in quarantine for audit and possible future reprocessing, but MUST NOT affect materialized state.

The Go package in `internal/protocol` implements this signature-agnostic structural profile. It intentionally does not verify ID/signature, policy authorization, signer chains, timestamp skew, or stateful lifecycle transitions; callers perform those checks before/after structural decoding as ordered above.

## 10. Query, retention, and compatibility

Clients SHOULD bootstrap task reads from kind `30911` filtered by `#t=manifest:task-checkpoint` and repository `#a`, then fetch later kind-1900 operations. Operation queries SHOULD combine kind, exact `#t`, exact `#o`, and repository `#a`. Collaboration-entity enumeration uses kind `30910`, exact entity `#t`, and scope `#a`; clients MUST NOT depend on `d` prefix filters.

Manifest continues to use:

- kind `30617` for repository identity and maintainer discovery;
- kind `30900`, schema V2, as the legacy task-state compatibility projection;
- kind `30000` for legacy epic and queue collections;
- kind `25910` and NIP-59 for command/response delivery; and
- kind `5` tombstones where visibility deletion is supported.

A V3 checkpoint uses a distinct kind rather than replacing kind `30900`; otherwise a V3 replacement at the old coordinate could hide the last V2 event from fail-closed legacy clients. Writers SHOULD publish the durable operation, kind-30911 checkpoint, and kind-30900 compatibility projection in that order after relay quorum. An acknowledgement identifies the operation ID, V3 revision, compatibility revision, and frontier.

Kind-30617 repository advertisements MAY add task protocol version, active policy coordinate, relay recommendations, indexer/API endpoints, coordination authorities, and encryption/delegation profiles. Older NIP-34 readers ignore these additions.

## 11. Security considerations

Sharing a kind does not confer authority. Consumers MUST verify signatures, resolve the referenced policy revision, validate authorization chains, and enforce protected-operation requirements. Security grant and revocation operations require signer-chain validation. Security-sensitive timestamps require configurable skew limits, bounded above by 300 seconds. Encrypted team content and private notifications use existing Nostr encryption and NIP-59 mechanisms; ephemeral presence should disclose no more than necessary.

**Authority source.** A service MAY treat on-Nostr effective permission as its sole positive authority. When it does, local configuration is a **narrowing overlay only**: it can deny or restrict roles, repositories, methods, fields, and worker/reviewer identities, and it can never grant a capability that signed state withheld. The transition is an explicit operator action; there is no automatic switch and no fallback from signed authority to a local allowlist, because a fallback would let an outage silently restore a broader authority. A deployment that has not made that transition keeps its existing local authority unchanged.

A delegated device key acts only while an active, unexpired, scope-matching grant certifies it; possession of the key is not authority. Revoking a grant cascades to everything delegated from it. A delegated key never becomes a coordination epoch authority.

A consumer distinguishes three outcomes and never conflates them. **Denied** means complete evidence supports no capability: no signed team policy exists for the repository, the signer holds no grant, the chain is revoked or expired, or the request is outside the effective scope. **Unresolved** means the evidence is not complete enough to decide: a causal parent, a parent grant, a team entity, or an organization is unobserved; a team's projection is incomplete; the key epoch is forked; or a private team is awaiting the rotation that commits a membership change. **Allowed** requires every layer to allow. An unresolved result is retryable and must never be reported as a denial, and a denial must never be reported as unresolved.

Structural validation of the security domain proves shape only. It deliberately does not prove that the signer is the repository owner or the coordination epoch authority, that a delegation chain resolves, that a grant is unexpired or unrevoked, that a frontier is current, or that an epoch fork is resolved. Those are stateful authorization decisions taken after signature verification; missing parents, unresolved policy, incomplete projections, ambiguous hierarchy, and unresolved rotation forks fail closed as unresolved rather than as allow.

Relays can omit, reorder, duplicate, or retain events contrary to expectations. Materializers therefore use event IDs, causal parents, explicit completeness status, policy-authorized checkpoints, and alternate-relay recovery. A checkpoint from an unauthorized publisher MUST be ignored even if it is the newest replaceable event.

## 12. Versioning

Schema identifiers are exact and versioned. A consumer implementing this draft accepts only:

- `manifest.operation.v1`
- `manifest.collaboration-entity.v1`
- `manifest.task-checkpoint.v3`
- `manifest.presence.v1`

Typed payloads carried inside those envelopes are versioned independently and are equally exact:

- `manifest.organization-team.v1`
- `manifest.role-grant-snapshot.v1`
- `manifest.role-grant-snapshot.v2`
- `manifest.security-grant.v1`
- `manifest.security-grant.v2`
- `manifest.security-revoke.v1`
- `manifest.security-delegate.v1`
- `manifest.security-delegate.v2`
- `manifest.team-key-rotation.v1`
- `manifest.team-key-distribution.v1`
- `manifest.intake-request.v1`
- `manifest.intake-configuration.v1`
- `manifest.intake-decision.v1`

A future incompatible envelope uses a new schema identifier. Unknown schemas fail closed and remain quarantined raw. A kind split is justified only by measured relay performance, retention, or interoperability evidence; adding a business domain alone is not sufficient.

### Enterprise identity bridge entities

`manifest.identity-authority.v1` and `manifest.identity-binding.v1` are typed collaboration entities under existing kind 30910. The repository owner signs the singleton authority configuration (`current`), which names the authority pubkey, a stable 32-byte per-repository salt, and the OIDC issuer allowlist. Salt is immutable across authority succession.

A binding contains an issuer URL, `subject_hash`, Nostr pubkey, action, and predecessor/event pins. It MUST NOT contain the raw external subject, email address, or display name. `subject_hash` is lowercase hexadecimal SHA-256 over `u32be(len(salt)) || salt || u32be(len(issuer_utf8)) || issuer_utf8 || u32be(len(subject_utf8)) || subject_utf8`, using exact UTF-8 bytes. Lengths are unsigned 32-bit big-endian byte counts. The per-repository salt prevents relay observers from joining the same issuer/subject across repositories.

Identity bindings are identification metadata only. They grant no role or capability, do not substitute for a signed Nostr principal, and MUST NOT be read by grant, delegation, method, or event authorization resolution. Only grants grant authority. Bind, rotate, and unbind are caller-signed coordinator mutations accepted only from the configured identity authority; authority-set is owner-only. Rotate names the current event as predecessor and changes the pubkey; unbind names the current event and publishes a tombstone.

The optional OIDC bridge uses authorization-code flow with PKCE to attest a bind request. A pubkey holder signs an existing kind-27235 challenge whose unique tags commit to purpose `manifest.identity-request-bind.v1`, repository, issuer, salted subject hash, pubkey, request ID, and nonce. The bridge verifies that signature plus the ID token issuer, audience, expiry, nonce, and JWKS signature. Discovery, token, and JWKS URLs remain pinned to the signed-allowlisted issuer origin and redirects are refused. The raw subject and token remain local and ephemeral. OIDC performs identification only: it creates no Manifest login, supplies no authorization, and signs no Manifest event. The identity-authority NIP-46 signer alone signs the ordinary `identity/bind` coordinator operation after both proofs pass.

The authority singleton may contain a `scim` mapping whose issuer is also in `oidc_issuers` and whose group rules contain only salted hashes, team coordinates, grantable roles, and scopes. SCIM User and Group resources are daemon-local operational state, not relay entities. A SCIM User creates pending authorization intent but no grant until an active OIDC/challenge binding materializes and supplies the proven pubkey. An optional SCIM pubkey hint is never authoritative. Deprovision cancels unbound intent or emits ordinary signed grant revocation and, for private teams, the existing membership-change epoch rotation and encrypted distributions. Coordinator acknowledgement is not materialization; SCIM provisioning completes only when the matching grant and rotation projections are observed.
