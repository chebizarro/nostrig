# Customer directory rollout

## Wire contract

Customers are `manifest.customer.v1` collaboration entities under the existing
parameterized-replaceable kind `30910`. Their `d` value is
`customer:<encoded-repository-coordinate>:<customer-id>`. No new event kind is
introduced. Every root and successor is signed by the calling principal and is
submitted through the coordinator; the coordinator checks the registry grant,
signer equality, repository anchor, action, and expected entity revision before
publishing the original event bytes.

The public payload intentionally contains only a bounded display name, a tier,
bounded external references, bounded contacts, request links, and archive
state. It is relay-readable, not confidential. External URLs containing
userinfo credentials are refused. Contact labels and external references must
therefore already be suitable for public disclosure.

`tier` follows the workflow-state identifier discipline rather than defining a
second globally frozen business taxonomy: it is a required, canonical lowercase
identifier bounded by `MaxWorkflowIdentifierBytes`. A deployment can use values
such as `standard`, `premium`, or `strategic`; protocol readers validate the
shape, not a vendor-specific tier list.

## Customer/request relationship ownership

A request link is owned by the customer entity revision as a typed pair:

- `{"kind":"task","ref":"<task-id>"}`
- `{"kind":"intake","ref":"<full kind-30910 intake coordinate>"}`

This is deliberate. Project membership is task-owned because the task author can
write its `project_ids` OR-set. Cycle membership is also task-owned, as an
exclusive scalar. That precedent does not fit customer links: an intake entity
is authored by its requester, who may have no repository grant, so a customer
directory principal cannot rewrite it. Reusing `customer_request_refs` would
also change the meaning of an existing opaque source-system reference set and
would not link an unaccepted intake.

There is therefore one writable relationship copy, never mirrored task/intake
metadata. The current customer projection supplies the forward listing and the
normalized `customer_request_links` projection supplies reverse task/intake
queries.

## Fold and concurrency semantics

The relationship set is part of the customer revision lineage. `link-request`
and `unlink-request` are signed entity actions, each changing exactly one link.
They require `expected_event_id`, and the signed payload must name that event as
`previous_event_id`. The CRDT materializer retains every authorized revision,
leaves missing-predecessor revisions pending, rejects invalid succession, and
selects eligible concurrent successors by the same `(created_at,event_id)`
replaceable total order used by the project family. Thus replay and arbitrary
arrival order produce the same customer and link projection. Concurrent edits
are not merged: one complete-set successor wins deterministically, and the
losing caller must reread, reapply its one-link intent, and re-sign. This is the
same compare-and-swap revision discipline as other kind-30910 entities and
avoids two independently writable OR-sets.

Archive is terminal. A link successor may change only `request_links`; an
ordinary update may not change links; archive may change only `archived_at`.
The signed `action` lets relay replay authorize the exact registry grant without
trusting coordinator-local method history.

## Projection and visibility

Customer revisions and current projections are generation-scoped and disposable;
relay evidence is authoritative. Rebuild refolds retained signed revisions and
recreates both customer rows and the reverse link table. The reverse table
stores no counts.

Any service query that joins customers to tasks or intake requests must first
apply the existing caller-specific task/intake visibility rule, then apply the
customer link filter, pagination, and counts in that order. Hidden targets and
missing targets contribute neither rows nor counts, and no response may reveal
that a hidden link exists. Customer reads themselves require the repository read
grant; mutation roles are the administrative roles declared by the registry and
are independently rechecked from signed policy/grant evidence during indexing.

## Activation and rollback

Migration 19 adds only generation-scoped customer projection tables. Activation
requires a normal repository rebuild so existing relay events are materialized.
Rollback stops customer writers, runs the previous binary against a pre-migration
index (or a freshly rebuilt index), and leaves signed relay events untouched.
Older closed-vocabulary readers will refuse customer entities rather than
misinterpret them.
