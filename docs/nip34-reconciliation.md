# NIP-34 and Gitea reconciliation

`manifest nip34 reconcile` compares the canonical Manifest task ledger with
trusted NIP-34 status events and explicitly linked Gitea issues. The command is
report-only unless `--repair` is supplied.

```bash
manifest nip34 reconcile \
  --repo-addr 30617:<owner>:repo \
  --author <canonical-task-author> \
  --relay wss://relay.example \
  --gitea-url https://gitea.example \
  --gitea-token-file /run/secrets/gitea-token

manifest nip34 reconcile ... --repair \
  --signer-bunker-url 'bunker://<maintainer>?relay=wss://relay.example'
```

A stable Gitea link is established explicitly with
`--gitea-repo owner/repo --link task-id=issue-number`. Manifest never matches
issues by title, ordering, or fuzzy text, and it does not create Gitea issues.

## Trust

Only status events signed by the repository owner or a valid pubkey in the
latest kind-30617 `maintainers` tags affect state. Signatures are verified
after relay fetch. Newer status events from other authors are reported as
`untrusted_nip34_status` and ignored. Status writeback and repair require the
canonical signer to be a current repository maintainer.

## Stable identities and revisions

The NIP-34 identity remains `nostr.id`, `nostr.kind`, `nostr.pubkey`, and
`nip34.repo_addr`. A Gitea link is the all-or-none tuple:

- `gitea.base_url`
- `gitea.owner`
- `gitea.repo`
- `gitea.issue_number`
- derived `gitea.issue_url`

Canonical task events index the link with
`["r", "<issue-url>", "", "gitea-issue"]` and reject tags that disagree with
the canonical JSON content.

The task metadata retains the legacy `sync.nostrig.*` compatibility keys and records deterministic source and last-synchronized revisions
for `nostrig`, `nip34`, and `gitea`, plus `sync.origin` and
`sync.origin_revision`. `sync.*` keys are excluded from material task
revision calculation, so recording a checkpoint cannot itself trigger another
external update. Reconciler-authored NIP-34 status events carry `origin=nostrig`
and `task-revision` audit tags. Echo suppression is semantic: matching state
is never rewritten even if origin tags are absent.

## Development automation observation boundary

Development automation treats a commit landing on the configured default branch
as the provider-independent identity. `LogicalCommitKey(repository-binding,
merge-or-landing-SHA)` is therefore shared by the read-only Gitea/Forgejo poller
and signed NIP-34 relay observations. A Gitea pull-request number is forge-local
metadata: `LogicalMergeKey(repository-binding, PR-number, merge-SHA)` is retained
as an origin link that enriches, but never replaces, the shared commit record.
Equivalent observations coalesce in either arrival order and do not invoke a
planner twice. Rewritten or deleted forge pull requests add source revisions;
they do not delete earlier automation actions.

A `RepositoryBinding` explicitly binds the Gitea owner/repository and configured
forge origin to one kind-30617 coordinate and its announced clone URLs. A
mismatch is a configuration failure, not a second repository identity. The
poller performs only conditional GET requests to that configured forge origin;
the NIP-34 source accepts only signature-valid existing repository, state,
patch, pull-request, and status kinds from the configured relays.

GitHub and GitLab adapters are deliberately deferred to later
integrations-platform beads. They will implement the same `ObservationSource`
interface. GRASP is not used as a dependency.

## Field authority

| Fields | Authority | Repair direction |
|---|---|---|
| Task ID and NIP-34 root/repository identity | Manifest link / original NIP-34 root | Never inferred or rewritten |
| Title and description on a Gitea-linked task | Gitea | Gitea to Manifest |
| Open/closed state | Manifest | Manifest to Gitea and NIP-34 |
| In-progress, blocked, deferred detail | Manifest | Projects externally as open |
| Priority, dependencies, assignment, queue, review, quality, evidence | Manifest | Not synchronized |
| Labels, comments, milestones | Local to each system | Not synchronized |

Repair uses a canonical task event-ID precondition before publishing updated
task state. Gitea updates PATCH only `state` and use `If-Match` when an ETag
is available. Partial repairs are safe to rerun: semantic comparison converges
without repeating logical writes.

## One-way automation rules

Forge and NIP-34 inputs flow one way into normalized logical observations. They never mirror, rewrite, or delete source state, and origin revisions are audit evidence rather than authority to reverse an already journaled action. A rewritten PR or superseded commit is a new revision/evidence cut; it does not erase earlier actions.

Parent suggestions are triggered only by exact child lifecycle operations already applied in the local projection. A NIP-34 root, status, forge ACK, or coordinator ACK cannot directly trigger parent work. The resulting suggestion is an existing immutable task note published through the same signed relay path; no new NIP-34 kind or status is introduced.
