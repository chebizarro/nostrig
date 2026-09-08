# The notification scope boundary

*Decision: `nostrig-clmi`. Behaviour set by `nostrig-rvzz`. Status: **the refusal
is the design**. A subject-level filter was evaluated and rejected.*

## What the behaviour is

`inbox` and `notificationPreferences` are the only two read fields in the
GraphQL surface that set `RequireRepositoryWide: true` unconditionally. Every
other repository-wide field turns the requirement off once the caller narrows
it: `projects`, `initiatives`, `roadmap`, `cycles` and `views` on a named
`team`, `tasks` and `search` on a scoped filter. For those, a narrowed answer is
a *complete answer to a narrower question*.

A grant narrowed to a team or a project therefore gets
`team_scope_requires_repository_authority` /
`project_scope_requires_repository_authority` rather than a filtered inbox. The
refusal names the boundary, which is what made this evaluation possible.

## The question

Could a scoped installation be given a filtered notification stream instead --
inbox items whose target falls within the scoped team or project -- with the
partial completeness declared through the evidence qualification the result
already carries (`complete: false` plus a reason code)?

**No.** Declaring incompleteness is honest when what is returned is *true as far
as it goes*. Here it would not be. Five structural facts, each pinned by a test
in `internal/api/graphql/notification_scope_rule_test.go`:

### 1. A third of the narrowing vocabulary has nothing to filter on

`protocol.NotificationDeliveryV1` carries no project field at all. A project
coordinate appears only when `SubjectType == "project"`, which is one rule
family (`project-health-updated`). For a delivery about a task, a comment, a
grant or an intake, a **project-narrowed** grant has nothing to classify
against. Option (a) is not partial for project scope; it is undefined.

### 2. Items exist that cannot be classified either way

`NotificationDeliveryV1.Team` is `omitempty`, populated from
`notification.SourceEvent.Team`, which is itself optional. A task with no team,
an intake request, a project-health update or a customer SLA timer produces a
delivery naming no team. A filter must then either drop them -- the person
silently loses notifications about their own stream, and nothing in the result
distinguishes "no such item" from "an item I could not classify" -- or keep them,
which returns rows the grant's scope does not cover. The first is a lie by
omission; the second is the leak the requirement exists to prevent.

### 3. `Team` is provenance, not an authorization boundary

The delivery's team is copied from the source event and committed into
`NotificationRulePinsV1`, whose digest is the rule revision. It is an input to a
content digest, pinned at derivation time. A task that later moves team leaves
its old deliveries pinned to the old one, so filtering on it is not filtering on
membership -- it shows a scoped app notifications about tasks that have since
left its team and hides ones that have joined. Repurposing a digest input as an
access-control predicate produces something that looks like a scope boundary and
is not one.

### 4. The narrowing could only happen after the page, not before it

Every narrowable list in this API applies its ceiling **in the projection query,
before rows, pagination and counts** -- see `narrowProjectScope` in
`internal/taskfabric/signed_authz.go` and its comment. `NotificationItemQuery`
has no team or project dimension, so a scoped inbox could only be built by
discarding rows after the ordered scan that produced the page cursor. Presenting
that as a page is the failure the existing design already calls out in
`indexer.InboxPage.Next`: the cursor is the last item *scanned*, not the last
returned. A caller paging a post-filtered stream cannot tell a short page from
the end of the stream, and a scoped app would page an inbox whose length it
cannot reason about.

### 5. The signed artifacts cannot be narrowed at all

This is the decisive one, and it applies even if 1--4 were solved.

- `InboxPage.LastSeen` is the owner's **signed** cursor over their whole stream.
  Returning it beside a filtered page makes every "unread since" computation
  wrong; narrowing it would mean fabricating a cursor the owner never signed.
  There is no third option.
- `NotificationPreferencesView.Digest` is
  `protocol.NotificationPreferencesDigest` over the **whole** document. Return
  it beside a filtered document and the digest describes something other than
  what was returned; recompute it and it matches nothing anyone signed.

## `notificationPreferences` specifically

The preferences field is not a list, so there is nothing to filter in the sense
option (a) describes. Worse, the document's content is repository-wide by
construction: `Mutes` name team, project, task, view and actor coordinates;
`TaskSubscriptions` and `ProjectFollows` are flat coordinate lists spanning
every team the person works in.

And the payload is a full-state document. `protocol.NotificationPreferencesV1`
says it directly: *"Every revision carries the complete state: a revision that
dropped the mutes would silently unmute everything."* An integration that read a
scope-filtered document and wrote it back -- the obvious read-modify-write an
integration performs -- would silently unmute everything outside its scope and
delete the person's subscriptions. A read shape whose natural use corrupts the
thing read is not made safe by a completeness flag.

## What was considered and not taken

**(a) Post-retrieval filter with declared partial completeness.** Rejected on
1--5 above.

**(c) An explicit `team:` argument, following the narrowable-field pattern.**
This is the more attractive variant -- it answers a *different, well-defined*
question ("deliveries pinned to team X") completely, rather than narrowing a
whole-stream answer silently. It still fails on 3 and 5: the pinned team is not
current membership, and `last_seen` remains a whole-stream signed cursor with no
narrowed form. It is also the change most likely to be attempted, which is why
`TestNotificationReadFieldsOfferNoScopeNarrowingArgument` pins the schema rather
than only the resolver.

**Legitimate future work, if a scoped inbox is genuinely wanted**, is not a
filter. It is a *derived* per-scope notification stream: its own delivery
family, its own signed cursor per scope, and a query dimension in
`NotificationItemQuery` so the ceiling applies before the page. That is a
protocol change, not a resolver change, and it should be designed as one.

## What holds this

`internal/api/graphql/notification_scope_rule_test.go`:

| Test | Pins |
|---|---|
| `TestNotificationReadsRequireRepositoryWideAuthority` | both fields demand repository-wide authority, and the flag is a real distinction (a team-named `projects` call does not) |
| `TestNotificationReadFieldsOfferNoScopeNarrowingArgument` | no caller can *ask* for a narrowed stream (fact 5, variant (c)) |
| `TestNotificationItemQueryHasNoScopeDimensionToNarrowOn` | the store cannot narrow before the page (fact 4) |
| `TestNotificationDeliveryCarriesNoCompleteScopeClassification` | `Team` stays optional and no project field appears (facts 1 and 2) |

The refusal itself is proven at the authorization seam by
`TestAuthorizeMethodRequiresRepositoryWideAuthorityWhenAsked` in
`internal/taskfabric`, and end to end by
`test/acceptance/apiecosystem/sdk_test.go`, which asserts a scoped caller
receives the `team_scope_requires_repository_authority` message.

Each of the four guards fails with a message naming this document. That is
deliberate: the facts above are what make the refusal honest, and any one of
them changing is a reason to re-open the decision rather than to route around
the test.
