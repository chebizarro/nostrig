# Linear and Jira export-file importers

Status: Phase 3 item `nostrig-17n`. These are file translators, not API clients.
API polling, credentials, incremental cursors, and bidirectional synchronization
belong to the integrations platform and are deliberately absent.

Both translators end at `manifest.import-interchange.v1`. From that boundary
on they use the unchanged item-2 validation and item-1 signed batch planner,
coordinator client, journal, materializer, and reversal. There is no vendor
mutation method and no vendor Nostr kind.

## Linear

`linear-json` accepts a file object containing `issues`, `projects`, `cycles`,
and `users`. The human team-prefixed `identifier` (`LIN-123`) is the task's
original ID; an internal UUID is only a fallback when an export lacks the
identifier. Parent and typed relation targets are identifiers. Project and
cycle IDs become the interchange reference catalogs. Export users become
placeholder principals unless the mapping input explicitly supplies a pubkey.
A placeholder is data only and never a grant.

`linear-csv` accepts Linear's issue CSV headers case-insensitively. `Identifier`
(or `ID`), `Title`, and `Status` are required. Quoted delimiters and multiline
cells use Go's RFC 4180 reader. Labels and attachment URLs are semicolon lists;
a `Comments` cell, when supplied by an enriched export, is a JSON array. A
plain Linear issue CSV normally omits comments, so the importer does not invent
them.

Linear numeric priorities 0 through 4 pass through. Named priorities require
an explicit `priorities` mapping. Estimates and labels are copied. States are
not interpreted by the vendor parser: item 2 names the complete unmapped set
and refuses before planning.

## Jira

`jira-json` accepts Jira's JSON issue/search export shape. Issue keys
(`PROJ-456`) are original task IDs. A subtask's `fields.parent.key` becomes its
task parent. Epic issues and epic references become catalog IDs prefixed
`jira-epic:`; ordinary Jira project fallback IDs use `jira-project:`. The
prefix keeps a Jira issue key and the project derived from that epic distinct
under interchange v1's cross-resource duplicate-ID refusal. The first sprint
becomes `jira-sprint:<id>`; multiple sprint history entries do not pretend to
be simultaneous membership. Issue links become typed relationships.

Jira status names flow to item 2's explicit state mapping. Named Jira
priorities require the explicit `priorities` mapping. Story points become the
estimate. Plain-text descriptions/comments are copied; Atlassian Document
Format is reduced deterministically to its ordered text leaves rather than
stored as presentation JSON. Comments become imported **notes**, with Jira's
comment ID as imported identity and display author/original creation time as
asserted data.

Jira XML is intentionally not implemented. Jira backup XML varies by server,
cloud, plugin, and custom-field vocabulary, while JSON preserves the typed
issue fields used here and avoids adding an XML entity/expansion attack
surface. This item therefore documents JSON-only rather than claiming partial
XML compatibility.

## Attachments and outbound-origin policy

Attachments are never downloaded. Every attachment is included in the exact
dry-run `attachments` table with `referenced` or `omitted`. URLs are normalized
with `protocol.NormalizeConversationURL` and checked using
`protocol.ConversationOriginAllowed`, the conversation-links origin rule.

The CLI ignores `attachment_origins` supplied by a mapping file and replaces
it with the active generation's **complete signed conversation-origins
projection**. Missing/incomplete policy denies all URLs. An allowed URL is
carried as a reference link in the canonical imported task data; a disallowed
or invalid URL never enters a signed operation and is reported as omitted with
`origin_not_allowlisted` or `invalid_url`. No attachment bytes, fake hashes, or
local copies are created.

## Notes, identity, and reversal

Interchange comments compile through the existing batch comment path, but
`BindPlan` fixes their mode to `note`. `asserted_author` and
`asserted_created_at` preserve source facts; the operation signer is still the
granted importing principal and the event `created_at` is still the import
instant. Original Linear identifiers and Jira keys remain ordinary
`manifest.aliases`, never certified display aliases.

The dry-run plan names tasks, aliases, state and named-priority mappings,
comments, attachment decisions, projects, cycles, and placeholders. Since all
executable changes are ordinary import-batch task/comment operations, item 1's
signed merge-aware inverse reverses them without a vendor-specific rollback.
