# Imports/exports rollout

Status: complete (`nostrig-1pd`; items `nostrig-8ix`, `nostrig-c4m`, `nostrig-17n`, `nostrig-5109`, and `nostrig-c3od`).

## Identity and timestamp model

Every import becomes ordinary caller-signed task/comment operations submitted by a granted principal through the coordinator and folded by the CRDT materializer. There is no import writer, privileged projection mutation, or new Nostr kind. Deterministic per-item command keys make replay and journal resume idempotent.

A source identifier such as `LIN-123`, `PROJ-456`, or `owner/repo#123` is an imported alias in `manifest.aliases`. It is useful for lookup and is displayed by the web client with an **imported** badge, but is never a coordinator-certified display alias and is never eligible for lifecycle automation. Source authors and source timestamps are asserted data in import metadata and notes. The signed event `created_at` is always the actual import instant; importers never forge source event time.

## Reversal semantics

The immutable contribution index derives a batch manifest from canonical signed history. Reversal plans signed inverse operations through the same coordinator path. Created tasks are soft-deleted; changes to pre-existing tasks are compensated field-by-field. Dependency order is reversed before parent tombstones. A later third-party event is not overwritten: that item refuses and names every interfering event ID while independent items continue. The operational journal is resume evidence only; deleting it merely causes deterministic coordinator deduplication.

The full-stack acceptance begins with the representative Linear export, validates nested aliases and structure, exercises interruption/resume, reverses through signed inverse operations, and compares the same-frontier pre/post projection bytes. Its interference branch proves item-wise refusal and continuation.

## Export boundary

`manifest export --format interchange|csv [--window FROM..TO]` reads an explicitly named active generation. The interchange `export_manifest` records the union evidence frontier and digest, window, per-family coverage, completeness, and named reasons. CSV carries a format-qualified manifest as a quoted `export_manifest` column on its first task row; it additionally names comments, extra links/relationships, catalog detail, principals, and projected extensions that the flat task table cannot encode. Window bounds apply only to preserved source timestamps; records without such data remain included rather than guessed away.

Tasks, projects, cycles, workflows, saved views, templates, customers, conversation links, SLA policies, routing rules, and dashboards are included from existing projections. Team policies, notifications, intake, analytics results, and project health are explicitly declared omitted, so the overall result is honestly `bounded_incomplete`. This improvement intentionally fired and replaced Phase 2's fail-if-improved assertion; criterion 1.9 remains PARTIAL for the named omissions.

Linear import -> export -> fresh import preserves task structure and imported aliases. Ordering, canonical target IDs, projection generation IDs, event IDs, and the export coverage manifest are normalized workspace-local evidence and are not cross-repository equality fields.

## Format matrix and deferrals

| Source | Status | Boundary / follow-up |
|---|---|---|
| Canonical interchange / CSV | complete | `nostrig-c4m`; strict validation and explicit state mapping |
| Linear CSV / JSON | complete | `nostrig-17n`; export-file snapshot |
| Jira JSON | complete | `nostrig-17n`; Jira XML deferred because JSON is the stable, fixture-proven export surface |
| GitHub / GitLab | complete | `nostrig-5109`; read-only snapshot clients, not synchronization |
| Asana JSONL / gzip | complete | `nostrig-5109` |
| Shortcut workspace export JSON | complete | `nostrig-h0sa`; joins stories/epics/iterations/members/workflows, and refuses an unresolvable reference by name rather than dropping it |
| Provider API synchronization | deferred | integrations-platform boundary `nostrig-gt7`; imports remain snapshots |
| Attachment blobs | deferred | `nostrig-17n` / `nostrig-5109`; allowlisted reference URLs only, never fetched or fabricated |

