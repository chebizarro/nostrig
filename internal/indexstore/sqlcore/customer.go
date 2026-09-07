package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) Customer(ctx context.Context, key indexstore.CustomerKey, generationID string) (indexstore.CustomerRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM customer_projections WHERE repository=? AND generation_id=? AND customer_id=?`, key.Repository, generationID, key.ID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.CustomerRecord{}, false, nil
	}
	if err != nil {
		return indexstore.CustomerRecord{}, false, err
	}
	record, err := decodeCustomer(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) CustomerRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.CustomerRecord, bool, error) {
	var customerID string
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT customer_id,record_json FROM customer_revisions WHERE repository=? AND generation_id=? AND event_id=?`, repository, generationID, eventID).Scan(&customerID, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.CustomerRecord{}, false, nil
	}
	if err != nil {
		return indexstore.CustomerRecord{}, false, err
	}
	record, err := decodeCustomer(body, indexstore.CustomerKey{Repository: repository, ID: customerID}, generationID)
	if err != nil {
		return indexstore.CustomerRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.CustomerRecord{}, false, fmt.Errorf("%w: customer revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListCustomers(ctx context.Context, generationID string, query indexstore.CustomerQuery) ([]indexstore.CustomerRecord, error) {
	statement, args := customerSelector(`SELECT DISTINCT c.customer_id,c.record_json FROM customer_projections c`, generationID, query)
	statement += ` ORDER BY c.name,c.coordinate`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanCustomers(ctx, generationID, query.Repository, statement, args)
}

func (r *readTx) ListCustomerRevisions(ctx context.Context, generationID string, query indexstore.CustomerQuery) ([]indexstore.CustomerRecord, error) {
	statement := `SELECT c.customer_id,c.record_json FROM customer_revisions c WHERE c.repository=? AND c.generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Coordinate != "" {
		statement += ` AND c.coordinate=?`
		args = append(args, query.Coordinate)
	}
	if query.EventID != "" {
		statement += ` AND c.event_id=?`
		args = append(args, query.EventID)
	}
	statement += ` ORDER BY c.created_at,c.event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanCustomers(ctx, generationID, query.Repository, statement, args)
}

func customerSelector(prefix, generationID string, query indexstore.CustomerQuery) (string, []any) {
	statement := prefix
	args := []any{}
	if query.RequestKind != "" || query.RequestRef != "" {
		statement += ` JOIN customer_request_links l ON l.repository=c.repository AND l.generation_id=c.generation_id AND l.customer_id=c.customer_id`
	}
	statement += ` WHERE c.repository=? AND c.generation_id=?`
	args = append(args, query.Repository, generationID)
	if query.Coordinate != "" {
		statement += ` AND c.coordinate=?`
		args = append(args, query.Coordinate)
	}
	if query.Tier != "" {
		statement += ` AND c.tier=?`
		args = append(args, query.Tier)
	}
	if query.RequestKind != "" {
		statement += ` AND l.request_kind=?`
		args = append(args, string(query.RequestKind))
	}
	if query.RequestRef != "" {
		statement += ` AND l.request_ref=?`
		args = append(args, query.RequestRef)
	}
	if !query.IncludeArchived {
		statement += ` AND c.archived=0`
	}
	return statement, args
}

func (r *readTx) scanCustomers(ctx context.Context, generationID, repository, statement string, args []any) ([]indexstore.CustomerRecord, error) {
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []indexstore.CustomerRecord{}
	for rows.Next() {
		var id string
		var body []byte
		if err := rows.Scan(&id, &body); err != nil {
			return nil, err
		}
		record, err := decodeCustomer(body, indexstore.CustomerKey{Repository: repository, ID: id}, generationID)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, rows.Err()
}

func (w *writeTx) PutCustomerRevision(ctx context.Context, record indexstore.CustomerRecord) error {
	canonical, err := indexstore.CanonicalCustomerRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO customer_revisions(repository,generation_id,event_id,customer_id,coordinate,previous_event_id,author,created_at,policy,policy_event_id,completeness,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Key.ID, canonical.Coordinate,
		canonical.PreviousEventID, canonical.Author, canonical.CreatedAt, canonical.Policy, canonical.PolicyEventID, canonical.Completeness, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceCustomerProjection(ctx context.Context, record indexstore.CustomerRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalCustomerRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx, `SELECT row_revision FROM customer_projections WHERE repository=? AND generation_id=? AND customer_id=?`, "customer", expected, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.ID)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	archived := 0
	if canonical.Customer.Archived() {
		archived = 1
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO customer_projections(repository,generation_id,customer_id,coordinate,name,tier,archived,event_id,previous_event_id,author,created_at,completeness,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,customer_id) DO UPDATE SET coordinate=excluded.coordinate,name=excluded.name,tier=excluded.tier,archived=excluded.archived,event_id=excluded.event_id,previous_event_id=excluded.previous_event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.ID, canonical.Coordinate, canonical.Customer.Name, canonical.Customer.Tier,
		archived, canonical.EventID, canonical.PreviousEventID, canonical.Author, canonical.CreatedAt, canonical.Completeness, canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	if _, err = w.q.ExecContext(ctx, `DELETE FROM customer_request_links WHERE repository=? AND generation_id=? AND customer_id=?`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.ID); err != nil {
		return 0, err
	}
	for _, link := range canonical.Customer.RequestLinks {
		if _, err = w.q.ExecContext(ctx, `INSERT INTO customer_request_links(repository,generation_id,customer_id,customer_coordinate,request_kind,request_ref) VALUES(?,?,?,?,?,?)`, canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.ID, canonical.Coordinate, string(link.Kind), link.Ref); err != nil {
			return 0, mapSQLError(err)
		}
	}
	return canonical.RowRevision, nil
}

func decodeCustomer(body []byte, key indexstore.CustomerKey, generationID string) (indexstore.CustomerRecord, error) {
	record, err := decodeRecord[indexstore.CustomerRecord](body, "customer projection")
	if err != nil {
		return indexstore.CustomerRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.CustomerRecord{}, fmt.Errorf("%w: customer identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalCustomerRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.CustomerRecord{}, fmt.Errorf("%w: customer projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}
