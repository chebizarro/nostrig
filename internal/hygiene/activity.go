package hygiene

// ActivitySource names exactly which canonical fact produced a task's last
// activity timestamp. It is part of the report contract so operators can tell
// a genuinely idle task from one whose history is simply unavailable.
type ActivitySource string

const (
	// ActivityFromUpdatedAt means the canonical checkpoint UpdatedAt was later
	// than any accepted operation (or was the only available timestamp).
	ActivityFromUpdatedAt ActivitySource = "updated_at"
	// ActivityFromOperation means the latest allowed and applied kind-1900
	// operation was later than UpdatedAt (or was the only available timestamp).
	ActivityFromOperation ActivitySource = "operation"
	// ActivityFromBoth means both primary timestamps agree exactly.
	ActivityFromBoth ActivitySource = "both"
	// ActivityFromCreatedAtFallback is used only when both primary timestamps
	// are absent and the checkpoint still records a creation time.
	ActivityFromCreatedAtFallback ActivitySource = "created_at_fallback"
	// ActivityUnknown means no canonical timestamp exists at all. Unknown is
	// never silently treated as recent.
	ActivityUnknown ActivitySource = "unknown"
)

// TaskActivity is the derived, deterministic activity fact for one task.
// Unix zero is a valid timestamp and is normally stale; it is never confused
// with an absent timestamp.
type TaskActivity struct {
	LastActivityAt *int64         `json:"last_activity_at,omitempty"`
	Source         ActivitySource `json:"activity_source"`
}

// deriveActivity folds the canonical checkpoint timestamps and the latest
// accepted operation timestamp into one activity fact. The operation timestamp
// comes from the signed outer event, while UpdatedAt and CreatedAt come from
// TaskStateV3, so neither alone truthfully covers imported, checkpoint-only,
// and post-update histories.
func deriveActivity(updatedAt, operationAt, createdAt *int64) TaskActivity {
	switch {
	case updatedAt != nil && operationAt != nil:
		switch {
		case *updatedAt > *operationAt:
			return TaskActivity{LastActivityAt: cloneInt64(updatedAt), Source: ActivityFromUpdatedAt}
		case *operationAt > *updatedAt:
			return TaskActivity{LastActivityAt: cloneInt64(operationAt), Source: ActivityFromOperation}
		default:
			return TaskActivity{LastActivityAt: cloneInt64(updatedAt), Source: ActivityFromBoth}
		}
	case updatedAt != nil:
		return TaskActivity{LastActivityAt: cloneInt64(updatedAt), Source: ActivityFromUpdatedAt}
	case operationAt != nil:
		return TaskActivity{LastActivityAt: cloneInt64(operationAt), Source: ActivityFromOperation}
	case createdAt != nil:
		return TaskActivity{LastActivityAt: cloneInt64(createdAt), Source: ActivityFromCreatedAtFallback}
	default:
		return TaskActivity{Source: ActivityUnknown}
	}
}

func cloneInt64(value *int64) *int64 {
	if value == nil {
		return nil
	}
	copied := *value
	return &copied
}
