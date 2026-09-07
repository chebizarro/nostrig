package sqlcore

import (
	"context"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ListTaskAuditInputs returns every verified kind-1900 operation addressed to a
// task, including events without effective authorization or a generation
// disposition. History must not silently turn missing policy evidence into an
// allow, so the joins are deliberately left joins.
func (r *readTx) ListTaskAuditInputs(ctx context.Context, key indexstore.TaskKey, generationID string) ([]indexstore.TaskAuditInput, error) {
	rows, err := r.q.QueryContext(ctx, `SELECT
		v.event_id, v.kind, v.pubkey, v.created_at, v.repository, v.task_id,
		v.record_json, a.record_json, q.record_json, d.record_json
		FROM valid_events v
		LEFT JOIN authorization_evidence a
			ON a.event_id=v.event_id AND a.attempt_sequence=(
				SELECT ae.attempt_sequence FROM authorization_evidence ae
				WHERE ae.event_id=v.event_id
				ORDER BY ae.effective DESC, ae.attempt_sequence DESC LIMIT 1
			)
		LEFT JOIN event_quarantine q ON q.event_id=v.event_id
		LEFT JOIN event_generation_dispositions d
			ON d.repository=v.repository AND d.generation_id=? AND d.event_id=v.event_id
		WHERE v.repository=? AND v.task_id=? AND v.kind=?
		ORDER BY v.created_at, v.event_id`, generationID, key.Repository, key.TaskID, protocol.KindOperation)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	output := make([]indexstore.TaskAuditInput, 0)
	for rows.Next() {
		var eventID, pubkey, repository, taskID string
		var kind int
		var createdAt int64
		var eventBody, authorizationBody, quarantineBody, dispositionBody []byte
		if err := rows.Scan(&eventID, &kind, &pubkey, &createdAt, &repository, &taskID,
			&eventBody, &authorizationBody, &quarantineBody, &dispositionBody); err != nil {
			return nil, err
		}
		event, err := decodeRecord[indexstore.ValidEventRecord](eventBody, "task audit event")
		if err != nil {
			return nil, err
		}
		if event.EventID != eventID || event.Kind != kind || event.PubKey != pubkey ||
			event.CreatedAt != createdAt || event.Repository != repository || event.TaskID != taskID ||
			repository != key.Repository || taskID != key.TaskID || kind != protocol.KindOperation {
			return nil, fmt.Errorf("%w: task audit event row identity disagrees with canonical record for %s", indexstore.ErrIntegrityViolation, eventID)
		}
		input := indexstore.TaskAuditInput{Event: event}
		if len(authorizationBody) != 0 {
			authorization, err := decodeRecord[indexstore.AuthorizationEvidence](authorizationBody, "task audit authorization")
			if err != nil {
				return nil, err
			}
			if authorization.EventID != eventID {
				return nil, fmt.Errorf("%w: task audit authorization identity disagrees for %s", indexstore.ErrIntegrityViolation, eventID)
			}
			input.Authorization = &authorization
		}
		if len(quarantineBody) != 0 {
			quarantine, err := decodeRecord[indexstore.QuarantineRecord](quarantineBody, "task audit quarantine")
			if err != nil {
				return nil, err
			}
			if quarantine.EventID != eventID {
				return nil, fmt.Errorf("%w: task audit quarantine identity disagrees for %s", indexstore.ErrIntegrityViolation, eventID)
			}
			input.Quarantine = &quarantine
		}
		if len(dispositionBody) != 0 {
			disposition, err := decodeRecord[indexstore.DispositionRecord](dispositionBody, "task audit disposition")
			if err != nil {
				return nil, err
			}
			if disposition.EventID != eventID || disposition.Repository != key.Repository ||
				disposition.GenerationID != generationID || disposition.Task != key {
				return nil, fmt.Errorf("%w: task audit disposition identity disagrees for %s", indexstore.ErrIntegrityViolation, eventID)
			}
			input.Disposition = &disposition
		}
		output = append(output, input)
	}
	return output, rows.Err()
}
