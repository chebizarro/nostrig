package indexstore

// TaskAuditInput joins one verified task operation with the durable policy and
// generation evidence used to interpret it. Nil evidence is meaningful: it
// denotes an authorization attempt or generation interpretation that is not
// available, rather than an implicit allow.
type TaskAuditInput struct {
	Event         ValidEventRecord       `json:"event"`
	Authorization *AuthorizationEvidence `json:"authorization,omitempty"`
	Quarantine    *QuarantineRecord      `json:"quarantine,omitempty"`
	Disposition   *DispositionRecord     `json:"disposition,omitempty"`
}
