package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Stable project-health conflict reasons.
const (
	// ProjectHealthConflictStaleRevision means the update pins a project
	// revision that is not the current one.
	ProjectHealthConflictStaleRevision = "stale_project_revision"
	// ProjectHealthConflictStaleFrontier means the update's causal parents are
	// not the project's current health frontier, so it would land beside the
	// current head rather than after it.
	ProjectHealthConflictStaleFrontier = "stale_health_frontier"
	// ProjectHealthConflictClockSkew means the signed instant is outside the
	// accepted window.
	ProjectHealthConflictClockSkew = "clock_skew"
)

// DefaultProjectHealthSkew bounds how far a health update's signed instant may
// be from the service's clock at preparation time. Indexing and rebuild never
// apply it: a historical event must stay valid forever, and only preparation
// has a "now" to compare against.
const DefaultProjectHealthSkew = 5 * time.Minute

// ProjectHealthPublishRequest carries one caller-signed health operation
// unchanged. The service never authors a health call: whether a project is at
// risk is a judgement by an identified person, so it is signed by that person.
type ProjectHealthPublishRequest struct {
	Repository string
	// ExpectedFrontierDigest is the health frontier the caller believes it is
	// extending. It is optimistic concurrency over the stream; the operation's
	// own parents are the causal claim, and both must agree with the fold.
	ExpectedFrontierDigest string
	SignedOperation        gonostr.Event
	CommandID              string
	CommandSigner          string
	Now                    time.Time
}

// ProjectHealthPreparingLedger is the optional preparation seam.
type ProjectHealthPreparingLedger interface {
	PrepareProjectHealthAppend(context.Context, ProjectHealthPublishRequest) (*MutationBundle, error)
}

// ProjectHealthStateRepository reads the project and fold a health update is
// judged against.
type ProjectHealthStateRepository interface {
	LoadProjectHealth(ctx context.Context, repository, coordinate string) (indexstore.ProjectHealthProjectionRecord, bool, error)
}

// IndexstoreProjectHealthStateRepository reads the folded health from the same
// index the indexer writes.
type IndexstoreProjectHealthStateRepository struct{ Store indexstore.Store }

func (r IndexstoreProjectHealthStateRepository) LoadProjectHealth(ctx context.Context, repository, coordinate string) (indexstore.ProjectHealthProjectionRecord, bool, error) {
	if r.Store == nil {
		return indexstore.ProjectHealthProjectionRecord{}, false, fmt.Errorf("project health indexstore is unavailable")
	}
	var record indexstore.ProjectHealthProjectionRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.ProjectHealth(ctx, indexstore.ProjectHealthKey{Repository: repository, Project: coordinate}, generation)
		return e
	})
	return record, found, err
}

// ProjectHealthMutationPreparer verifies a caller-signed health operation and
// assembles an immutable publication plan. It never signs or rewrites bytes.
type ProjectHealthMutationPreparer struct {
	Projects ProjectStateRepository
	Health   ProjectHealthStateRepository
	// Skew bounds the accepted signed instant; zero uses the default.
	Skew time.Duration
}

var _ ProjectHealthPreparingLedger = (*ProjectHealthMutationPreparer)(nil)

// PrepareProjectHealthAppend validates one signed health update against the
// project it describes and the fold it extends.
func (p *ProjectHealthMutationPreparer) PrepareProjectHealthAppend(ctx context.Context, request ProjectHealthPublishRequest) (*MutationBundle, error) {
	if p == nil || p.Projects == nil {
		return nil, fmt.Errorf("project health mutation state is unavailable")
	}
	operation, payload, err := validateProjectHealthOperation(request.SignedOperation)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || operation.Repository != repository {
		return nil, fmt.Errorf("project health repository mismatch")
	}
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if signer == "" || signer != request.SignedOperation.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal project health signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("project health command ID is required")
	}

	now := request.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	skew := p.Skew
	if skew <= 0 {
		skew = DefaultProjectHealthSkew
	}
	recorded := time.Unix(payload.RecordedAt, 0).UTC()
	if recorded.After(now.Add(skew)) || recorded.Before(now.Add(-skew)) {
		// A health call stamped far from now was either replayed or backdated.
		// Refusing it at preparation is the only place a clock comparison is
		// meaningful; the index must keep accepting historical events forever.
		return nil, &ConflictError{
			Resource: projectHealthConflictResource(payload.Project), Reason: ProjectHealthConflictClockSkew,
			ExpectedEventID: fmt.Sprintf("within %s of %d", skew, now.Unix()),
			ActualEventID:   fmt.Sprintf("recorded_at %d", payload.RecordedAt),
		}
	}

	current, found, err := p.Projects.LoadProject(ctx, repository, payload.Project)
	if err != nil {
		return nil, err
	}
	if !found || current.Key.Coordinate != payload.Project {
		return nil, &ConflictError{Resource: projectHealthConflictResource(payload.Project), Reason: ProjectConflictAbsent}
	}
	if current.Completeness != indexstore.CompletenessComplete {
		return nil, fmt.Errorf("project %s evidence is %s: %s", payload.Project, current.Completeness, current.Reason)
	}
	if current.Project.Archived() {
		return nil, &ConflictError{
			Resource: projectHealthConflictResource(payload.Project), Reason: ProjectConflictArchived,
			ActualEventID: current.EventID,
		}
	}
	if payload.ProjectEventID != current.EventID {
		// The author described a revision that is no longer current, so the
		// judgement may be about state that has since changed.
		return nil, &ConflictError{
			Resource: projectHealthConflictResource(payload.Project), Reason: ProjectHealthConflictStaleRevision,
			ExpectedEventID: payload.ProjectEventID, ActualEventID: current.EventID,
		}
	}

	frontierDigest := protocol.FrontierDigest(nil)
	if p.Health != nil {
		fold, healthFound, err := p.Health.LoadProjectHealth(ctx, repository, payload.Project)
		if err != nil {
			return nil, err
		}
		if healthFound {
			if fold.Completeness != indexstore.CompletenessComplete {
				return nil, fmt.Errorf("project %s health evidence is %s: %s", payload.Project, fold.Completeness, fold.Reason)
			}
			frontierDigest = fold.FrontierDigest
		}
	}
	if payload.PreviousFrontierDigest != frontierDigest {
		return nil, &ConflictError{
			Resource: projectHealthConflictResource(payload.Project), Reason: ProjectHealthConflictStaleFrontier,
			ExpectedEventID: payload.PreviousFrontierDigest, ActualEventID: frontierDigest,
		}
	}
	if expected := strings.TrimSpace(request.ExpectedFrontierDigest); expected != "" && expected != frontierDigest {
		return nil, &ConflictError{
			Resource: projectHealthConflictResource(payload.Project), Reason: ProjectHealthConflictStaleFrontier,
			ExpectedEventID: expected, ActualEventID: frontierDigest,
		}
	}

	eventID := request.SignedOperation.ID.Hex()
	bundle := &MutationBundle{
		BundleID:     stableMutationID("project-health", request.CommandID, payload.Project, eventID),
		Repository:   repository,
		ResourceKind: ResourceKindProjectHealth,
		ResourceID:   payload.Project,
		Operations: []PreparedOperation{{
			Event:          cloneBundleEvent(request.SignedOperation),
			Authorization:  projectHealthAuthorization(),
			LogicalOrdinal: 0,
		}},
		LegacyResult: projectHealthResult(payload, eventID, request.SignedOperation.PubKey.Hex()),
	}
	return cloneMutationBundle(bundle), nil
}

// validateProjectHealthOperation proves a submitted event is a structurally
// valid, correctly identified, caller-signed health update before any state is
// consulted.
func validateProjectHealthOperation(event gonostr.Event) (*protocol.Operation, protocol.ProjectHealthAppendV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.ProjectHealthAppendV1{}, fmt.Errorf("project health update has an invalid NIP-01 identity or signature")
	}
	operation, err := protocol.ValidateOperationEvent(&event)
	if err != nil {
		return nil, protocol.ProjectHealthAppendV1{}, err
	}
	if operation.Domain != protocol.DomainProjectHealth || operation.Op != protocol.OpProjectHealthAppend {
		return nil, protocol.ProjectHealthAppendV1{}, fmt.Errorf("expected a project-health/append operation, got %s", operation.Op)
	}
	payload, err := protocol.DecodeProjectHealthAppend(*operation, int64(event.CreatedAt))
	if err != nil {
		return nil, protocol.ProjectHealthAppendV1{}, err
	}
	return operation, payload, nil
}

// projectHealthAuthorization is the decision the bundle carries. A health
// update is an ordinary authorized mutation, not a coordination act: it asserts
// no lease and grants nothing.
func projectHealthAuthorization() materializer.AuthorizationDecision {
	return materializer.AuthorizationDecision{
		Outcome:      materializer.AuthorizationAllow,
		Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
	}
}

func projectHealthConflictResource(coordinate string) string { return "project-health:" + coordinate }

func projectHealthResult(payload protocol.ProjectHealthAppendV1, eventID, author string) json.RawMessage {
	encoded, _ := json.Marshal(map[string]any{
		"project": payload.Project, "operation_id": eventID, "health": string(payload.Health),
		"recorded_at": payload.RecordedAt, "author": author,
		"project_event_id": payload.ProjectEventID, "narrative": payload.Narrative,
	})
	return encoded
}
