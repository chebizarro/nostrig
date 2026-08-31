package indexstore

// TaskActivityRecord is the repository-wide activity fact stored outside the
// canonical task checkpoint. The checkpoint timestamps remain application
// semantics; this record exposes only the latest accepted operation timestamp.
type TaskActivityRecord struct {
	TaskKey                  TaskKey `json:"task_key"`
	ProjectionRevision       string  `json:"projection_revision"`
	LatestAppliedOperationAt *int64  `json:"latest_applied_operation_at,omitempty"`
}
