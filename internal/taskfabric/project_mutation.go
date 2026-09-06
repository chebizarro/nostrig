package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Stable project conflict reasons. They are constants because a client decides
// whether to retry, refetch, or stop on them, and a reworded string would be a
// silent behaviour change on the far side of the wire.
const (
	// ProjectConflictStaleProjection means the caller's expected revision is not
	// the projected one.
	ProjectConflictStaleProjection = "stale_projection"
	// ProjectConflictStaleRevision means the payload's lineage claim disagrees
	// with the projection.
	ProjectConflictStaleRevision = "stale_revision"
	// ProjectConflictStaleTimestamp means the successor is stamped at or before
	// the revision it replaces, so no reader would ever prefer it.
	ProjectConflictStaleTimestamp = "stale_timestamp"
	// ProjectConflictUnknownPreviousRevision means the payload cites a
	// predecessor this workspace has never projected.
	ProjectConflictUnknownPreviousRevision = "unknown_previous_revision"
	// ProjectConflictAlreadyExists means a create names a coordinate that is
	// already projected.
	ProjectConflictAlreadyExists = "project_already_exists"
	// ProjectConflictAbsent means an update or archive names a coordinate that
	// is not projected at all.
	ProjectConflictAbsent = "project_absent"
	// ProjectConflictArchived means the project is archived and terminal.
	ProjectConflictArchived = "project_archived"
	// ProjectConflictNotArchiving means an archive command submitted an entity
	// that does not actually set archived_at.
	ProjectConflictNotArchiving = "project_not_archiving"
	// ProjectConflictIdentityConflict means the logical identity this project
	// claims is already held by a different author's root. Only the winning
	// root's coordinate resolves as canonical.
	ProjectConflictIdentityConflict = "project_identity_conflict"
)

// ProjectEntityPublishRequest carries one caller-signed project-family entity
// unchanged. The service never authors a project: who owns it, what it depends
// on, and when it is due are statements by an identified author, so they are
// signed by that author on the wire and republished byte for byte.
type ProjectEntityPublishRequest struct {
	Repository string
	// ExpectedEventID is the current projected revision the caller believes it
	// is replacing. It is the optimistic-concurrency token; the payload's own
	// previous_event_id is the lineage claim, and both must agree with the
	// projection.
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

// ProjectPreparingLedger is the optional preparation seam.
type ProjectPreparingLedger interface {
	PrepareProjectCreate(context.Context, ProjectEntityPublishRequest) (*MutationBundle, error)
	PrepareProjectUpdate(context.Context, ProjectEntityPublishRequest) (*MutationBundle, error)
	PrepareProjectArchive(context.Context, ProjectEntityPublishRequest) (*MutationBundle, error)
}

// ProjectStateRepository reads the projected project evidence a publication or
// query needs. The generation-scoped projection that satisfies it is owned by
// the indexer workstream; this package only states what it needs to read.
type ProjectStateRepository interface {
	LoadProject(ctx context.Context, repository, coordinate string) (project.Revision, bool, error)
	ListProjects(ctx context.Context, query project.ListQuery) ([]project.Revision, error)
}

// IndexstoreProjectStateRepository reads projected project state from the same
// index the indexer writes, always from the active generation and always inside
// one transaction snapshot.
//
// It closes the read seam item 1 declared: the preparer states what it needs,
// and this is the projection that satisfies it.
type IndexstoreProjectStateRepository struct{ Store indexstore.Store }

func (r IndexstoreProjectStateRepository) LoadProject(ctx context.Context, repository, coordinate string) (project.Revision, bool, error) {
	if r.Store == nil {
		return project.Revision{}, false, fmt.Errorf("project indexstore is unavailable")
	}
	key, err := indexstore.ProjectKeyForCoordinate(coordinate)
	if err != nil {
		return project.Revision{}, false, err
	}
	if key.Repository != repository {
		return project.Revision{}, false, fmt.Errorf("project %s is not anchored in repository %s", coordinate, repository)
	}
	var record indexstore.ProjectRecord
	var found bool
	var generation string
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var ok bool
		var e error
		generation, ok, e = tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Project(ctx, key, generation)
		return e
	})
	if err != nil || !found {
		return project.Revision{}, false, err
	}
	// The returned revision carries its own coordinate. When the identity is
	// projected but its canonical root is another author's, the caller sees the
	// winner and can refuse with a real conflict; reporting "not found" would
	// let a losing root be created a second time.
	return projectRevisionFromRecord(record, generation), true, nil
}

func (r IndexstoreProjectStateRepository) ListProjects(ctx context.Context, query project.ListQuery) ([]project.Revision, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("project indexstore is unavailable")
	}
	var records []indexstore.ProjectRecord
	var generation string
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var ok bool
		var e error
		generation, ok, e = tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListProjects(ctx, generation, indexstore.ProjectQuery{
			Repository: query.Repository, Variant: query.Variant, Team: query.Team,
			Parent: query.Parent, IncludeArchived: query.IncludeArchived, Limit: query.Limit,
			Coordinates: append([]string(nil), query.Coordinates...), VisibilityRestricted: query.VisibilityRestricted,
		})
		return e
	})
	if err != nil {
		return nil, err
	}
	out := make([]project.Revision, 0, len(records))
	for _, record := range records {
		out = append(out, projectRevisionFromRecord(record, generation))
	}
	return out, nil
}

func projectRevisionFromRecord(record indexstore.ProjectRecord, generation string) project.Revision {
	clone := record.Clone()
	return project.Revision{
		Key:             project.Key{Repository: clone.Key.Repository, Coordinate: clone.Coordinate},
		EventID:         clone.EventID,
		PreviousEventID: clone.PreviousEventID,
		Author:          clone.Author,
		CreatedAt:       clone.CreatedAt,
		Project:         clone.Project,
		Generation:      generation,
		Completeness:    clone.Completeness,
		Reason:          clone.Reason,
	}
}

// ProjectMutationPreparer verifies caller-signed project entities and assembles
// an immutable publication plan. It never signs, rewrites, or reorders a
// caller's bytes.
type ProjectMutationPreparer struct {
	State ProjectStateRepository
}

var _ ProjectPreparingLedger = (*ProjectMutationPreparer)(nil)

// PrepareProjectCreate validates one signed root revision.
//
// A create is the revision that fixes the stable coordinate, so the entity's
// own coordinate must be the one this author would produce: a create claiming
// somebody else's root coordinate would attach a new lineage to an identity it
// does not own.
func (p *ProjectMutationPreparer) PrepareProjectCreate(ctx context.Context, request ProjectEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, projectMutationCreate)
}

// PrepareProjectUpdate validates one signed successor revision.
func (p *ProjectMutationPreparer) PrepareProjectUpdate(ctx context.Context, request ProjectEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, projectMutationUpdate)
}

// PrepareProjectArchive validates one signed successor that archives.
func (p *ProjectMutationPreparer) PrepareProjectArchive(ctx context.Context, request ProjectEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, projectMutationArchive)
}

type projectMutationMode string

const (
	projectMutationCreate  projectMutationMode = "create"
	projectMutationUpdate  projectMutationMode = "update"
	projectMutationArchive projectMutationMode = "archive"
)

func (p *ProjectMutationPreparer) prepare(ctx context.Context, request ProjectEntityPublishRequest, mode projectMutationMode) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("project mutation state is unavailable")
	}
	entity, payload, err := validateProjectEntity(request.SignedEntity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("project repository mismatch")
	}
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if signer == "" || signer != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal project signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("project command ID is required")
	}
	if mode == projectMutationArchive && !payload.Archived() {
		return nil, &ConflictError{Resource: projectConflictResource(payload.ProjectCoordinate), Reason: ProjectConflictNotArchiving}
	}

	coordinate := payload.ProjectCoordinate
	current, found, err := p.State.LoadProject(ctx, repository, coordinate)
	if err != nil {
		return nil, err
	}
	submitted := request.SignedEntity.ID.Hex()
	expected := strings.TrimSpace(request.ExpectedEventID)
	unchanged := false

	if found && current.Key.Coordinate != coordinate {
		// The identity exists under another author's root. Publishing here would
		// produce an event at a `d` value that root already owns, so a relay
		// would keep only one of them and this workspace would report a project
		// no reader could resolve.
		return nil, &ConflictError{
			Resource: projectConflictResource(coordinate), Reason: ProjectConflictIdentityConflict,
			ActualEventID: current.EventID,
		}
	}
	switch {
	case found && current.EventID == submitted:
		// An exact resubmission is the same statement, so a retried command is
		// idempotent rather than a conflict. This is checked before succession
		// so a retried archive is not refused for archiving an archived project.
		unchanged = true
	case mode == projectMutationCreate:
		if found {
			return nil, &ConflictError{
				Resource: projectConflictResource(coordinate), Reason: ProjectConflictAlreadyExists,
				ActualEventID: current.EventID,
			}
		}
		if expected != "" {
			return nil, &ConflictError{Resource: projectConflictResource(coordinate), Reason: ProjectConflictStaleProjection, ExpectedEventID: expected}
		}
		if payload.PreviousEventID != "" {
			// A predecessor the projection has never seen cannot be verified,
			// and admitting it would let an unverifiable lineage claim through.
			return nil, &ConflictError{Resource: projectConflictResource(coordinate), Reason: ProjectConflictUnknownPreviousRevision, ExpectedEventID: payload.PreviousEventID}
		}
		// The root revision fixes the coordinate, so this signer must be the
		// author it names.
		rootCoordinate, coordinateErr := protocol.ProjectCoordinate(entity.Type, signer, payload.Repository, payload.ID)
		if coordinateErr != nil {
			return nil, coordinateErr
		}
		if rootCoordinate != coordinate {
			return nil, fmt.Errorf("a project create must claim its own signer's root coordinate")
		}
	default:
		if !found {
			return nil, &ConflictError{Resource: projectConflictResource(coordinate), Reason: ProjectConflictAbsent, ExpectedEventID: expected}
		}
		if current.Project.Archived() {
			return nil, &ConflictError{Resource: projectConflictResource(coordinate), Reason: ProjectConflictArchived, ActualEventID: current.EventID}
		}
		if expected == "" || expected != current.EventID {
			return nil, &ConflictError{
				Resource: projectConflictResource(coordinate), Reason: ProjectConflictStaleProjection,
				ExpectedEventID: expected, ActualEventID: current.EventID,
			}
		}
		if payload.PreviousEventID != current.EventID {
			return nil, &ConflictError{
				Resource: projectConflictResource(coordinate), Reason: ProjectConflictStaleRevision,
				ExpectedEventID: payload.PreviousEventID, ActualEventID: current.EventID,
			}
		}
		if int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
			// Replaceable events resolve by created_at. A revision stamped at or
			// before the one it replaces would never win, so publishing it would
			// report success for a change no reader will ever see.
			return nil, &ConflictError{
				Resource: projectConflictResource(coordinate), Reason: ProjectConflictStaleTimestamp,
				ExpectedEventID: fmt.Sprintf("created_at > %d", current.CreatedAt),
				ActualEventID:   fmt.Sprintf("created_at %d", int64(request.SignedEntity.CreatedAt)),
			}
		}
		if err := protocol.ValidateProjectRevisionSuccession(current.Project, payload); err != nil {
			return nil, err
		}
	}

	bundle := &MutationBundle{
		BundleID:               stableMutationID("project", string(mode), request.CommandID, coordinate, submitted),
		Repository:             repository,
		ResourceKind:           ResourceKindProject,
		ResourceID:             coordinate,
		Unchanged:              unchanged,
		EntityEvent:            cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult:           projectResult(payload, coordinate, submitted, mode, unchanged),
		ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	return cloneMutationBundle(bundle), nil
}

// validateProjectEntity proves a submitted event is a structurally valid,
// correctly identified, caller-signed project-family entity before any state is
// consulted.
func validateProjectEntity(event gonostr.Event) (*protocol.CollaborationEntity, protocol.ProjectV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.ProjectV1{}, fmt.Errorf("project has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.ProjectV1{}, err
	}
	if entity.Type != protocol.EntityProject && entity.Type != protocol.EntityInitiative {
		return nil, protocol.ProjectV1{}, fmt.Errorf("expected a project-family entity, got %s", entity.Type)
	}
	payload, err := protocol.DecodeProject(*entity)
	if err != nil {
		return nil, protocol.ProjectV1{}, err
	}
	return entity, payload, nil
}

// requireProjectMethodVariant proves a command's method and its signed entity
// agree about which family is being written.
func requireProjectMethodVariant(method string, entityType protocol.EntityType) error {
	want := protocol.EntityProject
	if strings.HasPrefix(method, "initiative/") {
		want = protocol.EntityInitiative
	}
	if entityType != want {
		return fmt.Errorf("%s requires a %s entity, got %s", method, want, entityType)
	}
	return nil
}

func projectConflictResource(coordinate string) string { return "project:" + coordinate }

func projectResult(payload protocol.ProjectV1, coordinate, eventID string, mode projectMutationMode, unchanged bool) json.RawMessage {
	result := map[string]any{
		"repository": payload.Repository, "coordinate": coordinate, "variant": string(payload.Variant),
		"id": payload.ID, "entity_event_id": eventID, "project_event_id": eventID,
		"operation": string(mode), "unchanged": unchanged,
		"name": payload.Name, "owner": payload.Owner,
		"status": string(payload.Status), "health": string(payload.Health),
		"priority": payload.Priority, "roadmap_rank": payload.RoadmapRank,
		"archived": payload.Archived(),
	}
	if payload.Team != "" {
		result["team"] = payload.Team
	}
	if payload.Lead != "" {
		result["lead"] = payload.Lead
	}
	if payload.Parent != "" {
		result["parent"] = payload.Parent
	}
	if len(payload.DependsOn) > 0 {
		result["depends_on"] = payload.DependsOn
	}
	if payload.PreviousEventID != "" {
		result["previous_event_id"] = payload.PreviousEventID
	}
	encoded, _ := json.Marshal(result)
	return encoded
}
