// Package cliapp contains CLI-neutral application orchestration shared by the
// native Manifest command and compatibility shells. It never owns a renderer
// or a process exit-code table.
package cliapp

// RefusalCode is a stable, machine-readable refusal identifier.
//
// It is deliberately a string alias: the wire value is the constant, not a
// numeric index that a reorder would break. Every Conflict/Usage/Rejected/etc.
// call site must pass one of these constants rather than a bare string.
type RefusalCode string

// Condition returns the ErrorKind a caller should report for this code.
func (c RefusalCode) Condition() ErrorKind {
	switch c {
	case ReasonRevisionMismatch, ReasonTeamKeyEpochForked, ReasonEpochKeyStale,
		ReasonQueueLocked, ReasonQueueVersionConflict, ReasonQueueLeased,
		ReasonQueueFlushConflicted, ReasonRemoteRejected:
		return ErrorConflict
	case ReasonFormulaInvalid, ReasonFormulaCookFailed,
		ReasonRotationWithoutRecipients, ReasonDispatchRosterEmpty,
		ReasonNotificationPrefsPlaintextRefused, ReasonNotificationPrefsCoordinatorMismatch:
		return ErrorUsage
	case ReasonEpochDistributionFailed:
		return ErrorInternal
	case ReasonEpochKeyNotHeld, ReasonDispatchRosterUnauthorized,
		ReasonNotificationSubscriptionUnauthorized:
		return ErrorRejected
	case ReasonSnapshotPrincipal, ReasonSnapshotRoles, ReasonSnapshotRepositoryScopes,
		ReasonSnapshotProjectScopes, ReasonSnapshotTaskScopes, ReasonSnapshotMethodScopes,
		ReasonSnapshotApp, ReasonSnapshotRevokeGrantID:
		return ErrorRejected
	default:
		return ErrorInternal
	}
}

// Conflict (concurrent state) — genuine conflicts where the caller's view of
// state is stale or claimed by another actor. Remediation: refresh and retry.
const (
	ReasonRevisionMismatch     RefusalCode = "revision_mismatch"
	ReasonTeamKeyEpochForked   RefusalCode = "team_key_epoch_forked"
	ReasonEpochKeyStale        RefusalCode = "epoch_key_stale"
	ReasonQueueLocked          RefusalCode = "queue_locked"
	ReasonQueueVersionConflict RefusalCode = "queue_version_conflict"
	ReasonQueueLeased          RefusalCode = "queue_leased"
	ReasonQueueFlushConflicted RefusalCode = "queue_flush_conflicted"
)

// Usage — bad input or precondition violation. Remediation: fix the input.
const (
	ReasonFormulaInvalid                       RefusalCode = "formula_invalid"
	ReasonFormulaCookFailed                    RefusalCode = "cook_failed"
	ReasonRotationWithoutRecipients            RefusalCode = "rotation_without_recipients"
	ReasonDispatchRosterEmpty                  RefusalCode = "dispatch_roster_empty"
	ReasonNotificationPrefsPlaintextRefused    RefusalCode = "notification_prefs_plaintext_refused"
	ReasonNotificationPrefsCoordinatorMismatch RefusalCode = "notification_prefs_coordinator_mismatch"
)

// Internal — operational errors. Remediation: report to operator.
const (
	ReasonEpochDistributionFailed RefusalCode = "epoch_distribution_failed"
)

// Rejected — authority/capability refusals. Remediation: review policy.
const (
	ReasonEpochKeyNotHeld                      RefusalCode = "epoch_key_not_held"
	ReasonDispatchRosterUnauthorized           RefusalCode = "dispatch_roster_unauthorized"
	ReasonNotificationSubscriptionUnauthorized RefusalCode = "notification_subscription_unauthorized"
)

// RemoteRejected — an omnibus code for remote coordinator refusals sub-classified
// by the coordinator's reason in the response data.
const (
	ReasonRemoteRejected RefusalCode = "remote_rejected"
)

// Snapshot agreement — uo34: grant snapshot must agree with the operation.
const (
	ReasonSnapshotPrincipal        RefusalCode = "snapshot_principal_mismatch"
	ReasonSnapshotRoles            RefusalCode = "snapshot_roles_mismatch"
	ReasonSnapshotRepositoryScopes RefusalCode = "snapshot_repository_scopes_mismatch"
	ReasonSnapshotProjectScopes    RefusalCode = "snapshot_project_scopes_mismatch"
	ReasonSnapshotTaskScopes       RefusalCode = "snapshot_task_scopes_mismatch"
	ReasonSnapshotMethodScopes     RefusalCode = "snapshot_method_scopes_mismatch"
	ReasonSnapshotApp              RefusalCode = "snapshot_app_mismatch"
	ReasonSnapshotRevokeGrantID    RefusalCode = "snapshot_revoke_grant_id_mismatch"
)
