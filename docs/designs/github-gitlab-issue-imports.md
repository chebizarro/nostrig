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

Shortcut is the named follow-up `nostrig-5109-shortcut-export`. Its workspace
export is a collection that must join stories, epics, iterations, members, and
comment files. A `DecodeShortcutJSON` skeleton refuses with that follow-up name;
the CLI does not advertise a misleading partial `shortcut-json` format.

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
