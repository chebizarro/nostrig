package cliapp

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/hygiene"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// diagnosticStoreAdapter bridges the concrete SQLite diagnostic store onto the
// backend-neutral hygiene seams, because internal/hygiene must never import a
// concrete store.
//
// The schema observation is cached deliberately: the caller decides whether to
// attach the ordinary reader based on one inspection, so Doctor must reason
// about exactly that same one. Re-inspecting could let a concurrent migration
// make Doctor believe the schema is current while the snapshot checks were
// actually skipped.
type diagnosticStoreAdapter struct {
	store  *indexsqlite.DiagnosticStore
	cached hygiene.SchemaInspection
}

func (a diagnosticStoreAdapter) InspectSchema(context.Context) (hygiene.SchemaInspection, error) {
	return a.cached, nil
}

func (a diagnosticStoreAdapter) CheckPhysicalIntegrity(ctx context.Context) error {
	return a.store.CheckPhysicalIntegrity(ctx)
}

// failedIntegrityChecker reports a store that could not be opened for logical
// verification, so a reader failure becomes a visible failing diagnostic rather
// than a silently missing check.
type failedIntegrityChecker struct{ err error }

func (f failedIntegrityChecker) CheckIntegrity(context.Context) error { return f.err }

// repositoryPolicyAdapter narrows the coordination loader to the evidence
// Doctor reports. Doctor never uses the policy to authorize anything.
type repositoryPolicyAdapter struct{ loader *coordination.PolicyLoader }

func (a repositoryPolicyAdapter) ResolveCurrent(ctx context.Context, repository string) (hygiene.RepositoryPolicyEvidence, error) {
	resolved, err := a.loader.ResolveCurrent(ctx, repository)
	if err != nil {
		return hygiene.RepositoryPolicyEvidence{}, err
	}
	return hygiene.RepositoryPolicyEvidence{
		EventID: resolved.EventID, PolicyCoordinate: resolved.PolicyCoordinate,
		RepositoryOwner: resolved.RepositoryOwner,
	}, nil
}

// TranslateSchemaInspection maps the SQLite schema vocabulary onto the
// backend-neutral hygiene vocabulary. An unrecognized state is reported as
// corrupt rather than assumed healthy.
func TranslateSchemaInspection(inspection indexsqlite.SchemaInspection) hygiene.SchemaInspection {
	translated := hygiene.SchemaInspection{
		FoundVersion: inspection.FoundVersion, SupportedVersion: inspection.SupportedVersion,
		DriftedVersions: inspection.DriftedVersions, Detail: inspection.Detail,
	}
	switch inspection.State {
	case indexsqlite.SchemaStateCurrent:
		translated.State = hygiene.SchemaStateCurrent
	case indexsqlite.SchemaStateMigrationRequired:
		translated.State = hygiene.SchemaStateMigrationRequired
	case indexsqlite.SchemaStateTooNew:
		translated.State = hygiene.SchemaStateTooNew
	case indexsqlite.SchemaStateChecksumMismatch:
		translated.State = hygiene.SchemaStateChecksumMismatch
	default:
		translated.State = hygiene.SchemaStateCorrupt
	}
	return translated
}

// DoctorServiceRequest describes the probes Doctor should compose.
type DoctorServiceRequest struct {
	Repository       string
	IndexPath        string
	DependencyPolicy string
	// PolicyRelays enable the coordination policy probe. Empty leaves it nil,
	// which the hygiene service reports as an explicit skip.
	PolicyRelays []string
	// ProbeRelays enable bounded per-relay reachability checks.
	ProbeRelays []string
}

// DoctorService couples the composed service with the handles it owns. Close
// must be called by the caller; it is never nil on success.
type DoctorService struct {
	Service hygiene.Service
	Close   func() error
}

// NewDoctorService composes the doctor probes both binaries use.
//
// The diagnostic handle opens databases the ordinary reader refuses, so an
// unmigrated or damaged index still receives actionable findings instead of a
// bare open error. The ordinary reader, and therefore every snapshot-backed
// check, is attached only when the schema is current.
func (r *Runtime) NewDoctorService(ctx context.Context, request DoctorServiceRequest) (DoctorService, error) {
	indexPath := strings.TrimSpace(request.IndexPath)
	if indexPath == "" {
		return DoctorService{}, Incomplete("index_required",
			"initialize the workspace or provide --index-db/MANIFEST_INDEX_DB",
			fmt.Errorf("--index-db or MANIFEST_INDEX_DB is required"))
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" {
		return DoctorService{}, Usage("repository_required",
			fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
	}

	diagnostic, err := indexsqlite.OpenDiagnosticReadOnly(ctx, indexPath, indexsqlite.Options{})
	if err != nil {
		return DoctorService{}, Incomplete("diagnostic_index_unavailable", "",
			fmt.Errorf("open diagnostic index: %w", err))
	}
	closers := []func() error{diagnostic.Close}
	closeAll := func() error {
		var firstErr error
		for index := len(closers) - 1; index >= 0; index-- {
			if err := closers[index](); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		return firstErr
	}

	inspection, err := diagnostic.InspectSchema(ctx)
	if err != nil {
		_ = closeAll()
		return DoctorService{}, Incomplete("schema_inspection_failed", "",
			fmt.Errorf("inspect index schema: %w", err))
	}
	adapter := diagnosticStoreAdapter{store: diagnostic, cached: TranslateSchemaInspection(inspection)}
	service := hygiene.Service{SchemaInspector: adapter, PhysicalIntegrityChecker: adapter}

	if inspection.State == indexsqlite.SchemaStateCurrent {
		store, openErr := indexsqlite.OpenReadOnly(ctx, indexPath, indexsqlite.Options{})
		if openErr != nil {
			service.IntegrityChecker = failedIntegrityChecker{err: fmt.Errorf("open task index: %w", openErr)}
		} else {
			closers = append(closers, store.Close)
			service.Store, service.IntegrityChecker = store, store
			AttachDependencyChecks(&service, store, repository, request.DependencyPolicy)
		}
	}
	if relays := cleanRelayList(request.PolicyRelays); len(relays) != 0 {
		service.RepositoryPolicyProbe = repositoryPolicyAdapter{loader: coordination.NewPolicyLoader(
			coordination.PolicyLoaderOptions{Fetcher: nip34.NewClient(), Relays: relays})}
	}
	if len(cleanRelayList(request.ProbeRelays)) != 0 {
		service.RelayProbe = hygiene.BoundedRelayProbe{Fetcher: nip34.NewClient()}
	}
	return DoctorService{Service: service, Close: closeAll}, nil
}

func cleanRelayList(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
