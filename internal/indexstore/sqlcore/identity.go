package sqlcore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

func (r *readTx) IdentityAuthority(ctx context.Context, repo, gen string) (indexstore.IdentityAuthorityRecord, bool, error) {
	var b []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM identity_authority_projections WHERE repository=? AND generation_id=?`, repo, gen).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.IdentityAuthorityRecord{}, false, nil
	}
	if err != nil {
		return indexstore.IdentityAuthorityRecord{}, false, err
	}
	v, err := decodeIdentityAuthority(b, repo, gen)
	return v, err == nil, err
}
func (r *readTx) IdentityAuthorityRevision(ctx context.Context, repo, gen, event string) (indexstore.IdentityAuthorityRecord, bool, error) {
	var b []byte
	err := r.q.QueryRowContext(ctx, `SELECT record_json FROM identity_authority_revisions WHERE repository=? AND generation_id=? AND event_id=?`, repo, gen, event).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return indexstore.IdentityAuthorityRecord{}, false, nil
	}
	if err != nil {
		return indexstore.IdentityAuthorityRecord{}, false, err
	}
	v, err := decodeIdentityAuthority(b, repo, gen)
	if err == nil && v.EventID != event {
		err = fmt.Errorf("%w: identity authority event mismatch", indexstore.ErrIntegrityViolation)
	}
	return v, err == nil, err
}
func (r *readTx) ListIdentityAuthorityRevisions(ctx context.Context, gen string, q indexstore.IdentityAuthorityQuery) ([]indexstore.IdentityAuthorityRecord, error) {
	s := `SELECT record_json FROM identity_authority_revisions WHERE repository=? AND generation_id=?`
	a := []any{q.Repository, gen}
	if q.EventID != "" {
		s += ` AND event_id=?`
		a = append(a, q.EventID)
	}
	s += ` ORDER BY created_at,event_id`
	rows, err := r.q.QueryContext(ctx, s, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []indexstore.IdentityAuthorityRecord
	for rows.Next() {
		var b []byte
		if err = rows.Scan(&b); err != nil {
			return nil, err
		}
		v, e := decodeIdentityAuthority(b, q.Repository, gen)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (w *writeTx) PutIdentityAuthorityRevision(ctx context.Context, in indexstore.IdentityAuthorityRecord) error {
	v, e := indexstore.CanonicalIdentityAuthorityRecord(in)
	if e != nil {
		return e
	}
	b, e := marshalRecord(v)
	if e != nil {
		return e
	}
	_, e = w.q.ExecContext(ctx, `INSERT INTO identity_authority_revisions(repository,generation_id,event_id,author,created_at,completeness,record_json) VALUES(?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`, v.Repository, v.ProjectionGeneration, v.EventID, v.Author, v.CreatedAt, v.Completeness, b)
	return mapSQLError(e)
}
func (w *writeTx) ReplaceIdentityAuthorityProjection(ctx context.Context, in indexstore.IdentityAuthorityRecord, expected uint64) (uint64, error) {
	v, e := indexstore.CanonicalIdentityAuthorityRecord(in)
	if e != nil {
		return 0, e
	}
	rev, e := w.nextTeamPolicyRevision(ctx, `SELECT row_revision FROM identity_authority_projections WHERE repository=? AND generation_id=?`, `identity authority`, expected, v.Repository, v.ProjectionGeneration)
	if e != nil {
		return 0, e
	}
	v.RowRevision = rev
	b, e := marshalRecord(v)
	if e != nil {
		return 0, e
	}
	_, e = w.q.ExecContext(ctx, `INSERT INTO identity_authority_projections(repository,generation_id,event_id,author,created_at,completeness,row_revision,record_json) VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id) DO UPDATE SET event_id=excluded.event_id,author=excluded.author,created_at=excluded.created_at,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`, v.Repository, v.ProjectionGeneration, v.EventID, v.Author, v.CreatedAt, v.Completeness, rev, b)
	return rev, mapSQLError(e)
}
func decodeIdentityAuthority(b []byte, repo, gen string) (indexstore.IdentityAuthorityRecord, error) {
	v, e := decodeRecord[indexstore.IdentityAuthorityRecord](b, "identity authority")
	if e != nil {
		return v, e
	}
	if v.Repository != repo || v.ProjectionGeneration != gen {
		return v, fmt.Errorf("%w: identity authority row identity mismatch", indexstore.ErrIntegrityViolation)
	}
	c, e := indexstore.CanonicalIdentityAuthorityRecord(v)
	if e != nil || c.ProjectionDigest != v.ProjectionDigest {
		return v, fmt.Errorf("%w: identity authority row is not canonical", indexstore.ErrIntegrityViolation)
	}
	c.RowRevision = v.RowRevision
	return c, nil
}
func (r *readTx) IdentityBinding(ctx context.Context, key indexstore.IdentityBindingKey, gen string) (indexstore.IdentityBindingRecord, bool, error) {
	var b []byte
	e := r.q.QueryRowContext(ctx, `SELECT record_json FROM identity_binding_projections WHERE repository=? AND generation_id=? AND subject_hash=?`, key.Repository, gen, key.SubjectHash).Scan(&b)
	if errors.Is(e, sql.ErrNoRows) {
		return indexstore.IdentityBindingRecord{}, false, nil
	}
	if e != nil {
		return indexstore.IdentityBindingRecord{}, false, e
	}
	v, e := decodeIdentityBinding(b, key.Repository, key.SubjectHash, gen)
	return v, e == nil, e
}
func (r *readTx) IdentityBindingRevision(ctx context.Context, repo, gen, event string) (indexstore.IdentityBindingRecord, bool, error) {
	var b []byte
	e := r.q.QueryRowContext(ctx, `SELECT record_json FROM identity_binding_revisions WHERE repository=? AND generation_id=? AND event_id=?`, repo, gen, event).Scan(&b)
	if errors.Is(e, sql.ErrNoRows) {
		return indexstore.IdentityBindingRecord{}, false, nil
	}
	if e != nil {
		return indexstore.IdentityBindingRecord{}, false, e
	}
	var v indexstore.IdentityBindingRecord
	v, e = decodeRecord[indexstore.IdentityBindingRecord](b, "identity binding")
	if e == nil {
		v, e = decodeIdentityBinding(b, repo, v.SubjectHash, gen)
	}
	return v, e == nil, e
}
func (r *readTx) ListIdentityBindings(ctx context.Context, gen string, q indexstore.IdentityBindingQuery) ([]indexstore.IdentityBindingRecord, error) {
	return r.listIdentity(ctx, `identity_binding_projections`, gen, q)
}
func (r *readTx) ListIdentityBindingRevisions(ctx context.Context, gen string, q indexstore.IdentityBindingQuery) ([]indexstore.IdentityBindingRecord, error) {
	return r.listIdentity(ctx, `identity_binding_revisions`, gen, q)
}
func (r *readTx) listIdentity(ctx context.Context, table, gen string, q indexstore.IdentityBindingQuery) ([]indexstore.IdentityBindingRecord, error) {
	s := `SELECT record_json FROM ` + table + ` WHERE repository=? AND generation_id=?`
	a := []any{q.Repository, gen}
	if q.SubjectHash != "" {
		s += ` AND subject_hash=?`
		a = append(a, q.SubjectHash)
	}
	if q.EventID != "" {
		s += ` AND event_id=?`
		a = append(a, q.EventID)
	}
	if q.PubKey != "" {
		s += ` AND pubkey=?`
		a = append(a, q.PubKey)
	}
	if q.Issuer != "" {
		s += ` AND issuer=?`
		a = append(a, q.Issuer)
	}
	if q.ActiveOnly {
		s += ` AND action<>?`
		a = append(a, string("unbind"))
	}
	s += ` ORDER BY created_at,event_id`
	if q.Limit > 0 {
		s += fmt.Sprintf(` LIMIT %d`, q.Limit)
	}
	rows, e := r.q.QueryContext(ctx, s, a...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []indexstore.IdentityBindingRecord
	for rows.Next() {
		var b []byte
		if e = rows.Scan(&b); e != nil {
			return nil, e
		}
		var raw indexstore.IdentityBindingRecord
		raw, e = decodeRecord[indexstore.IdentityBindingRecord](b, "identity binding")
		if e != nil {
			return nil, e
		}
		v, e := decodeIdentityBinding(b, q.Repository, raw.SubjectHash, gen)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (w *writeTx) PutIdentityBindingRevision(ctx context.Context, in indexstore.IdentityBindingRecord) error {
	v, e := indexstore.CanonicalIdentityBindingRecord(in)
	if e != nil {
		return e
	}
	b, e := marshalRecord(v)
	if e != nil {
		return e
	}
	_, e = w.q.ExecContext(ctx, `INSERT INTO identity_binding_revisions(repository,generation_id,subject_hash,event_id,author,created_at,pubkey,issuer,action,completeness,record_json) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,subject_hash,event_id) DO UPDATE SET completeness=excluded.completeness,record_json=excluded.record_json`, v.Repository, v.ProjectionGeneration, v.SubjectHash, v.EventID, v.Author, v.CreatedAt, v.Binding.PubKey, v.Binding.Issuer, v.Binding.Action, v.Completeness, b)
	return mapSQLError(e)
}
func (w *writeTx) ReplaceIdentityBindingProjection(ctx context.Context, in indexstore.IdentityBindingRecord, expected uint64) (uint64, error) {
	v, e := indexstore.CanonicalIdentityBindingRecord(in)
	if e != nil {
		return 0, e
	}
	rev, e := w.nextTeamPolicyRevision(ctx, `SELECT row_revision FROM identity_binding_projections WHERE repository=? AND generation_id=? AND subject_hash=?`, `identity binding`, expected, v.Repository, v.ProjectionGeneration, v.SubjectHash)
	if e != nil {
		return 0, e
	}
	v.RowRevision = rev
	b, e := marshalRecord(v)
	if e != nil {
		return 0, e
	}
	_, e = w.q.ExecContext(ctx, `INSERT INTO identity_binding_projections(repository,generation_id,subject_hash,event_id,author,created_at,pubkey,issuer,action,completeness,row_revision,record_json) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(repository,generation_id,subject_hash) DO UPDATE SET event_id=excluded.event_id,author=excluded.author,created_at=excluded.created_at,pubkey=excluded.pubkey,issuer=excluded.issuer,action=excluded.action,completeness=excluded.completeness,row_revision=excluded.row_revision,record_json=excluded.record_json`, v.Repository, v.ProjectionGeneration, v.SubjectHash, v.EventID, v.Author, v.CreatedAt, v.Binding.PubKey, v.Binding.Issuer, v.Binding.Action, v.Completeness, rev, b)
	return rev, mapSQLError(e)
}
func decodeIdentityBinding(b []byte, repo, hash, gen string) (indexstore.IdentityBindingRecord, error) {
	v, e := decodeRecord[indexstore.IdentityBindingRecord](b, "identity binding")
	if e != nil {
		return v, e
	}
	if v.Repository != repo || v.SubjectHash != hash || v.ProjectionGeneration != gen {
		return v, fmt.Errorf("%w: identity binding row identity mismatch", indexstore.ErrIntegrityViolation)
	}
	c, e := indexstore.CanonicalIdentityBindingRecord(v)
	if e != nil || c.ProjectionDigest != v.ProjectionDigest {
		return v, fmt.Errorf("%w: identity binding row is not canonical", indexstore.ErrIntegrityViolation)
	}
	c.RowRevision = v.RowRevision
	return c, nil
}
