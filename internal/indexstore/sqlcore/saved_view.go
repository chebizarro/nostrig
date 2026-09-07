package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) SavedView(ctx context.Context, key indexstore.SavedViewKey, generationID string) (indexstore.SavedViewRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM saved_view_projections WHERE repository=? AND generation_id=? AND scope_token=? AND entity_id=?`,
		key.Repository, generationID, key.ScopeToken, key.EntityID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.SavedViewRecord{}, false, nil
	}
	if err != nil {
		return indexstore.SavedViewRecord{}, false, err
	}
	record, err := decodeSavedView(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) SavedViewRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.SavedViewRecord, bool, error) {
	var scopeToken, entityID string
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT scope_token,entity_id,record_json FROM saved_view_revisions WHERE repository=? AND generation_id=? AND event_id=?`,
		repository, generationID, eventID).Scan(&scopeToken, &entityID, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.SavedViewRecord{}, false, nil
	}
	if err != nil {
		return indexstore.SavedViewRecord{}, false, err
	}
	key := indexstore.SavedViewKey{Repository: repository, ScopeToken: scopeToken, EntityID: entityID}
	record, err := decodeSavedView(body, key, generationID)
	if err != nil {
		return indexstore.SavedViewRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.SavedViewRecord{}, false, fmt.Errorf("%w: saved view revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListSavedViews(ctx context.Context, generationID string, query indexstore.SavedViewQuery) ([]indexstore.SavedViewRecord, error) {
	statement, args := savedViewSelector(`SELECT scope_token,entity_id,record_json FROM saved_view_projections`, generationID, query, true)
	// One stable listing order everywhere: the anchor a relay query names, then
	// the scope that separates personal from repository views sharing it, then
	// the view id.
	statement += ` ORDER BY scope_token, scope, view_id, coordinate`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanSavedViews(ctx, generationID, query.Repository, statement, args)
}

func (r *readTx) ListSavedViewRevisions(ctx context.Context, generationID string, query indexstore.SavedViewQuery) ([]indexstore.SavedViewRecord, error) {
	statement, args := savedViewSelector(`SELECT scope_token,entity_id,record_json FROM saved_view_revisions`, generationID, query, false)
	// Ordering by (created_at, event_id) is the same total order replaceable
	// resolution uses, so a fold over these rows is arrival-order independent.
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanSavedViews(ctx, generationID, query.Repository, statement, args)
}

// savedViewSelector builds the shared WHERE clause. Tombstones are excluded by
// default because a listing is about views a reader can run, and admitted
// explicitly because a caller holding a stale coordinate has to be able to learn
// that the identity is spent.
//
// The deleted filter is deliberately not applied to a revision listing: a fold
// must see every retained revision of an identity, including the terminal one,
// or it would decide a tombstone's own lineage is missing.
func savedViewSelector(prefix, generationID string, query indexstore.SavedViewQuery, projection bool) (string, []any) {
	statement := prefix + ` WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.ScopeToken != "" {
		statement += ` AND scope_token=?`
		args = append(args, query.ScopeToken)
	}
	if query.Scope != "" {
		statement += ` AND scope=?`
		args = append(args, string(query.Scope))
	}
	if query.Owner != "" {
		statement += ` AND owner=?`
		args = append(args, query.Owner)
	}
	if query.Team != "" {
		statement += ` AND team=?`
		args = append(args, query.Team)
	}
	if query.Coordinate != "" {
		statement += ` AND coordinate=?`
		args = append(args, query.Coordinate)
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	if projection && !query.IncludeDeleted {
		statement += ` AND deleted=0`
	}
	return statement, args
}

func (r *readTx) scanSavedViews(ctx context.Context, generationID, repository, statement string, args []any) ([]indexstore.SavedViewRecord, error) {
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.SavedViewRecord{}
	for rows.Next() {
		var scopeToken, entityID string
		var body []byte
		if err := rows.Scan(&scopeToken, &entityID, &body); err != nil {
			return nil, err
		}
		key := indexstore.SavedViewKey{Repository: repository, ScopeToken: scopeToken, EntityID: entityID}
		record, err := decodeSavedView(body, key, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (w *writeTx) PutSavedViewRevision(ctx context.Context, record indexstore.SavedViewRecord) error {
	canonical, err := indexstore.CanonicalSavedViewRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO saved_view_revisions(repository,generation_id,event_id,scope_token,entity_id,coordinate,scope,view_id,owner,team,visibility,action,deleted,previous_event_id,author,created_at,policy,policy_event_id,completeness,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Key.ScopeToken,
		canonical.Key.EntityID, canonical.Coordinate, string(canonical.View.Scope), canonical.View.ID,
		canonical.View.Owner, canonical.View.Team, string(canonical.View.Visibility), string(canonical.View.Action),
		boolToInt(canonical.Deleted()), canonical.PreviousEventID, canonical.Author, canonical.CreatedAt,
		canonical.Policy, canonical.PolicyEventID, canonical.Completeness, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceSavedViewProjection(ctx context.Context, record indexstore.SavedViewRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalSavedViewRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM saved_view_projections WHERE repository=? AND generation_id=? AND scope_token=? AND entity_id=?`,
		"saved view", expected, canonical.Key.Repository, canonical.ProjectionGeneration,
		canonical.Key.ScopeToken, canonical.Key.EntityID)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO saved_view_projections(repository,generation_id,scope_token,entity_id,coordinate,scope,view_id,owner,team,visibility,action,deleted,name,time_zone,event_id,previous_event_id,author,created_at,completeness,reason,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,scope_token,entity_id) DO UPDATE SET coordinate=excluded.coordinate,scope=excluded.scope,view_id=excluded.view_id,owner=excluded.owner,team=excluded.team,visibility=excluded.visibility,action=excluded.action,deleted=excluded.deleted,name=excluded.name,time_zone=excluded.time_zone,event_id=excluded.event_id,previous_event_id=excluded.previous_event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,reason=excluded.reason,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.ScopeToken, canonical.Key.EntityID,
		canonical.Coordinate, string(canonical.View.Scope), canonical.View.ID, canonical.View.Owner,
		canonical.View.Team, string(canonical.View.Visibility), string(canonical.View.Action),
		boolToInt(canonical.Deleted()), canonical.View.Name, canonical.View.TimeZone, canonical.EventID,
		canonical.PreviousEventID, canonical.Author, canonical.CreatedAt, canonical.Completeness,
		string(canonical.Reason), canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func decodeSavedView(body []byte, key indexstore.SavedViewKey, generationID string) (indexstore.SavedViewRecord, error) {
	record, err := decodeRecord[indexstore.SavedViewRecord](body, "saved view projection")
	if err != nil {
		return indexstore.SavedViewRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.SavedViewRecord{}, fmt.Errorf("%w: saved view identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalSavedViewRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.SavedViewRecord{}, fmt.Errorf("%w: saved view projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}

func (r *readTx) ViewUserIntent(ctx context.Context, key indexstore.ViewUserIntentKey, generationID string) (indexstore.ViewUserIntentRecord, bool, error) {
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM view_user_intent_projections WHERE repository=? AND generation_id=? AND owner=? AND intent_id=?`,
		key.Repository, generationID, key.Owner, key.IntentID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.ViewUserIntentRecord{}, false, nil
	}
	if err != nil {
		return indexstore.ViewUserIntentRecord{}, false, err
	}
	record, err := decodeViewUserIntent(body, key, generationID)
	return record, err == nil, err
}

func (r *readTx) ViewUserIntentRevision(ctx context.Context, repository, generationID, eventID string) (indexstore.ViewUserIntentRecord, bool, error) {
	var owner, intentID string
	var body []byte
	err := r.q.QueryRowContext(ctx, `SELECT owner,intent_id,record_json FROM view_user_intent_revisions WHERE repository=? AND generation_id=? AND event_id=?`,
		repository, generationID, eventID).Scan(&owner, &intentID, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.ViewUserIntentRecord{}, false, nil
	}
	if err != nil {
		return indexstore.ViewUserIntentRecord{}, false, err
	}
	key := indexstore.ViewUserIntentKey{Repository: repository, Owner: owner, IntentID: intentID}
	record, err := decodeViewUserIntent(body, key, generationID)
	if err != nil {
		return indexstore.ViewUserIntentRecord{}, false, err
	}
	if record.EventID != eventID {
		return indexstore.ViewUserIntentRecord{}, false, fmt.Errorf("%w: view intent revision identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	return record, true, nil
}

func (r *readTx) ListViewUserIntents(ctx context.Context, generationID string, query indexstore.ViewUserIntentQuery) ([]indexstore.ViewUserIntentRecord, error) {
	statement, args := viewUserIntentSelector(`SELECT owner,intent_id,record_json FROM view_user_intent_projections`, generationID, query, true)
	statement += ` ORDER BY owner, intent_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanViewUserIntents(ctx, generationID, query.Repository, statement, args)
}

func (r *readTx) ListViewUserIntentRevisions(ctx context.Context, generationID string, query indexstore.ViewUserIntentQuery) ([]indexstore.ViewUserIntentRecord, error) {
	statement, args := viewUserIntentSelector(`SELECT owner,intent_id,record_json FROM view_user_intent_revisions`, generationID, query, false)
	statement += ` ORDER BY created_at, event_id`
	if query.Limit > 0 {
		statement += fmt.Sprintf(` LIMIT %d`, query.Limit)
	}
	return r.scanViewUserIntents(ctx, generationID, query.Repository, statement, args)
}

func viewUserIntentSelector(prefix, generationID string, query indexstore.ViewUserIntentQuery, projection bool) (string, []any) {
	statement := prefix + ` WHERE repository=? AND generation_id=?`
	args := []any{query.Repository, generationID}
	if query.Owner != "" {
		statement += ` AND owner=?`
		args = append(args, query.Owner)
	}
	if query.IntentID != "" {
		statement += ` AND intent_id=?`
		args = append(args, query.IntentID)
	}
	if query.ViewCoordinate != "" {
		statement += ` AND view_coordinate=?`
		args = append(args, query.ViewCoordinate)
	}
	if query.EventID != "" {
		statement += ` AND event_id=?`
		args = append(args, query.EventID)
	}
	if projection && query.FavoritesOnly {
		statement += ` AND favorite=1`
	}
	if projection && query.SubscribedOnly {
		statement += ` AND subscribed=1`
	}
	return statement, args
}

func (r *readTx) scanViewUserIntents(ctx context.Context, generationID, repository, statement string, args []any) ([]indexstore.ViewUserIntentRecord, error) {
	rows, err := r.q.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	output := []indexstore.ViewUserIntentRecord{}
	for rows.Next() {
		var owner, intentID string
		var body []byte
		if err := rows.Scan(&owner, &intentID, &body); err != nil {
			return nil, err
		}
		key := indexstore.ViewUserIntentKey{Repository: repository, Owner: owner, IntentID: intentID}
		record, err := decodeViewUserIntent(body, key, generationID)
		if err != nil {
			return nil, err
		}
		output = append(output, record)
	}
	return output, rows.Err()
}

func (w *writeTx) PutViewUserIntentRevision(ctx context.Context, record indexstore.ViewUserIntentRecord) error {
	canonical, err := indexstore.CanonicalViewUserIntentRecord(record)
	if err != nil {
		return fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	body, err := marshalRecord(canonical)
	if err != nil {
		return err
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO view_user_intent_revisions(repository,generation_id,event_id,owner,intent_id,view_coordinate,action,favorite,subscribed,view_event_id,previous_event_id,author,created_at,policy,policy_event_id,completeness,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.EventID, canonical.Key.Owner,
		canonical.Key.IntentID, canonical.Intent.ViewCoordinate, string(canonical.Intent.Action),
		boolToInt(canonical.Favorited()), boolToInt(canonical.Subscribed()), viewIntentPin(canonical),
		canonical.PreviousEventID, canonical.Author, canonical.CreatedAt, canonical.Policy,
		canonical.PolicyEventID, canonical.Completeness, body)
	if err != nil {
		return mapSQLError(err)
	}
	return nil
}

func (w *writeTx) ReplaceViewUserIntentProjection(ctx context.Context, record indexstore.ViewUserIntentRecord, expected uint64) (uint64, error) {
	canonical, err := indexstore.CanonicalViewUserIntentRecord(record)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", indexstore.ErrCorruptCanonicalJSON, err)
	}
	revision, err := w.nextTeamPolicyRevision(ctx,
		`SELECT row_revision FROM view_user_intent_projections WHERE repository=? AND generation_id=? AND owner=? AND intent_id=?`,
		"view intent", expected, canonical.Key.Repository, canonical.ProjectionGeneration,
		canonical.Key.Owner, canonical.Key.IntentID)
	if err != nil {
		return 0, err
	}
	canonical.RowRevision = revision
	body, err := marshalRecord(canonical)
	if err != nil {
		return 0, err
	}
	targetType := ""
	if canonical.Intent.Subscription != nil {
		targetType = string(canonical.Intent.Subscription.Target.Type)
	}
	_, err = w.q.ExecContext(ctx, `INSERT INTO view_user_intent_projections(repository,generation_id,owner,intent_id,view_coordinate,action,favorite,subscribed,view_event_id,target_type,event_id,previous_event_id,author,created_at,completeness,reason,row_revision,record_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(repository,generation_id,owner,intent_id) DO UPDATE SET view_coordinate=excluded.view_coordinate,action=excluded.action,favorite=excluded.favorite,subscribed=excluded.subscribed,view_event_id=excluded.view_event_id,target_type=excluded.target_type,event_id=excluded.event_id,previous_event_id=excluded.previous_event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,reason=excluded.reason,row_revision=excluded.row_revision,record_json=excluded.record_json`,
		canonical.Key.Repository, canonical.ProjectionGeneration, canonical.Key.Owner, canonical.Key.IntentID,
		canonical.Intent.ViewCoordinate, string(canonical.Intent.Action), boolToInt(canonical.Favorited()),
		boolToInt(canonical.Subscribed()), viewIntentPin(canonical), targetType, canonical.EventID,
		canonical.PreviousEventID, canonical.Author, canonical.CreatedAt, canonical.Completeness,
		string(canonical.Reason), canonical.RowRevision, body)
	if err != nil {
		return 0, mapSQLError(err)
	}
	return canonical.RowRevision, nil
}

func decodeViewUserIntent(body []byte, key indexstore.ViewUserIntentKey, generationID string) (indexstore.ViewUserIntentRecord, error) {
	record, err := decodeRecord[indexstore.ViewUserIntentRecord](body, "view intent projection")
	if err != nil {
		return indexstore.ViewUserIntentRecord{}, err
	}
	if record.Key != key || record.ProjectionGeneration != generationID {
		return indexstore.ViewUserIntentRecord{}, fmt.Errorf("%w: view intent identity disagrees with row key", indexstore.ErrIntegrityViolation)
	}
	canonical, err := indexstore.CanonicalViewUserIntentRecord(record)
	if err != nil || canonical.ProjectionDigest != record.ProjectionDigest || canonical.CanonicalDataDigest != record.CanonicalDataDigest {
		return indexstore.ViewUserIntentRecord{}, fmt.Errorf("%w: view intent projection is not canonical", indexstore.ErrIntegrityViolation)
	}
	canonical.RowRevision = record.RowRevision
	return canonical, nil
}

func viewIntentPin(record indexstore.ViewUserIntentRecord) string {
	if record.Intent.Subscription == nil {
		return ""
	}
	return record.Intent.Subscription.ViewEventID
}

func boolToInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
