package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (r *readTx) IntakeRequestRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.IntakeRequestRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM intake_request_revisions WHERE repository=? AND generation_id=? AND event_id=?`,
		repository, generationID, eventID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.IntakeRequestRecord{}, false, nil
	}
	if err != nil {
		return indexstore.IntakeRequestRecord{}, false, err
	}
	record, err := decodeIntakeRequest(body, generationID)
	if err != nil {
		return indexstore.IntakeRequestRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.IntakeRequestRecord{}, false, fmt.Errorf("%w: intake request revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListIntakeRequestRevisions(ctx context.Context, generationID string, query indexstore.IntakeRequestQuery) ([]indexstore.IntakeRequestRecord, error) {
	statement := `SELECT record_json FROM intake_request_revisions WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Coordinate != "" {
		statement += ` AND coordinate=?`
		args = append(args, query.Coordinate)
	}
	if query.Submitter != "" {
		statement += ` AND submitter=?`
		args = append(args, query.Submitter)
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	// Ordering by (created_at, event_id) is the same total order replaceable
	// resolution uses, so a fold over these rows is arrival-order independent.
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.IntakeRequestRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeIntakeRequest(body, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) IntakeTriage(ctx context.Context, key indexstore.IntakeRequestKey, generationID string) (indexstore.IntakeTriageRecord, bool, error) {
	coordinate, err := key.Coordinate()
	if err != nil {
		return indexstore.IntakeTriageRecord{}, false, err
	}
	var body []byte
	err = r.q.QueryRowContext(ctx, `SELECT record_json FROM intake_triage_projections WHERE repository=? AND generation_id=? AND coordinate=?`,
		key.Repository, generationID, coordinate).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.IntakeTriageRecord{}, false, nil
	}
	if err != nil {
		return indexstore.IntakeTriageRecord{}, false, err
	}
	record, decodeErr := decodeIntakeTriage(body, generationID)
	return record, decodeErr == nil, decodeErr
}

// ListIntakeTriage lists folded intakes.
//
// The disposition filter is validated rather than defaulted. An unstated filter
// would silently omit quarantined rows from a rebuild, an audit, or a triager's
// own queue, and it would look like a safety default while buying nothing: this
// layer is not the authorization boundary, and it holds what it holds.
func (r *readTx) ListIntakeTriage(ctx context.Context, generationID string, query indexstore.IntakeRequestQuery) ([]indexstore.IntakeTriageRecord, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	statement := `SELECT record_json FROM intake_triage_projections WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	// One predicate, applied before ordering and limiting, so a caller's own
	// submissions do not need a second query whose page boundaries could never
	// be reconciled with the first's.
	switch query.Disposition {
	case indexstore.IntakeDispositionFilterAdmitted, indexstore.IntakeDispositionFilterQuarantined:
		wanted := string(protocol.IntakeDispositionAdmitted)
		if query.Disposition == indexstore.IntakeDispositionFilterQuarantined {
			wanted = string(protocol.IntakeDispositionQuarantined)
		}
		if query.OrSubmitter != "" {
			statement += ` AND (disposition=? OR submitter=?)`
			args = append(args, wanted, query.OrSubmitter)
		} else {
			statement += ` AND disposition=?`
			args = append(args, wanted)
		}
	}
	if query.Submitter != "" {
		statement += ` AND submitter=?`
		args = append(args, query.Submitter)
	}
	if query.Coordinate != "" {
		statement += ` AND coordinate=?`
		args = append(args, query.Coordinate)
	}
	if query.State != "" {
		statement += ` AND state=?`
		args = append(args, string(query.State))
	}
	if query.LinkedTask != "" {
		statement += ` AND linked_task=?`
		args = append(args, query.LinkedTask)
	}
	statement += ` ORDER BY submitted_at, coordinate`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.IntakeTriageRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeIntakeTriage(body, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) IntakeConfiguration(ctx context.Context, repository, generationID string) (indexstore.IntakeConfigurationRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM intake_configuration_projections WHERE repository=? AND generation_id=?`,
		repository, generationID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.IntakeConfigurationRecord{}, false, nil
	}
	if err != nil {
		return indexstore.IntakeConfigurationRecord{}, false, err
	}
	record, decodeErr := decodeIntakeConfiguration(body, generationID)
	return record, decodeErr == nil, decodeErr
}

func (r *readTx) IntakeConfigurationRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.IntakeConfigurationRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM intake_configuration_revisions WHERE repository=? AND generation_id=? AND event_id=?`,
		repository, generationID, eventID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.IntakeConfigurationRecord{}, false, nil
	}
	if err != nil {
		return indexstore.IntakeConfigurationRecord{}, false, err
	}
	record, err := decodeIntakeConfiguration(body, generationID)
	if err != nil {
		return indexstore.IntakeConfigurationRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.IntakeConfigurationRecord{}, false, fmt.Errorf("%w: intake configuration revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListIntakeConfigurationRevisions(ctx context.Context, generationID string, query indexstore.IntakeConfigurationQuery) ([]indexstore.IntakeConfigurationRecord, error) {
	statement := `SELECT record_json FROM intake_configuration_revisions WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.IntakeConfigurationRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeIntakeConfiguration(body, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) ListIntakeDecisions(ctx context.Context, generationID string, query indexstore.IntakeDecisionQuery) ([]indexstore.IntakeDecisionRecord, error) {
	statement := `SELECT record_json FROM intake_decisions WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Intake != "" {
		statement += ` AND intake=?`
		args = append(args, query.Intake)
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	if query.LinkedTask != "" {
		statement += ` AND linked_task=?`
		args = append(args, query.LinkedTask)
	}
	if query.MergedInto != "" {
		statement += ` AND merged_into=?`
		args = append(args, query.MergedInto)
	}
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.IntakeDecisionRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeIntakeDecision(body, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (r *readTx) IntakePolicySnapshot(ctx context.Context, repository, generationID string) (indexstore.IntakePolicySnapshot, bool, error) {
	var policy, policyEventID, digest string
	var settings []byte
	var resolvedAt int64
	err := r.q.QueryRowContext(ctx, `SELECT policy,policy_event_id,settings_digest,settings_json,resolved_at FROM intake_policy_snapshots WHERE repository=? AND generation_id=?`,
		repository, generationID).Scan(&policy, &policyEventID, &digest, &settings, &resolvedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.IntakePolicySnapshot{}, false, nil
	}
	if err != nil {
		return indexstore.IntakePolicySnapshot{}, false, err
	}
	snapshot := indexstore.IntakePolicySnapshot{
		Repository: repository, ProjectionGeneration: generationID,
		Policy: policy, PolicyEventID: policyEventID,
		SettingsJSON: settings, ResolvedAt: resolvedAt,
	}
	decoded, err := decodeRecord[protocol.RepositoryPolicy](settings, "intake policy snapshot")
	if err != nil {
		return indexstore.IntakePolicySnapshot{}, false, err
	}
	snapshot.Settings = decoded
	canonical, err := indexstore.CanonicalIntakePolicySnapshot(snapshot)
	if err != nil || canonical.SettingsDigest != digest {
		return indexstore.IntakePolicySnapshot{}, false, fmt.Errorf("%w: intake policy snapshot is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.ResolvedAt = resolvedAt
	return canonical, true, nil
}

func (w *writeTx) PutIntakePolicySnapshot(ctx context.Context, snapshot indexstore.IntakePolicySnapshot) error {
	canonical, err := indexstore.CanonicalIntakePolicySnapshot(snapshot)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO intake_policy_snapshots(repository,generation_id,policy,policy_event_id,settings_digest,settings_json,resolved_at)
		VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id) DO UPDATE SET policy=excluded.policy,policy_event_id=excluded.policy_event_id,settings_digest=excluded.settings_digest,settings_json=excluded.settings_json,resolved_at=excluded.resolved_at`,
		canonical.Repository, canonical.ProjectionGeneration, canonical.Policy, canonical.PolicyEventID,
		canonical.SettingsDigest, []byte(canonical.SettingsJSON), canonical.ResolvedAt)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) PutIntakeRequestRevision(ctx context.Context, record indexstore.IntakeRequestRecord) error {
	canonical, err := indexstore.CanonicalIntakeRequestRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO intake_request_revisions(repository,generation_id,event_id,coordinate,submitter,intake_id,source,sla_policy,configuration_event_id,supersedes_intake,has_proof_of_work,declared_difficulty_bits,author,created_at,policy,policy_event_id,canonical_data_digest,authorization_evidence_coordinate,completeness,reason,projection_digest,form_template_event_id,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,reason=excluded.reason,projection_digest=excluded.projection_digest,form_template_event_id=excluded.form_template_event_id,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Coordinate,
		canonical.Key.Submitter, canonical.Key.IntakeID, string(canonical.Request.Source),
		canonical.Request.SLAPolicy, canonical.Request.ConfigurationEventID, canonical.Request.SupersedesIntake,
		boolToInt(canonical.HasProofOfWork), canonical.DeclaredDifficultyBits, canonical.Author, canonical.CreatedAt,
		canonical.Policy, canonical.PolicyEventID, canonical.CanonicalDataDigest,
		canonical.AuthorizationEvidenceCoordinate, canonical.Completeness, string(canonical.Reason),
		canonical.ProjectionDigest, canonical.Request.Form.TemplateEventID, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) PutIntakeConfigurationRevision(ctx context.Context, record indexstore.IntakeConfigurationRecord) error {
	canonical, err := indexstore.CanonicalIntakeConfigurationRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO intake_configuration_revisions(repository,generation_id,event_id,default_sla_policy,policy_count,author,created_at,canonical_data_digest,authorization_evidence_coordinate,completeness,reason,projection_digest,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,reason=excluded.reason,projection_digest=excluded.projection_digest,record_json=excluded.record_json`,
		canonical.Repository, canonical.ProjectionGeneration, canonical.EventID,
		canonical.Configuration.DefaultSLAPolicy, len(canonical.Configuration.SLAPolicies),
		canonical.Author, canonical.CreatedAt, canonical.CanonicalDataDigest,
		canonical.AuthorizationEvidenceCoordinate, canonical.Completeness, string(canonical.Reason),
		canonical.ProjectionDigest, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceIntakeConfigurationProjection(ctx context.Context, record indexstore.IntakeConfigurationRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalIntakeConfigurationRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM intake_configuration_projections WHERE repository=? AND generation_id=?`,
		"intake configuration", expected, canonical.Repository, canonical.ProjectionGeneration)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO intake_configuration_projections(repository,generation_id,event_id,default_sla_policy,author,created_at,completeness,reason,row_revision,projection_digest,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id) DO UPDATE SET event_id=excluded.event_id,default_sla_policy=excluded.default_sla_policy,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,reason=excluded.reason,row_revision=excluded.row_revision,projection_digest=excluded.projection_digest,record_json=excluded.record_json`,
		canonical.Repository, canonical.ProjectionGeneration, canonical.EventID,
		canonical.Configuration.DefaultSLAPolicy, canonical.Author, canonical.CreatedAt,
		canonical.Completeness, string(canonical.Reason), canonical.RowRevision,
		canonical.ProjectionDigest, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func (w *writeTx) PutIntakeDecision(ctx context.Context, record indexstore.IntakeDecisionRecord) error {
	canonical, err := indexstore.CanonicalIntakeDecisionRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO intake_decisions(repository,generation_id,event_id,intake,intake_event_id,op,author,created_at,linked_task,merged_into,policy,policy_event_id,grant_event_id,canonical_data_digest,authorization_evidence_coordinate,disposition,completeness,reason,projection_digest,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET disposition=excluded.disposition,completeness=excluded.completeness,reason=excluded.reason,projection_digest=excluded.projection_digest,record_json=excluded.record_json`,
		canonical.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Intake,
		canonical.IntakeEventID, string(canonical.Op), canonical.Author, canonical.CreatedAt,
		canonical.LinkedTask, canonical.MergedInto, canonical.Policy, canonical.PolicyEventID,
		canonical.Grant, canonical.CanonicalDataDigest, canonical.AuthorizationEvidenceCoordinate,
		string(canonical.Disposition), canonical.Completeness, string(canonical.Reason),
		canonical.ProjectionDigest, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceIntakeTriageProjection(ctx context.Context, record indexstore.IntakeTriageRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalIntakeTriageRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM intake_triage_projections WHERE repository=? AND generation_id=? AND coordinate=?`,
		"intake triage", expected, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Coordinate)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	mergedInto, routeQueue := "", ""
	if canonical.MergeTarget != nil {
		if canonical.MergeTarget.Type == protocol.IntakeMergeIntoIntake {
			mergedInto = canonical.MergeTarget.Intake
		} else {
			mergedInto = canonical.MergeTarget.Task
		}
	}
	if canonical.RouteTarget != nil {
		routeQueue = canonical.RouteTarget.Queue
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO intake_triage_projections(repository,generation_id,coordinate,submitter,intake_id,has_request,current_event_id,submitted_at,state,state_event_id,baseline_disposition,disposition,disposition_event_id,applied_policy_event_id,linked_task,merged_into,snooze_until,route_queue,sla_policy,respond_by,resolve_by,responded_at,resolved_at,sla_settled,completeness,reason,row_revision,projection_digest,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,coordinate) DO UPDATE SET submitter=excluded.submitter,intake_id=excluded.intake_id,has_request=excluded.has_request,current_event_id=excluded.current_event_id,submitted_at=excluded.submitted_at,state=excluded.state,state_event_id=excluded.state_event_id,baseline_disposition=excluded.baseline_disposition,disposition=excluded.disposition,disposition_event_id=excluded.disposition_event_id,applied_policy_event_id=excluded.applied_policy_event_id,linked_task=excluded.linked_task,merged_into=excluded.merged_into,snooze_until=excluded.snooze_until,route_queue=excluded.route_queue,sla_policy=excluded.sla_policy,respond_by=excluded.respond_by,resolve_by=excluded.resolve_by,responded_at=excluded.responded_at,resolved_at=excluded.resolved_at,sla_settled=excluded.sla_settled,completeness=excluded.completeness,reason=excluded.reason,row_revision=excluded.row_revision,projection_digest=excluded.projection_digest,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Coordinate,
		canonical.Key.Submitter, canonical.Key.IntakeID, boolToInt(canonical.HasRequest),
		canonical.CurrentEventID, canonical.SubmittedAt, string(canonical.State), canonical.StateEventID,
		string(canonical.BaselineDisposition), string(canonical.Disposition), canonical.DispositionEventID,
		canonical.AppliedPolicyEventID, canonical.LinkedTask, mergedInto, canonical.SnoozeUntil, routeQueue,
		canonical.SLA.PolicyID, canonical.SLA.RespondBy, canonical.SLA.ResolveBy,
		canonical.SLA.RespondedAt, canonical.SLA.ResolvedAt,
		boolToInt(canonical.SLA.Settled), canonical.Completeness, string(canonical.Reason),
		canonical.RowRevision, canonical.ProjectionDigest, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

// ListIntakeRequestRevisionsByFormTemplate answers "which requests are waiting
// on this exact form definition" from an index rather than a scan, so a
// template arriving late releases exactly the requests that pinned it.
func (r *readTx) ListIntakeRequestRevisionsByFormTemplate(ctx context.Context, generationID, repository, templateEventID string) ([]indexstore.IntakeRequestRecord, error) {
	if templateEventID == "" {
		// An empty pin is not a pin. Matching on it would return every request
		// that named no form at all, which is the opposite of the question.
		return []indexstore.IntakeRequestRecord{}, nil
	}
	rows, err := r.q.QueryContext(ctx,
		`SELECT record_json FROM intake_request_revisions WHERE repository=? AND generation_id=? AND form_template_event_id=? ORDER BY created_at, event_id`,
		repository, generationID, templateEventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.IntakeRequestRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeIntakeRequest(body, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func decodeIntakeRequest(body []byte, generationID string) (indexstore.IntakeRequestRecord, error) {
	record, err := decodeRecord[indexstore.IntakeRequestRecord](body, "intake request revision")
	if err != nil {
		return indexstore.IntakeRequestRecord{}, err
	}
	if record.ProjectionGeneration != generationID {
		return indexstore.IntakeRequestRecord{}, fmt.Errorf("%w: intake request identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalIntakeRequestRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.IntakeRequestRecord{}, fmt.Errorf("%w: intake request revision is not canonical", indexstore.ErrIntegrityViolation)
	}
	return canonical, nil
}

func decodeIntakeConfiguration(body []byte, generationID string) (indexstore.IntakeConfigurationRecord, error) {
	record, err := decodeRecord[indexstore.IntakeConfigurationRecord](body, "intake configuration")
	if err != nil {
		return indexstore.IntakeConfigurationRecord{}, err
	}
	if record.ProjectionGeneration != generationID {
		return indexstore.IntakeConfigurationRecord{}, fmt.Errorf("%w: intake configuration identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalIntakeConfigurationRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.IntakeConfigurationRecord{}, fmt.Errorf("%w: intake configuration is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}

func decodeIntakeDecision(body []byte, generationID string) (indexstore.IntakeDecisionRecord, error) {
	record, err := decodeRecord[indexstore.IntakeDecisionRecord](body, "intake decision")
	if err != nil {
		return indexstore.IntakeDecisionRecord{}, err
	}
	if record.ProjectionGeneration != generationID {
		return indexstore.IntakeDecisionRecord{}, fmt.Errorf("%w: intake decision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalIntakeDecisionRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.IntakeDecisionRecord{}, fmt.Errorf("%w: intake decision is not canonical", indexstore.ErrIntegrityViolation)
	}
	return canonical, nil
}

func decodeIntakeTriage(body []byte, generationID string) (indexstore.IntakeTriageRecord, error) {
	record, err := decodeRecord[indexstore.IntakeTriageRecord](body, "intake triage projection")
	if err != nil {
		return indexstore.IntakeTriageRecord{}, err
	}
	if record.ProjectionGeneration != generationID {
		return indexstore.IntakeTriageRecord{}, fmt.Errorf("%w: intake triage identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	rowRevision := record.RowRevision
	canonical, err := indexstore.CanonicalIntakeTriageRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest {
		return indexstore.IntakeTriageRecord{}, fmt.Errorf("%w: intake triage projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = rowRevision
	return canonical, nil
}

func (r *readTx) ListIntakeDecisionsByPin(ctx context.Context, generationID, repository, intakeEventID string) ([]indexstore.IntakeDecisionRecord, error) {
	rows, err := r.q.QueryContext(ctx,
		`SELECT record_json FROM intake_decisions WHERE repository=? AND generation_id=? AND intake_event_id=? ORDER BY created_at, event_id`,
		repository, generationID, intakeEventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.IntakeDecisionRecord{}
	for rows.Next() {
		var body []byte
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		record, err := decodeIntakeDecision(body, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

// PutIntakePolicySnapshotIfAbsent is the first-use install: the first
// resolution wins and every concurrent fold agrees with it, rather than two
// callers overwriting one another with different revisions.
func (w *writeTx) PutIntakePolicySnapshotIfAbsent(ctx context.Context, snapshot indexstore.IntakePolicySnapshot) error {
	canonical, err := indexstore.CanonicalIntakePolicySnapshot(snapshot)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO intake_policy_snapshots(repository,generation_id,policy,policy_event_id,settings_digest,settings_json,resolved_at)
		VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id) DO NOTHING`,
		canonical.Repository, canonical.ProjectionGeneration, canonical.Policy, canonical.PolicyEventID,
		canonical.SettingsDigest, []byte(canonical.SettingsJSON), canonical.ResolvedAt)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}
