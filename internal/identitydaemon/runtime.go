package identitydaemon

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	_ "modernc.org/sqlite"
)

type AuthoritySnapshot struct {
	Authority protocol.IdentityAuthorityV1
	EventID   string
}
type Artifact struct {
	Operation         string `json:"operation,omitempty"`
	InnerEventJSON    []byte `json:"inner_event_json"`
	GiftWrapEventJSON []byte `json:"gift_wrap_event_json"`
	RequestEventID    string `json:"request_event_id"`
	PublishedEventID  string `json:"published_event_id"`
	Recipient         string `json:"recipient"`
	CorrelationID     string `json:"correlation_id"`
}
type PublishResult struct {
	Acknowledged bool
	AckEventID   string
	OperationID  string
}
type Publisher interface {
	Prepare(context.Context, protocol.IdentityBindingV1) (Artifact, error)
	Publish(context.Context, Artifact) (PublishResult, error)
	Materialized(context.Context, protocol.IdentityBindingV1, string) (bool, error)
}
type ClientFactory func(context.Context, string) (HTTPDoer, error)

type Runtime struct {
	store         *Store
	authority     AuthoritySnapshot
	clients       map[string]ResolvedClient
	publicBaseURL string
	factory       ClientFactory
	publisher     Publisher
	scim          *SCIMService
	saml          *SAMLService
	now           func() time.Time
	mu            sync.Mutex
}

// AttachSCIM mounts the optional provisioning service into this daemon. It is
// configured before Handler is served and does not alter OIDC authorization.
func (r *Runtime) AttachSCIM(service *SCIMService) { r.scim = service }
func (r *Runtime) SCIM() *SCIMService              { return r.scim }

type BeginResult struct {
	AuthorizationURL string `json:"authorization_url"`
	State            string `json:"state"`
}

func NewRuntime(store *Store, authority AuthoritySnapshot, clients map[string]ResolvedClient, publicBaseURL string, factory ClientFactory, publisher Publisher) (*Runtime, error) {
	if store == nil || publisher == nil || factory == nil {
		return nil, errors.New("identity daemon dependencies are incomplete")
	}
	canonical, err := protocol.CanonicalIdentityAuthorityV1(authority.Authority)
	if err != nil || canonical.AuthorityPubKey == "" || !lowerHex(authority.EventID, 64) {
		return nil, errors.New("signed identity-authority snapshot is invalid")
	}
	if publicBaseURL == "" || strings.HasSuffix(publicBaseURL, "/") || requireSameOrigin(publicBaseURL, publicBaseURL) != nil {
		return nil, errors.New("public base URL must be canonical HTTPS without trailing slash")
	}
	allowed := make(map[string]struct{}, len(canonical.OIDCIssuers))
	for _, issuer := range canonical.OIDCIssuers {
		allowed[issuer] = struct{}{}
	}
	resolved := make(map[string]ResolvedClient, len(clients))
	for issuer, client := range clients {
		if _, ok := allowed[issuer]; !ok || client.Issuer != issuer || client.ClientID == "" {
			return nil, errors.New("OIDC client is not permitted by signed identity-authority state")
		}
		resolved[issuer] = client
	}
	return &Runtime{store: store, authority: authority, clients: resolved, publicBaseURL: publicBaseURL, factory: factory, publisher: publisher, now: time.Now}, nil
}

func (r *Runtime) Begin(ctx context.Context, event *gonostr.Event) (BeginResult, error) {
	challenge, err := VerifyChallenge(event, r.now())
	if err != nil {
		return BeginResult{}, err
	}
	if challenge.Repository != r.authority.Authority.Repository {
		return BeginResult{}, errors.New("binding challenge repository mismatch")
	}
	client, ok := r.clients[challenge.Issuer]
	if !ok {
		return BeginResult{}, errors.New("binding challenge issuer is not signed-allowlisted")
	}
	if event.PubKey.Hex() != challenge.PubKey {
		return BeginResult{}, errors.New("binding challenge signer mismatch")
	}
	state := randomToken(32)
	nonce := randomToken(32)
	verifier := randomToken(48)
	raw, _ := json.Marshal(event)
	flow := flowRecord{State: state, ChallengeID: event.ID.Hex(), OIDCNonce: nonce, Verifier: verifier, ChallengeJSON: raw, Issuer: challenge.Issuer, CreatedAt: r.now().Unix()}
	if err = r.store.putFlow(ctx, flow); err != nil {
		return BeginResult{}, err
	}
	httpClient, err := r.factory(ctx, challenge.Issuer)
	if err != nil {
		return BeginResult{}, err
	}
	oidc := OIDCClient{Issuer: client.Issuer, ClientID: client.ClientID, ClientSecret: client.ClientSecret, RedirectURI: r.publicBaseURL + "/callback", HTTP: httpClient, Now: r.now}
	metadata, err := oidc.Discover(ctx)
	if err != nil {
		return BeginResult{}, err
	}
	auth, err := oidc.AuthorizationURL(metadata, state, nonce, verifier)
	return BeginResult{AuthorizationURL: auth, State: state}, err
}

func (r *Runtime) Callback(ctx context.Context, state, code string) (protocol.IdentityBindingV1, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	flow, err := r.store.flow(ctx, state)
	if err != nil {
		return protocol.IdentityBindingV1{}, err
	}
	if flow.Used {
		return protocol.IdentityBindingV1{}, errors.New("OIDC flow was already consumed")
	}
	if time.Unix(flow.CreatedAt, 0).Before(r.now().Add(-10 * time.Minute)) {
		return protocol.IdentityBindingV1{}, errors.New("OIDC flow expired")
	}
	var event gonostr.Event
	if json.Unmarshal(flow.ChallengeJSON, &event) != nil {
		return protocol.IdentityBindingV1{}, errors.New("stored binding challenge is invalid")
	}
	challenge, err := VerifyChallenge(&event, r.now())
	if err != nil {
		return protocol.IdentityBindingV1{}, err
	}
	client, ok := r.clients[challenge.Issuer]
	if !ok {
		return protocol.IdentityBindingV1{}, errors.New("OIDC issuer is not signed-allowlisted")
	}
	httpClient, err := r.factory(ctx, challenge.Issuer)
	if err != nil {
		return protocol.IdentityBindingV1{}, err
	}
	oidc := OIDCClient{Issuer: client.Issuer, ClientID: client.ClientID, ClientSecret: client.ClientSecret, RedirectURI: r.publicBaseURL + "/callback", HTTP: httpClient, Now: r.now}
	metadata, err := oidc.Discover(ctx)
	if err != nil {
		return protocol.IdentityBindingV1{}, err
	}
	claims, err := oidc.Exchange(ctx, metadata, code, flow.Verifier, flow.OIDCNonce)
	if err != nil {
		return protocol.IdentityBindingV1{}, err
	}
	subjectHash, err := protocol.IdentitySubjectHash(r.authority.Authority.Salt, claims.Issuer, claims.Subject)
	if err != nil || subjectHash != challenge.SubjectHash {
		return protocol.IdentityBindingV1{}, errors.New("OIDC identity does not match signed binding challenge")
	}
	coordinate, err := protocol.IdentityAuthorityCoordinate(challenge.Repository)
	if err != nil {
		return protocol.IdentityBindingV1{}, err
	}
	binding := protocol.IdentityBindingV1{Schema: protocol.SchemaIdentityBindingV1, Repository: challenge.Repository, Policy: r.authority.Authority.Policy, PolicyEventID: r.authority.Authority.PolicyEventID, IdentityAuthority: coordinate, IdentityAuthorityEventID: r.authority.EventID, Issuer: challenge.Issuer, SubjectHash: challenge.SubjectHash, PubKey: challenge.PubKey, Action: protocol.IdentityBindingBind}
	if err = protocol.ValidateIdentityBinding(binding); err != nil {
		return binding, err
	}
	artifact, err := r.publisher.Prepare(ctx, binding)
	if err != nil {
		return binding, errors.New("prepare signed identity binding failed")
	}
	if err = r.store.recordSigned(ctx, state, binding, artifact); err != nil {
		return binding, err
	}
	return binding, r.submitStored(ctx, state, binding, artifact)
}

func (r *Runtime) submitStored(ctx context.Context, state string, binding protocol.IdentityBindingV1, artifact Artifact) error {
	result, err := r.publisher.Publish(ctx, artifact)
	if e := r.store.recordPublished(ctx, state, result); e != nil {
		return e
	}
	if err != nil {
		return errors.New("publish signed identity binding failed")
	}
	materialized, e := r.publisher.Materialized(ctx, binding, result.OperationID)
	if e != nil {
		return errors.New("check identity binding materialization failed")
	}
	if materialized {
		return r.store.recordMaterialized(ctx, state)
	}
	return nil
}

// Resume republishes the exact persisted bytes. An ACK is transport metadata;
// only observation of the binding projection marks the journal materialized.
func (r *Runtime) Resume(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	rows, err := r.store.pending(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if err = r.submitStored(ctx, row.State, row.Binding, row.Artifact); err != nil {
			return err
		}
	}
	return nil
}
func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

type flowRecord struct {
	State, ChallengeID, OIDCNonce, Verifier, Issuer string
	ChallengeJSON                                   []byte
	CreatedAt                                       int64
	Used                                            bool
}
type pendingRecord struct {
	State    string
	Binding  protocol.IdentityBindingV1
	Artifact Artifact
}
type Store struct{ db *sql.DB }

func OpenStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	schema := `CREATE TABLE IF NOT EXISTS oidc_flows(state TEXT PRIMARY KEY,challenge_id TEXT NOT NULL UNIQUE,oidc_nonce TEXT NOT NULL,verifier TEXT NOT NULL,challenge_json BLOB NOT NULL,issuer TEXT NOT NULL,created_at INTEGER NOT NULL,used INTEGER NOT NULL DEFAULT 0);CREATE TABLE IF NOT EXISTS binding_journal(state TEXT PRIMARY KEY,binding_json BLOB NOT NULL,artifact_json BLOB NOT NULL,status TEXT NOT NULL CHECK(status IN ('signed','published','materialized')),ack_event_id TEXT NOT NULL DEFAULT '',operation_id TEXT NOT NULL DEFAULT '');`
	if _, err = db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	store := &Store{db: db}
	if err = store.initSCIM(); err != nil {
		db.Close()
		return nil, err
	}
	if err = store.initSAML(); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}
func (s *Store) Close() error { return s.db.Close() }
func (s *Store) putFlow(ctx context.Context, v flowRecord) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO oidc_flows(state,challenge_id,oidc_nonce,verifier,challenge_json,issuer,created_at) VALUES(?,?,?,?,?,?,?)", v.State, v.ChallengeID, v.OIDCNonce, v.Verifier, v.ChallengeJSON, v.Issuer, v.CreatedAt)
	return err
}
func (s *Store) flow(ctx context.Context, state string) (flowRecord, error) {
	var v flowRecord
	var used int
	err := s.db.QueryRowContext(ctx, "SELECT state,challenge_id,oidc_nonce,verifier,challenge_json,issuer,created_at,used FROM oidc_flows WHERE state=?", state).Scan(&v.State, &v.ChallengeID, &v.OIDCNonce, &v.Verifier, &v.ChallengeJSON, &v.Issuer, &v.CreatedAt, &used)
	v.Used = used != 0
	if errors.Is(err, sql.ErrNoRows) {
		return v, errors.New("OIDC state is unknown")
	}
	return v, err
}
func (s *Store) recordSigned(ctx context.Context, state string, b protocol.IdentityBindingV1, a Artifact) error {
	bj, _ := json.Marshal(b)
	aj, _ := json.Marshal(a)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "UPDATE oidc_flows SET used=1 WHERE state=? AND used=0", state)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return errors.New("OIDC flow was already consumed")
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO binding_journal(state,binding_json,artifact_json,status) VALUES(?,?,?,'signed')", state, bj, aj)
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) recordPublished(ctx context.Context, state string, r PublishResult) error {
	_, err := s.db.ExecContext(ctx, "UPDATE binding_journal SET status='published',ack_event_id=?,operation_id=? WHERE state=? AND status!='materialized'", r.AckEventID, r.OperationID, state)
	return err
}
func (s *Store) recordMaterialized(ctx context.Context, state string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE binding_journal SET status='materialized' WHERE state=?", state)
	return err
}
func (s *Store) pending(ctx context.Context) ([]pendingRecord, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT state,binding_json,artifact_json FROM binding_journal WHERE status!='materialized' ORDER BY state")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pendingRecord
	for rows.Next() {
		var v pendingRecord
		var b, a []byte
		if err = rows.Scan(&v.State, &b, &a); err != nil {
			return nil, err
		}
		if json.Unmarshal(b, &v.Binding) != nil || json.Unmarshal(a, &v.Artifact) != nil {
			return nil, fmt.Errorf("identity journal integrity failure")
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
