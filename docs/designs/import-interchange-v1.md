# Canonical import interchange v1

`manifest.import-interchange.v1` is the canonical, strict JSON input for Phase
3 imports. Unknown JSON fields are refused. The top-level object contains:

- `schema` (exactly `manifest.import-interchange.v1`) and a stable `source`;
- `tasks`, each with `original_id`, title, source state, priority, optional
  estimate, labels, parent, typed relationships, links, imported notes,
  project/cycle references, principal assignment, and original timestamps;
- `projects` and `cycles`, which are validated reference catalogs carried with
  imported task data; and
- `principals`, mapping source user IDs to exactly one 64-hex `pubkey` or a
  data-only `placeholder`.

The mapping file is strict `manifest.import-mapping.v1` JSON. Its `states` map
is mandatory in substance: every distinct source state must be named. Missing
entries refuse the entire plan as `unmapped states: <sorted set>`; there is no
fallback state. Named vendor priorities likewise require its explicit
`priorities` map. Its optional `columns` map maps canonical CSV field names to
source headers, and `principals` supplies CSV principal mappings.

## Authority and time

The importer translates the document to the item-1 batch core. Every mutation
is an ordinary caller-signed operation submitted through the coordinator by a
granted principal and folded by the CRDT materializer. It creates no Nostr
kind and writes no index or manifest state directly. Projects and cycles in
this interchange are source catalogs/references; this item does not bypass the
batch core by publishing replaceable project or cycle entities.

`created_at` and `updated_at` are source assertions stored under import
metadata. They never become a Nostr event `created_at`. The signed event time is
the invocation instant. This is intentional: forged old transport timestamps
can fall behind relay cursors, while future timestamps can pin replaceable
state. Batch and item identity remain content-derived and do not depend on the
invocation instant.

Every original task ID is stored in the ordinary `manifest.aliases` set. The
canonical task ID is deterministic but distinct. These aliases are lookup data
only: they do not set `manifest.display_alias`, are not certified, and are not
eligible for lifecycle automation.

A placeholder assignment produces `import-assignee:<placeholder>` plus
`manifest.import_assignee_placeholder` data. It never populates the task
assignee pubkey and never grants authority. Converting a placeholder to a real
principal is a named follow-up outside this item.

## CSV

`manifest import file <path> --format csv --mapping <file>` uses RFC 4180 CSV.
Quoted delimiters, CRLF, UTF-8, and quoted multiline fields are supported.
Empty and duplicate headers, missing mapped headers, inconsistent row widths,
and invalid UTF-8 are refused. `original_id`, `title`, and `state` column
mappings are required. Projects and cycles named by CSV rows become catalog
entries with the source ID as their display name.

## Planning, resumption, export, and reversal

`manifest import file <path> --format interchange|csv --mapping <file>
[--dry-run] [--journal <path>]` prints `manifest.import-file.v1`. Its `plan`
names every deterministic creation, original-ID alias, applied state mapping,
priority mapping, imported note, attachment decision, project, cycle, and
placeholder; its `report` includes the exact transiently
prepared event IDs. Dry-run applies nothing.

The generated stream enters `beads.PlanImport` and `beads.ExecuteImport`, with
item-1 deterministic command keys and optional exact-artifact journal resume.
`importinterchange.Derive` is the minimal batch exporter: it selects accepted
`issue/<original-id>` contributions and reconstructs the interchange from the
authoritative materialized snapshot, ignoring event timestamps and reading the
source timestamps from data. Normalization sorts tasks, catalogs, labels,
relationships, and links; round trips are stable modulo that ordering.

Because all imported task changes, aliases, memberships, relationships, links,
state, priority, estimate, and source assertions are ordinary batch task
operations, item 1's `manifest import reverse` derives and submits their signed
inverse. No separate local rollback exists.
