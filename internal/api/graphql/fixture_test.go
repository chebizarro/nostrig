package graphql

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/viewquery"
)

// The corpus is deliberately built from three principals. The caller is neither
// the repository owner nor the author of the hidden records, because the
// repository owner is a triager and would legitimately see everything -- which
// would make a non-disclosure assertion prove nothing.
//
// They are real curve points rather than repeated hex: an authorization event
// has to be signed by one of them, and a placeholder cannot sign.
const fixtureAt = 1_772_962_200

var (
	fixtureOwnerKey    = fixtureSecretKey(11)
	fixtureReaderKey   = fixtureSecretKey(12)
	fixtureStrangerKey = fixtureSecretKey(13)
	fixtureOwner       = strings.ToLower(fixtureOwnerKey.Public().Hex())
	fixtureReader      = strings.ToLower(fixtureReaderKey.Public().Hex())
	fixtureStranger    = strings.ToLower(fixtureStrangerKey.Public().Hex())
)

func fixtureSecretKey(seed byte) gonostr.SecretKey {
	var key gonostr.SecretKey
	key[31] = seed
	return key
}

// fixtureBaseURL is the public origin every fixture authorization event is
// signed for.
const fixtureBaseURL = "https://api.manifest.example"

// stubMethodAuthorizer answers the shared authorization seam with a scripted
// decision, so this package can prove its own behaviour without a team-policy
// projection behind it. The rules that decision is produced by are proven in
// taskfabric, against the real resolver.
type stubMethodAuthorizer struct {
	// mu guards the recorded requests. Query root fields resolve in parallel,
	// so a test double that recorded without one would report a race in the
	// double rather than a defect in the product.
	mu       sync.Mutex
	decision taskfabric.MethodAuthorization
	err      error
	requests []taskfabric.MethodAuthorizationRequest
}

func (s *stubMethodAuthorizer) AuthorizeMethod(_ context.Context, request taskfabric.MethodAuthorizationRequest) (taskfabric.MethodAuthorization, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, request)
	if s.err != nil {
		return taskfabric.MethodAuthorization{}, s.err
	}
	if s.decision.RootPrincipal != "" {
		return s.decision, nil
	}
	// The scripted chain certifies the presented key for the principal the
	// request expects, which is what a delegated device key resolves to. A
	// mismatch is not modelled here: the real resolver refuses it, and that
	// refusal is proven in taskfabric against the real resolver.
	root := strings.ToLower(strings.TrimSpace(request.ExpectedRootPrincipal))
	if root == "" {
		root = strings.ToLower(strings.TrimSpace(request.Signer))
	}
	decision := taskfabric.MethodAuthorization{
		PresentedKey: request.Signer, RootPrincipal: root,
		Role: taskfabric.RoleReadOnly, GrantID: strings.Repeat("9", 64),
	}
	if !strings.EqualFold(decision.PresentedKey, root) {
		decision.DelegatedKey = decision.PresentedKey
	}
	return decision, nil
}

type fixture struct {
	t          *testing.T
	repository string
	generation string
	policy     string
	store      *indexsqlite.Store
	handler    *taskfabric.Handler
	server     *Server
	now        time.Time
	authorizer *stubMethodAuthorizer
	identity   RequestIdentity
	replay     *ReplayCache
	secrets    *SecretKeyring
	authNonce  int
}

// newFixture builds one SQLite-backed repository and the API server over it.
//
// withHidden adds exactly the records the caller may not see: another
// principal's personal saved view and another submitter's quarantined intake.
// Every assertion about non-disclosure is a comparison between the two corpora.
func newFixture(t *testing.T, withHidden bool) *fixture {
	t.Helper()
	ctx := context.Background()
	f := &fixture{
		t: t, repository: "30617:" + fixtureOwner + ":manifest",
		generation: "generation-a", now: time.Unix(fixtureAt, 0).UTC(),
	}
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + fixtureOwner + ":" + policyD

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	f.store = store

	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: f.repository, GenerationID: f.generation, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(f.generation)),
			StartedAt: f.now,
		}); err != nil {
			return err
		}
		if err := tx.ActivateGeneration(ctx, f.repository, f.generation, ""); err != nil {
			return err
		}
		key := indexstore.CursorKey{
			Relay: "wss://relay.example", Repository: f.repository,
			Stream: indexstore.RelayStreamOperations, FilterDigest: "digest",
		}
		return tx.PutCoverage(ctx, indexstore.Coverage{
			Key: key, NetworkState: indexstore.CompletenessComplete,
			SemanticState: indexstore.CompletenessComplete, ScanGeneration: "scan-1",
			Cursor:     indexstore.RelayCursor{Key: key, ScanGeneration: "scan-1", LastSuccessAt: f.now},
			ObservedAt: f.now,
		})
	}); err != nil {
		t.Fatal(err)
	}

	f.writeTasks()
	f.writeSavedView(fixtureReader, "my-work")
	f.writeIntake(fixtureStranger, strings.Repeat("1", 64), protocol.IntakeDispositionAdmitted)
	if withHidden {
		// Neither record is visible to the caller. If either one can change a
		// visible row, a count, an order, or a cursor, the visibility rule is
		// being applied after the answer was shaped rather than before.
		f.writeSavedView(fixtureStranger, "their-work")
		f.writeIntake(fixtureStranger, strings.Repeat("2", 64), protocol.IntakeDispositionQuarantined)
	}

	f.handler = &taskfabric.Handler{
		TaskReads:     store,
		SavedViews:    taskfabric.IndexstoreSavedViewStateRepository{Store: store},
		SavedViewRuns: viewquery.Runner{Store: store},
		Intakes:       taskfabric.IndexstoreIntakeStateRepository{Store: store},
		Projects:      taskfabric.IndexstoreProjectStateRepository{Store: store},
		Cycles:        taskfabric.IndexstoreCycleStateRepository{Store: store},
		ProjectGraph:  project.IndexStoreSnapshotSource{Store: store},
	}
	if resolver, err := project.NewResolver(store); err == nil {
		f.handler.ProjectResolver = resolver
	}
	if resolver, err := cycle.NewResolver(store); err == nil {
		f.handler.CycleResolver = resolver
	}

	f.authorizer = &stubMethodAuthorizer{}
	f.replay = NewReplayCache(MaxReplayCacheEntries)
	secrets, err := NewSecretKeyring([]byte(strings.Repeat("k", 48)))
	if err != nil {
		t.Fatal(err)
	}
	f.secrets = secrets
	verifier, err := NewNIP98Verifier(NIP98Config{PublicBaseURL: fixtureBaseURL}, f.replay, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	f.identity = RequestIdentity{Mode: AuthModeNIP98, PresentedKey: fixtureReader, AuthenticatedAt: f.now}

	server, err := NewServer(Dependencies{
		Store:            store,
		Reads:            taskfabric.ProjectedReadService{Handler: f.handler},
		MethodAuthorizer: f.authorizer,
		Authenticator: &Authenticator{
			NIP98: verifier, Now: func() time.Time { return f.now },
		},
		Secrets: secrets,
		Now:     func() time.Time { return f.now },
	}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	f.server = server
	return f
}

// signAuthEvent produces the NIP-98 authorization header for one request,
// exactly as a third-party client would.
func (f *fixture) signAuthEvent(t *testing.T, key gonostr.SecretKey, method, target string, body []byte) string {
	t.Helper()
	// A nonce keeps two otherwise identical requests from producing the same
	// event identifier, which the replay cache would correctly refuse. A real
	// client gets this from its own clock; a test signing several requests at
	// one pinned instant has to say so.
	f.authNonce++
	tags := gonostr.Tags{
		{"u", fixtureBaseURL + target}, {"method", strings.ToUpper(method)},
		{"nonce", strconv.Itoa(f.authNonce)},
	}
	if len(body) != 0 {
		digest := sha256.Sum256(body)
		tags = append(tags, gonostr.Tag{"payload", hex.EncodeToString(digest[:])})
	}
	event := gonostr.Event{
		Kind: gonostr.Kind(KindHTTPAuth), CreatedAt: gonostr.Timestamp(f.now.Unix()),
		Tags: tags, Content: "",
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	return AuthorizationScheme + " " + base64.StdEncoding.EncodeToString(encoded)
}

// writeTaskStates replaces the given task projections in one generation.
func (f *fixture) writeTaskStates(t *testing.T, generation string, states ...protocol.TaskStateV3) {
	t.Helper()
	ctx := context.Background()
	if err := f.store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, state := range states {
			checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{
				Schema: protocol.SchemaTaskCheckpointV3, Repository: state.Repository,
				ProtocolVersion: "3", MaterializerVersion: "api-fixture", Task: state,
			})
			if err != nil {
				return err
			}
			record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
				Key:                      indexstore.TaskKey{Repository: state.Repository, TaskID: state.ID},
				ProjectionGeneration:     generation,
				CheckpointJSON:           checkpoint,
				MaterializerCompleteness: indexstore.CompletenessComplete,
				ProtocolVersion:          "3", MaterializerVersion: "api-fixture",
			})
			if err != nil {
				return err
			}
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) writeTasks() {
	f.t.Helper()
	ctx := context.Background()
	states := []protocol.TaskStateV3{
		{ID: "task-1", Repository: f.repository, Title: "first", Status: "todo", StatusCategory: protocol.StatusUnstarted},
		{ID: "task-2", Repository: f.repository, Title: "second", Status: "done", StatusCategory: protocol.StatusCompleted},
		{ID: "task-3", Repository: f.repository, Title: "third", Status: "todo", StatusCategory: protocol.StatusUnstarted},
	}
	dependencies := map[string][]indexstore.DependencyRecord{
		"task-1": {{
			Source: indexstore.TaskKey{Repository: f.repository, TaskID: "task-1"},
			EdgeID: "edge-1", TargetTaskID: "task-2", Type: "blocks",
			CanonicalJSON: json.RawMessage(`{"edge_id":"edge-1","source":"task-1","target":"task-2","type":"blocks"}`),
		}},
		"task-2": {{
			Source: indexstore.TaskKey{Repository: f.repository, TaskID: "task-2"},
			EdgeID: "edge-2", TargetTaskID: "task-3", Type: "blocks",
			CanonicalJSON: json.RawMessage(`{"edge_id":"edge-2","source":"task-2","target":"task-3","type":"blocks"}`),
		}},
	}
	if err := f.store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, state := range states {
			checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{
				Schema: protocol.SchemaTaskCheckpointV3, Repository: state.Repository,
				ProtocolVersion: "3", MaterializerVersion: "api-fixture", Task: state,
			})
			if err != nil {
				return err
			}
			record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{
				Key:                      indexstore.TaskKey{Repository: state.Repository, TaskID: state.ID},
				ProjectionGeneration:     f.generation,
				CheckpointJSON:           checkpoint,
				Dependencies:             dependencies[state.ID],
				MaterializerCompleteness: indexstore.CompletenessComplete,
				ProtocolVersion:          "3", MaterializerVersion: "api-fixture",
			})
			if err != nil {
				return err
			}
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) savedViewCoordinate(owner, id string) string {
	f.t.Helper()
	coordinate, err := protocol.SavedViewCoordinate(owner, protocol.ViewScopePersonal, f.repository, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return coordinate
}

func (f *fixture) writeSavedView(owner, id string) {
	f.t.Helper()
	ctx := context.Background()
	coordinate := f.savedViewCoordinate(owner, id)
	filter := protocol.ViewExpressionV1{Kind: protocol.ViewNodePredicate, Predicate: &protocol.ViewPredicateV1{
		Field: protocol.ViewFieldStatus, Operator: protocol.ViewOperatorIn, Values: []string{"todo"},
	}}
	payload := protocol.SavedViewV1{
		Schema: protocol.SchemaSavedViewV1, Repository: f.repository,
		Scope: protocol.ViewScopePersonal, ScopeToken: f.repository, ID: id,
		ViewCoordinate: coordinate, Action: protocol.SavedViewActionCreate, Owner: owner,
		Visibility: protocol.ViewVisibilityPersonal,
		Policy:     f.policy, PolicyEventID: strings.Repeat("c", 64),
		Name: id, TimeZone: "America/Vancouver", Filter: &filter,
		Display: &protocol.ViewDisplayV1{
			Layout: protocol.ViewLayoutList, Density: protocol.ViewDensityComfortable,
			Columns: []protocol.ViewColumn{protocol.ViewColumnTitle, protocol.ViewColumnStatus},
		},
	}
	canonical, err := protocol.CanonicalSavedViewV1(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	body, err := json.Marshal(canonical)
	if err != nil {
		f.t.Fatal(err)
	}
	key, err := indexstore.SavedViewKeyForCoordinate(coordinate)
	if err != nil {
		f.t.Fatal(err)
	}
	record, err := indexstore.CanonicalSavedViewRecord(indexstore.SavedViewRecord{
		Key: key, Coordinate: coordinate, ProjectionGeneration: f.generation,
		View: canonical, ViewJSON: body,
		EventID: savedViewEventID(id), Author: owner, CreatedAt: fixtureAt,
		Policy: f.policy, PolicyEventID: strings.Repeat("c", 64),
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.PutSavedViewRevision(ctx, record); err != nil {
			return err
		}
		_, err := tx.ReplaceSavedViewProjection(ctx, record, 0)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) intakeCoordinate(submitter, intakeID string) string {
	f.t.Helper()
	coordinate, err := protocol.IntakeRequestCoordinate(submitter, f.repository, intakeID)
	if err != nil {
		f.t.Fatal(err)
	}
	return coordinate
}

func (f *fixture) writeIntake(submitter, intakeID string, disposition protocol.IntakeDispositionV1) {
	f.t.Helper()
	ctx := context.Background()
	record, err := indexstore.CanonicalIntakeTriageRecord(indexstore.IntakeTriageRecord{
		Coordinate: f.intakeCoordinate(submitter, intakeID), ProjectionGeneration: f.generation,
		HasRequest: true, Submitter: submitter, SubmittedAt: fixtureAt,
		CurrentEventID: intakeID,
		State:          protocol.IntakeStateNew, Disposition: disposition, BaselineDisposition: disposition,
		EvidenceCompleteness: intake.Completeness{
			RequestObserved: true, AdmissionResolved: true,
			ConfigurationResolved: true, DecisionsSettled: true,
		},
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, err := tx.ReplaceIntakeTriageProjection(ctx, record, 0)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

// exec runs one document through the server exactly as the HTTP handler does.
func (f *fixture) exec(t *testing.T, document string, variables map[string]any) json.RawMessage {
	t.Helper()
	ctx := WithRequestState(context.Background(), f.server.authorizerFor(f.identity), f.server.config.CostBudget, f.now)
	response := f.server.Exec(ctx, Request{Query: document, Variables: variables})
	body, err := json.Marshal(response)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// execData runs one document and refuses any response carrying errors.
func (f *fixture) execData(t *testing.T, document string, variables map[string]any) map[string]any {
	t.Helper()
	ctx := WithRequestState(context.Background(), f.server.authorizerFor(f.identity), f.server.config.CostBudget, f.now)
	response := f.server.Exec(ctx, Request{Query: document, Variables: variables})
	if len(response.Errors) != 0 {
		t.Fatalf("query failed: %v", response.Errors)
	}
	var data map[string]any
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatal(err)
	}
	return data
}

// execErrors runs one document and returns the stable codes it refused with.
func (f *fixture) execErrors(t *testing.T, document string, variables map[string]any) []string {
	t.Helper()
	ctx := WithRequestState(context.Background(), f.server.authorizerFor(f.identity), f.server.config.CostBudget, f.now)
	response := f.server.Exec(ctx, Request{Query: document, Variables: variables})
	codes := make([]string, 0, len(response.Errors))
	for _, queryError := range response.Errors {
		code, _ := queryError.Extensions["code"].(string)
		if code == "" {
			code = "UNCLASSIFIED: " + queryError.Message
		}
		codes = append(codes, code)
	}
	return codes
}

// savedViewEventID gives each fixture view a distinct, well-formed event ID.
func savedViewEventID(id string) string {
	if id == "my-work" {
		return strings.Repeat("d", 64)
	}
	return strings.Repeat("e", 64)
}

// recordedRequests copies the recorded authorization questions for assertion.
func (s *stubMethodAuthorizer) recordedRequests() []taskfabric.MethodAuthorizationRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]taskfabric.MethodAuthorizationRequest(nil), s.requests...)
}
