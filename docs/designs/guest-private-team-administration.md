# Guest and private-team administration

## Guest profile

`team-guest` maps to the distinct service role `guest`; it is not an alias for `read-only`. The role is a closed profile admitted only to `task/get`, `task/list`, `task/search`, `task/comment-add`, `project/get`, and `project/list`. A signed grant must name at least one `task_scopes` task ID or `project_scopes` project coordinate for concrete guest access. Repository scope alone grants no guest enumeration.

SCIM mappings remain owner-signed fields of `manifest.identity-authority.v1`. A group may map to `team-guest` with project scopes; SCIM then publishes the same ordinary signed grant operation as any other mapping. Task-scoped guest grants use the ordinary grant CLI. No external identity or identity-binding projection is consulted by authorization.

Task-scoped grants use `manifest.security-grant.v2`, `manifest.security-delegate.v2`, and `manifest.role-grant-snapshot.v2`. Their v1 counterparts reject `task_scopes`; operations without task scopes remain byte-compatible v1 and retain the v1 scope digest.

Task grants and project grants are deliberately independent: a project scope exposes the project row, not every task associated with it; those task IDs must also be scoped. Task visibility is applied in the projection query before sorting, pagination, and counts. Project coordinates are restricted in the SQL selector before its limit. The browser's staged team discovery fetches the public security-operation stream under the same completeness evidence as grant entities. It accepts a direct active grant snapshot only when it agrees exactly with the coordinator-signed grant operation, operation tags, closed parent DAG, and current security frontier; missing operations or revocation fail closed. Delegated grant chains and private-team data access fail closed in the browser until it has the full canonical security/epoch reducer; the owner-facing private-team panel displays signed metadata only. Task/project ceilings remain effective even when the same principal also has a broader role.

## Visibility matrix

| Surface | Guest result |
| --- | --- |
| task list/detail/search | only explicitly scoped task IDs |
| projects | only explicitly scoped project coordinates; counts use already-filtered tasks |
| cycles | no rows or counts |
| saved views and boards | board tasks and counts are filtered to visible tasks; saved-view administration is unavailable |
| dashboards and renders | no rows, counts, or render existence signal |
| customers | hidden result with zero rows/count |
| intake and triage | no guest role admission; existing submitter-only intake rule remains independent |
| administration | no guest role admission and hidden zero-count snapshot |
| analytics, reports, rollups, roadmaps, exports, task history and dependency graph | no guest role admission; browser roadmap/dashboard summaries are empty |

The registry matrix test fails if any method outside the closed set begins admitting `guest`. Store tests assert that task visibility uses the same pre-pagination path as count calculation.

## Private teams and audit

Private-team creation publishes the existing owner-signed `team` kind-30910 entity and pins an already signed epoch-rotation event. Membership continues through `grant/issue` and `grant/revoke`; the existing grant workflow performs epoch rotation and key distribution for private teams, including removal exclusion. No new key or membership mechanism is introduced.

`manifest team audit [--team]` derives its answer at the active projection generation and each team's signed security frontier. It reports only active, unexpired signed grants, their repository/project/task/method scopes, grant event evidence, and epoch/frontier evidence. The answer is computed on demand and is not a stored ACL report.

## Privacy boundary

Private means access is expressed by signed grants and epoch recipient state. Team and grant metadata remains visible on public relays. Phase 2 content encryption remains **PARTIAL**: only content actually carried in an encrypted envelope is confidential. The CLI and web panel must not describe unencrypted relay content as encrypted or private.
