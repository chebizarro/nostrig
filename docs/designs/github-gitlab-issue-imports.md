# GitHub, GitLab, and remaining issue imports

Status: Phase 3 item `nostrig-5109`.

GitHub and GitLab imports are one-time, read-only snapshots. They are not sync
engines: incremental cursors, webhooks, conflict policy, and bidirectional
updates remain integrations-platform work. After fetching, both paths produce
`manifest.import-interchange.v1` and use the same validation, deterministic
batch planner, caller-signed coordinator operations, journal, CRDT
materializer, and item-1 reversal as file imports. No provider-specific
mutation or Nostr kind exists.

## GitHub

`manifest import github --repo owner/repository` reuses `internal/github`.
Issue and comment reads inherit that client's owner-only token loader, bounded
response/retry policy, secret redaction, conditional ETags, pagination, and
same-origin redirect discipline. GitHub's `/issues` response also contains
pull requests; records carrying `pull_request` are excluded.

The original task ID and imported alias is `owner/repository#N`, so human issue
numbers remain recognizable without colliding across repositories. Issue
state is passed unchanged to the explicit state mapping. Labels become task
labels. A milestone becomes project `github:owner/repository:milestone:N`.
The first assignee becomes a placeholder principal unless the mapping supplies
a principal for that key. Comments become notes; login and source creation time
are asserted data, never signer identity or event time.

## GitLab

`manifest import gitlab --project namespace/project` reuses
`internal/gitlab`, including its owner-only token, bounded reads, redaction,
ETags, cursor validation, same-origin pagination, and redirect rules. The
project-scoped imported alias is `namespace/project#IID`. Labels become task
labels and milestones become projects named
`gitlab:namespace/project:milestone:IID`. Human issue notes become imported
notes with asserted author/time. GitLab system notes are activity records, not
user comments, and are omitted rather than misrepresented.

## Asana and Shortcut decision

`asana-json` is implemented for Asana's resource-export JSON Lines files,
including the delivered gzip container. Task gids are original aliases;
parent gids preserve nesting; the first project membership becomes the project;
tags become labels; assignees become placeholders; and comment stories become
notes. Non-comment activity stories are skipped. Completed/open are source
states and still require explicit mapping.

`shortcut-json` is implemented under `nostrig-h0sa`, and the join the deferral
named is the mapper's substance. A Shortcut export is one JSON document whose
top-level keys are the REST v3 resource collections; a story names its state,
epic, iteration, owner, and comment authors only by opaque id, so
`workflow_state_id` means nothing without `workflows[].states[]` and an owner is
a bare UUID. Every reference is resolved against the export and an unresolvable
one is a **named refusal**, not a dropped field — which is precisely what
"treating one file as complete would silently lose references" was protecting.

Stories become tasks under Shortcut's own `sc-N` reference (the identifier the
product puts in branch names, so the imported alias stays useful to a human);
`parent_story_id` becomes the task parent; epics become projects and iterations
become cycles; the legacy per-story project is the project fallback only where
there is no epic. Stories, epics, iterations, and projects are numbered on four
independent integer sequences, so each is namespaced — an unprefixed mapper
would bind a story's cycle to an epic that merely shared its number. States and
priorities both go through the mapping config; Shortcut has no native priority
column, so a priority is read from the workspace's own `Priority` custom field,
joined through the custom-field catalog because a story's entry names only a
`field_id`. Comments become imported notes with asserted author and time, and a
deleted comment — which keeps its row and loses its text — is skipped rather
than imported as an empty note attributed to its author. A story link is written
from the subject's side only, because Shortcut stores the same link on both
stories. Uploaded files and external links are attachment URLs held to the same
signed conversation-origin allowlist as every other vendor.

One correction to the record: Shortcut's first-party admin export is **CSV**,
and there is no documented first-party JSON data-export endpoint. The entities
are documented in REST API v3 and the fixture matches them field for field; the
JSON container is the API-collection convention. The source is therefore named
`shortcut.workspace-export.v1` rather than anything implying a data-export API.

## Security and reversibility

Provider base URLs are explicit configured origins (`--github-url` and
`--gitlab-url`, with official defaults). Cross-origin redirects are refused;
GitLab cross-origin pagination is refused, while GitHub pagination links are
used only for an integer page token and every request is rebuilt against the
configured origin. Tests use hermetic HTTP servers and prove an origin named by
a GitHub pagination link is not contacted.

Fetching is read-only. The only writes are ordinary caller-signed import batch
operations through the coordinator. Dry-run prepares the exact plan without
applying it, `--journal` uses the item-1 resume journal, and reversal is the
existing signed merge-aware inverse over the resulting batch contributions.
