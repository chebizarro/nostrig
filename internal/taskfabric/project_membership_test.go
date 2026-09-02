package taskfabric

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (f *projectFixture) revision(coordinate string, payload protocol.ProjectV1, completeness indexstore.Completeness) project.Revision {
	return project.Revision{
		Key:       project.Key{Repository: f.repository, Coordinate: coordinate},
		EventID:   strings.Repeat("1", 64),
		Author:    f.owner,
		CreatedAt: f.at.Unix(),
		Project:   payload, Completeness: completeness,
	}
}

func (f *projectFixture) membershipRequest() ProjectMembershipRequest {
	return ProjectMembershipRequest{Repository: f.repository, Project: f.coordinate, TaskID: "task-1"}
}

// A membership change produces exactly the project_ids set delta the protocol
// convention requires, and nothing else: it is an ordinary task mutation, and
// giving it a second mutation path would mean two places where a task's set
// state converges.
func TestProjectMembershipProducesTheProjectIDsDelta(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	f.state.revision, f.state.found = f.revision(f.coordinate, f.payload(), indexstore.CompletenessComplete), true
	preparer := &ProjectMembershipPreparer{State: f.state}

	add, err := preparer.PrepareAddTask(ctx, f.membershipRequest())
	if err != nil {
		t.Fatal(err)
	}
	if len(add.Sets) != 1 || add.Sets[0].Field != protocol.TaskFieldProjectIDs {
		t.Fatalf("add delta = %#v", add)
	}
	if len(add.Sets[0].Adds) != 1 || add.Sets[0].Adds[0] != f.coordinate || len(add.Sets[0].Removes) != 0 {
		t.Fatalf("add values = %#v", add.Sets[0])
	}
	if len(add.Scalars) != 0 || add.Lifecycle != nil || add.Delete != nil {
		t.Fatalf("a membership change carried unrelated mutation intent: %#v", add)
	}

	remove, err := preparer.PrepareRemoveTask(ctx, f.membershipRequest())
	if err != nil {
		t.Fatal(err)
	}
	if len(remove.Sets[0].Removes) != 1 || remove.Sets[0].Removes[0] != f.coordinate || len(remove.Sets[0].Adds) != 0 {
		t.Fatalf("remove values = %#v", remove.Sets[0])
	}

	// The delta must survive the same canonicalization every task mutation goes
	// through, which is where the coordinate rule is enforced.
	if _, err := protocol.CanonicalTaskStringSetMutation(add.Sets[0]); err != nil {
		t.Fatalf("the membership delta is not a canonical string-set mutation: %v", err)
	}
}

func TestProjectMembershipRefusesAbsentArchivedAndStaleProjects(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	preparer := &ProjectMembershipPreparer{State: f.state}

	// Absent.
	_, err := preparer.PrepareAddTask(ctx, f.membershipRequest())
	if reason := conflictReason(t, err); reason != ProjectConflictAbsent {
		t.Fatalf("absent reason = %q", reason)
	}

	// Archived is terminal: a project that accepts no revisions accepts no
	// membership either, or its rollup would keep changing after it closed.
	archivedAt := f.at.Unix()
	archived := f.payload()
	archived.ArchivedAt = &archivedAt
	f.state.revision, f.state.found = f.revision(f.coordinate, archived, indexstore.CompletenessComplete), true
	_, err = preparer.PrepareAddTask(ctx, f.membershipRequest())
	if reason := conflictReason(t, err); reason != ProjectConflictArchived {
		t.Fatalf("archived reason = %q", reason)
	}

	// A stale expected project revision is a conflict, not a silent write.
	f.state.revision = f.revision(f.coordinate, f.payload(), indexstore.CompletenessComplete)
	request := f.membershipRequest()
	request.ExpectedProjectEventID = strings.Repeat("e", 64)
	_, err = preparer.PrepareAddTask(ctx, request)
	if reason := conflictReason(t, err); reason != ProjectConflictMembershipStaleProject {
		t.Fatalf("stale project reason = %q", reason)
	}

	// Unsettled project evidence is refused: a membership decided against it
	// could be attaching a task to a project that is about to change.
	f.state.revision = f.revision(f.coordinate, f.payload(), indexstore.CompletenessPendingParents)
	if _, err := preparer.PrepareAddTask(ctx, f.membershipRequest()); err == nil {
		t.Fatal("a membership change was accepted against unsettled project evidence")
	}
}

func TestProjectMembershipRefusesMalformedRequests(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	f.state.revision, f.state.found = f.revision(f.coordinate, f.payload(), indexstore.CompletenessComplete), true
	preparer := &ProjectMembershipPreparer{State: f.state}

	for name, mutate := range map[string]func(*ProjectMembershipRequest){
		"no repository":               func(r *ProjectMembershipRequest) { r.Repository = "" },
		"no project":                  func(r *ProjectMembershipRequest) { r.Project = "" },
		"no task":                     func(r *ProjectMembershipRequest) { r.TaskID = "" },
		"project is not a coordinate": func(r *ProjectMembershipRequest) { r.Project = "roadmap" },
		"project in another repository": func(r *ProjectMembershipRequest) {
			foreign, err := protocol.ProjectCoordinate(protocol.EntityProject, f.owner, "30617:"+f.owner+":other", "elsewhere")
			if err != nil {
				t.Fatal(err)
			}
			r.Project = foreign
		},
	} {
		t.Run(name, func(t *testing.T) {
			request := f.membershipRequest()
			mutate(&request)
			if _, err := preparer.PrepareAddTask(ctx, request); err == nil {
				t.Fatalf("accepted %s", name)
			}
		})
	}

	empty := &ProjectMembershipPreparer{}
	if _, err := empty.PrepareAddTask(ctx, f.membershipRequest()); err == nil {
		t.Fatal("a preparer with no state prepared a membership change")
	}
}

// A losing root's coordinate resolves to the winner's row, so a membership
// change naming it is refused rather than silently attaching the task to the
// canonical project the caller did not name.
func TestProjectMembershipRefusesANonCanonicalCoordinate(t *testing.T) {
	ctx := context.Background()
	f := newProjectMutationFixture(t)
	rival, err := protocol.ProjectCoordinate(protocol.EntityProject, f.lead, f.repository, "roadmap")
	if err != nil {
		t.Fatal(err)
	}
	f.state.revision, f.state.found = f.revision(f.coordinate, f.payload(), indexstore.CompletenessComplete), true
	preparer := &ProjectMembershipPreparer{State: f.state}

	request := f.membershipRequest()
	request.Project = rival
	_, err = preparer.PrepareAddTask(ctx, request)
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != ProjectConflictAbsent {
		t.Fatalf("non-canonical coordinate error = %v", err)
	}
}

// A grant scoped to exact project coordinates confers no repository-wide
// project authority.
//
// The two rules differ on purpose. An exact-resource command is covered when
// its coordinate is in the scope list. A command that names no project --
// creating one, listing them, ordering a roadmap -- requires repository-wide
// authority outright, because filtering a listing after disclosure would still
// have disclosed which projects exist, and a create cannot be covered by a
// scope naming a project that does not exist yet.
func TestProjectScopedGrantsNarrowByCoordinate(t *testing.T) {
	f := newProjectMutationFixture(t)
	other, err := protocol.ProjectCoordinate(protocol.EntityProject, f.owner, f.repository, "other")
	if err != nil {
		t.Fatal(err)
	}
	scoped := effectiveAuthority{projects: []string{f.coordinate}}
	wide := effectiveAuthority{}

	for _, cell := range []struct {
		name      string
		authority effectiveAuthority
		method    string
		project   string
		wantDeny  bool
	}{
		{name: "scoped grant on its own project", authority: scoped, method: "project/update", project: f.coordinate},
		{name: "scoped grant on another project", authority: scoped, method: "project/update", project: other, wantDeny: true},
		{name: "scoped grant creating", authority: scoped, method: "project/create", wantDeny: true},
		{name: "scoped grant listing", authority: scoped, method: "project/list", wantDeny: true},
		{name: "scoped grant reading a roadmap", authority: scoped, method: "roadmap/list", wantDeny: true},
		{name: "scoped grant on its own health", authority: scoped, method: "project/health-add", project: f.coordinate},
		{name: "repository-wide grant creating", authority: wide, method: "project/create"},
		{name: "repository-wide grant listing", authority: wide, method: "project/list"},
		{name: "repository-wide grant on any project", authority: wide, method: "project/update", project: other},
		// A task method is not a project resource; its own scopes govern it.
		{name: "scoped grant on a task method", authority: scoped, method: "task/update", project: ""},
	} {
		t.Run(cell.name, func(t *testing.T) {
			descriptor, ok := methodDescriptor(cell.method)
			if !ok {
				t.Fatalf("method %q is not registered", cell.method)
			}
			reason := cell.authority.narrowProjectScope(descriptor, cell.project)
			if (reason != "") != cell.wantDeny {
				t.Fatalf("reason = %q, wantDeny = %t", reason, cell.wantDeny)
			}
		})
	}
}

// The overlay can only remove capability. It has no path that adds a project
// scope, and the scope check has already run by the time it is consulted, so a
// local file can never restore project authority signed state withheld.
func TestOverlayNeverBroadensProjectScopes(t *testing.T) {
	f := newProjectMutationFixture(t)
	authority := effectiveAuthority{
		mode: AuthorizationModeSignedGrants, caller: f.owner, rootPrincipal: f.owner,
		roles: []Role{RoleMaintainer}, repositories: []string{f.repository},
		projects: []string{f.coordinate},
	}
	overlay := &LocalAuthorizationOverlay{Default: OverlayDefaultAllow}
	narrowed, reason := narrowByOverlay(overlay, authority, f.repository, "project/update", nil)
	if reason != "" {
		t.Fatalf("overlay denied a permitted request: %q", reason)
	}
	if !reflect.DeepEqual(narrowed.projects, authority.projects) {
		t.Fatalf("overlay changed project scopes: %v", narrowed.projects)
	}
}

// The resource context a grant is resolved against is derived from the signed
// entity or the named parameter, never asserted: a caller pointing at another
// repository's project would otherwise widen a grant by redirecting it.
func TestProjectResourceContextIsDerivedNotAsserted(t *testing.T) {
	f := newProjectMutationFixture(t)
	foreign, err := protocol.ProjectCoordinate(protocol.EntityProject, f.owner, "30617:"+f.owner+":other", "elsewhere")
	if err != nil {
		t.Fatal(err)
	}

	_, project := projectResourceContext("project/get", map[string]any{"project": f.coordinate}, f.repository)
	if project != f.coordinate {
		t.Fatalf("project = %q", project)
	}
	if _, project := projectResourceContext("project/get", map[string]any{"project": foreign}, f.repository); project != "" {
		t.Fatalf("a foreign coordinate was accepted as resource context: %q", project)
	}
	if _, project := projectResourceContext("project/list", map[string]any{}, f.repository); project != "" {
		t.Fatalf("a listing carried a project scope: %q", project)
	}

	// A create names a project that does not exist yet, so it carries no scope
	// and therefore requires repository-wide authority.
	root := f.signed(t, f.payload(), f.ownerKey, f.at)
	if _, project := projectResourceContext("project/create", map[string]any{"project_event": root}, f.repository); project != "" {
		t.Fatalf("a create carried a project scope: %q", project)
	}
	successor := f.payload()
	successor.PreviousEventID = root.ID.Hex()
	update := f.signed(t, successor, f.ownerKey, f.at.Add(time.Minute))
	if _, project := projectResourceContext("project/update", map[string]any{"project_event": update}, f.repository); project != f.coordinate {
		t.Fatalf("an update carried no project scope: %q", project)
	}
}
