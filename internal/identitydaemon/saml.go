package identitydaemon

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/identitydaemon/saml"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// SAMLService is the service-provider half of the SAML bridge.
//
// It is attached to a runtime the way SCIM is: additively, before the handler
// is served, and without changing anything the OIDC path does. A daemon with
// no SAML configuration behaves exactly as it did before this existed.
type SAMLService struct {
	// EntityID is this coordinator's SP entity ID, the only accepted audience.
	EntityID string
	// ACSURL is the assertion consumer service URL, the only accepted
	// SubjectConfirmationData Recipient.
	ACSURL string
	// Issuers is the signed allowlist subset this daemon serves.
	Issuers []protocol.IdentitySAMLIssuerV1
	// MaxAssertionLifetime bounds NotOnOrAfter minus NotBefore. Zero means the
	// verification package's own default, which is the only value that may be
	// implicit: every other value here is an operator decision.
	MaxAssertionLifetime time.Duration
}

// MaxSAMLAssertionLifetime is the widest condition window this daemon will
// serve, whatever an operator configures.
//
// The verification package defaults to an hour and the flow it feeds expires
// in ten minutes, so this ceiling is not a working limit -- it exists because
// a configuration knob that accepts "8760h" turns one captured assertion into
// a standing credential for a year, and a daemon that would serve that is a
// daemon whose clock discipline is advisory. Narrowing is always allowed;
// widening past a day is refused at configuration time rather than admitted
// and regretted at verification time.
const MaxSAMLAssertionLifetime = 24 * time.Hour

// SAMLServiceConfig is the local, non-authoritative half of SAML setup.
//
// Like the OIDC client configuration beside it, local configuration may name
// this service provider and may narrow which signed-allowlisted issuers this
// daemon serves. It can never add an issuer and never supplies a trust anchor.
type SAMLServiceConfig struct {
	EntityID string   `json:"entity_id" yaml:"entity_id"`
	ACSURL   string   `json:"acs_url" yaml:"acs_url"`
	Issuers  []string `json:"issuers,omitempty" yaml:"issuers,omitempty"`
	// MaxAssertionLifetime narrows the accepted condition window. Zero takes
	// the verification package's default; negative and anything wider than
	// MaxSAMLAssertionLifetime are refused.
	MaxAssertionLifetime time.Duration `json:"max_assertion_lifetime,omitempty" yaml:"max_assertion_lifetime,omitempty"`
}

// ResolveSAMLService intersects local service-provider coordinates with the
// issuer allowlist carried by owner-signed identity-authority state.
func ResolveSAMLService(config SAMLServiceConfig, authority protocol.IdentityAuthorityV1) (*SAMLService, error) {
	if requireSameOrigin(config.EntityID, config.EntityID) != nil {
		return nil, errors.New("SAML entity_id must be a canonical HTTPS origin URL")
	}
	if requireSameOrigin(config.ACSURL, config.ACSURL) != nil {
		return nil, errors.New("SAML acs_url must be a canonical HTTPS URL")
	}
	// An empty signed allowlist is refused rather than read as "no restriction".
	// This is the one place where the difference between fail-closed and
	// fail-open is a single missing branch: trust anchors live only in this
	// document, so a daemon that started with zero allowlisted issuers would
	// have no anchors to pin against and nothing left to refuse with.
	if len(authority.SAMLIssuers) == 0 {
		return nil, errors.New("signed identity-authority state allowlists no SAML issuers")
	}
	if config.MaxAssertionLifetime < 0 {
		return nil, errors.New("SAML max_assertion_lifetime must not be negative")
	}
	if config.MaxAssertionLifetime > MaxSAMLAssertionLifetime {
		return nil, errors.New("SAML max_assertion_lifetime must not exceed 24h")
	}
	selected := make([]protocol.IdentitySAMLIssuerV1, 0, len(authority.SAMLIssuers))
	if len(config.Issuers) == 0 {
		selected = append(selected, authority.SAMLIssuers...)
	} else {
		for _, wanted := range config.Issuers {
			entry, allowed := protocol.IdentitySAMLIssuer(authority, wanted)
			if !allowed {
				return nil, errors.New("SAML issuer is not allowed by signed identity-authority state")
			}
			for _, existing := range selected {
				if existing.EntityID == entry.EntityID {
					return nil, errors.New("SAML issuer is repeated")
				}
			}
			selected = append(selected, entry)
		}
	}
	return &SAMLService{EntityID: config.EntityID, ACSURL: config.ACSURL, Issuers: selected, MaxAssertionLifetime: config.MaxAssertionLifetime}, nil
}

// AttachSAML mounts the SAML service provider into this daemon.
func (r *Runtime) AttachSAML(service *SAMLService) error {
	if service == nil {
		return errors.New("SAML service is required")
	}
	if len(service.Issuers) == 0 {
		return errors.New("SAML service has no signed-allowlisted issuers")
	}
	// Re-checked here rather than trusted from ResolveSAMLService, because a
	// caller may construct a SAMLService literal and this is the only door into
	// the runtime.
	if service.MaxAssertionLifetime < 0 || service.MaxAssertionLifetime > MaxSAMLAssertionLifetime {
		return errors.New("SAML max assertion lifetime is out of range")
	}
	r.saml = service
	return nil
}

// SAML reports the attached service provider, if any.
func (r *Runtime) SAML() *SAMLService { return r.saml }

func (r *Runtime) samlIssuer(entityID string) (protocol.IdentitySAMLIssuerV1, bool) {
	if r.saml == nil {
		return protocol.IdentitySAMLIssuerV1{}, false
	}
	for _, entry := range r.saml.Issuers {
		if entry.EntityID == entityID {
			return entry, true
		}
	}
	return protocol.IdentitySAMLIssuerV1{}, false
}

// BeginSAML starts a SAML flow from the same signed binding challenge the OIDC
// path starts from. The two entry points differ only in where the browser is
// sent; every property the challenge commits to is identical.
func (r *Runtime) BeginSAML(ctx context.Context, event *gonostr.Event) (SAMLRedirect, error) {
	if r.saml == nil {
		return SAMLRedirect{}, errors.New("SAML is not configured on this daemon")
	}
	challenge, err := VerifyChallenge(event, r.now())
	if err != nil {
		return SAMLRedirect{}, err
	}
	if challenge.Repository != r.authority.Authority.Repository {
		return SAMLRedirect{}, errors.New("binding challenge repository mismatch")
	}
	issuer, allowed := r.samlIssuer(challenge.Issuer)
	if !allowed {
		return SAMLRedirect{}, errors.New("binding challenge issuer is not signed-allowlisted for SAML")
	}
	if event.PubKey.Hex() != challenge.PubKey {
		return SAMLRedirect{}, errors.New("binding challenge signer mismatch")
	}
	state := randomToken(32)
	requestID, err := DeriveSAMLRequestID(state)
	if err != nil {
		return SAMLRedirect{}, err
	}
	raw, _ := json.Marshal(event)
	flow := samlFlowRecord{State: state, ChallengeID: event.ID.Hex(), RequestID: requestID, ChallengeJSON: raw, Issuer: challenge.Issuer, CreatedAt: r.now().Unix()}
	if err = r.store.putSAMLFlow(ctx, flow); err != nil {
		return SAMLRedirect{}, err
	}
	return BuildSAMLRedirect(issuer, r.saml.EntityID, r.saml.ACSURL, state, r.now())
}

// CallbackSAML consumes an assertion at the assertion consumer service.
//
// From the point a SAML assertion is verified, this function is the OIDC
// callback: same subject hash discipline, same challenge comparison, same
// binding, same exact-artifact journal, same publication. The verification
// above it is the only thing that differs between the two protocols.
func (r *Runtime) CallbackSAML(ctx context.Context, state string, assertion []byte) (protocol.IdentityBindingV1, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.saml == nil {
		return protocol.IdentityBindingV1{}, errors.New("SAML is not configured on this daemon")
	}
	flow, err := r.store.samlFlow(ctx, state)
	if err != nil {
		return protocol.IdentityBindingV1{}, err
	}
	if flow.Used {
		return protocol.IdentityBindingV1{}, errors.New("SAML flow was already consumed")
	}
	if time.Unix(flow.CreatedAt, 0).Before(r.now().Add(-10 * time.Minute)) {
		return protocol.IdentityBindingV1{}, errors.New("SAML flow expired")
	}
	var event gonostr.Event
	if json.Unmarshal(flow.ChallengeJSON, &event) != nil {
		return protocol.IdentityBindingV1{}, errors.New("stored binding challenge is invalid")
	}
	challenge, err := VerifyChallenge(&event, r.now())
	if err != nil {
		return protocol.IdentityBindingV1{}, err
	}
	issuer, allowed := r.samlIssuer(challenge.Issuer)
	if !allowed {
		return protocol.IdentityBindingV1{}, errors.New("SAML issuer is not signed-allowlisted")
	}
	// The request ID is re-derived from the state rather than read back from
	// the row, so that the value compared against InResponseTo cannot drift
	// from the value the flow is keyed by.
	requestID, err := DeriveSAMLRequestID(state)
	if err != nil {
		return protocol.IdentityBindingV1{}, err
	}
	if requestID != flow.RequestID {
		return protocol.IdentityBindingV1{}, errors.New("stored SAML request ID does not match the flow state")
	}
	verifier := saml.Config{
		EntityID:             r.saml.EntityID,
		ACSURL:               r.saml.ACSURL,
		Issuers:              []protocol.IdentitySAMLIssuerV1{issuer},
		Now:                  r.now,
		MaxAssertionLifetime: r.saml.MaxAssertionLifetime,
		Replay:               &storeReplayGuard{ctx: ctx, store: r.store, now: r.now},
	}
	verified, err := verifier.Verify(assertion, saml.Request{ExpectedInResponseTo: requestID})
	if err != nil {
		return protocol.IdentityBindingV1{}, err
	}
	// The identical helper the OIDC path uses, over the identical salt.
	subjectHash, err := protocol.IdentitySubjectHash(r.authority.Authority.Salt, verified.Issuer, verified.Subject)
	if err != nil || subjectHash != challenge.SubjectHash {
		return protocol.IdentityBindingV1{}, errors.New("SAML identity does not match signed binding challenge")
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
	if err = r.store.recordSAMLSigned(ctx, state, binding, artifact); err != nil {
		return binding, err
	}
	return binding, r.submitStored(ctx, state, binding, artifact)
}

type samlFlowRecord struct {
	State, ChallengeID, RequestID, Issuer string
	ChallengeJSON                         []byte
	CreatedAt                             int64
	Used                                  bool
}

// initSAML creates the SAML tables.
//
// It is a separate statement from the OIDC schema, rather than an edit to it,
// so that the bytes an existing journal was created with are unchanged.
func (s *Store) initSAML() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS saml_flows(state TEXT PRIMARY KEY,challenge_id TEXT NOT NULL UNIQUE,request_id TEXT NOT NULL UNIQUE,challenge_json BLOB NOT NULL,issuer TEXT NOT NULL,created_at INTEGER NOT NULL,used INTEGER NOT NULL DEFAULT 0);CREATE TABLE IF NOT EXISTS saml_assertions(issuer TEXT NOT NULL,assertion_id TEXT NOT NULL,expires_at INTEGER NOT NULL,PRIMARY KEY(issuer,assertion_id));`)
	return err
}

func (s *Store) putSAMLFlow(ctx context.Context, v samlFlowRecord) error {
	_, err := s.db.ExecContext(ctx, "INSERT INTO saml_flows(state,challenge_id,request_id,challenge_json,issuer,created_at) VALUES(?,?,?,?,?,?)", v.State, v.ChallengeID, v.RequestID, v.ChallengeJSON, v.Issuer, v.CreatedAt)
	return err
}

func (s *Store) samlFlow(ctx context.Context, state string) (samlFlowRecord, error) {
	var v samlFlowRecord
	var used int
	err := s.db.QueryRowContext(ctx, "SELECT state,challenge_id,request_id,challenge_json,issuer,created_at,used FROM saml_flows WHERE state=?", state).Scan(&v.State, &v.ChallengeID, &v.RequestID, &v.ChallengeJSON, &v.Issuer, &v.CreatedAt, &used)
	v.Used = used != 0
	if errors.Is(err, sql.ErrNoRows) {
		return v, errors.New("SAML state is unknown")
	}
	return v, err
}

// recordSAMLSigned burns the flow and journals the exact prepared bytes in one
// transaction, mirroring recordSigned.
func (s *Store) recordSAMLSigned(ctx context.Context, state string, b protocol.IdentityBindingV1, a Artifact) error {
	bj, _ := json.Marshal(b)
	aj, _ := json.Marshal(a)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, "UPDATE saml_flows SET used=1 WHERE state=? AND used=0", state)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n != 1 {
		return errors.New("SAML flow was already consumed")
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO binding_journal(state,binding_json,artifact_json,status) VALUES(?,?,?,'signed')", state, bj, aj); err != nil {
		return err
	}
	return tx.Commit()
}

// storeReplayGuard is the durable assertion-replay guard.
//
// It records and reports in one transaction. A guard that read and then wrote
// would admit both halves of a concurrent pair, which is the one case replay
// protection exists for.
type storeReplayGuard struct {
	ctx   context.Context
	store *Store
	now   func() time.Time
}

func (g *storeReplayGuard) Observe(issuer, assertionID string, expiry time.Time) (bool, error) {
	tx, err := g.store.db.BeginTx(g.ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Expired records are pruned first, so that a long-past assertion ID is
	// not reported as a replay of itself forever.
	if _, err = tx.ExecContext(g.ctx, "DELETE FROM saml_assertions WHERE expires_at<?", g.now().UTC().Unix()); err != nil {
		return false, err
	}
	result, err := tx.ExecContext(g.ctx, "INSERT OR IGNORE INTO saml_assertions(issuer,assertion_id,expires_at) VALUES(?,?,?)", issuer, assertionID, expiry.UTC().Unix())
	if err != nil {
		return false, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if err = tx.Commit(); err != nil {
		return false, err
	}
	return inserted == 0, nil
}
