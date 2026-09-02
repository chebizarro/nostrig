package liveacceptance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/workspace"
)

// The two well-known members of a round-trip workspace set. An interchange
// assertion needs a source that authored the state and a destination that has
// never seen it, so these two names are fixed rather than conventional.
const (
	SourceWorkspace      = "source"
	DestinationWorkspace = "destination"
)

// syncPollInterval bounds how often an incomplete refresh is retried. Relay
// propagation is the thing being waited on, so the interval is a poll, never a
// substitute for the completeness check itself.
const syncPollInterval = 500 * time.Millisecond

// DefaultSyncTimeout bounds SyncUntilQualified when the caller's context
// carries no deadline.
const DefaultSyncTimeout = 60 * time.Second

var workspaceNamePattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// Workspace is one isolated Manifest workspace with its own index.
type Workspace struct {
	Name       string   `json:"name"`
	Root       string   `json:"root"`
	Repository string   `json:"repository"`
	IndexPath  string   `json:"index_path"`
	ConfigPath string   `json:"config_path"`
	Relays     []string `json:"-"`
}

// Env is the configuration a command run inside this workspace receives.
//
// The marker file alone would be enough for a command started in the
// workspace root, but a live scenario also runs commands from elsewhere, so
// the resolved repository and index are stated explicitly rather than left to
// upward discovery.
func (w Workspace) Env() map[string]string {
	env := map[string]string{}
	if w.Repository != "" {
		env["MANIFEST_REPO_ADDR"] = w.Repository
	}
	if w.IndexPath != "" {
		env["MANIFEST_INDEX_DB"] = w.IndexPath
	}
	if len(w.Relays) != 0 {
		env["NOSTR_RELAYS"] = strings.Join(w.Relays, ",")
	}
	return env
}

// WorkspaceSet is the filesystem layout one live run owns: two or more named
// workspaces plus the durable service evidence paths.
//
// Every workspace is a genuinely separate directory with its own index. A
// round-trip that shared one index would prove that a projection survived a
// function call, not that it survived the relay.
type WorkspaceSet struct {
	Root        string
	Source      Workspace
	Destination Workspace
	JournalPath string
	OutboxPath  string

	relays []string

	mu      sync.Mutex
	created map[string]Workspace
	reports map[string]localindex.SyncReport
}

// NewWorkspaceSet prepares the run directory. It creates nothing that carries
// task state: workspaces are created by name, explicitly.
func NewWorkspaceSet(root string, relays []string) (*WorkspaceSet, error) {
	trimmed := strings.TrimSpace(root)
	if trimmed == "" {
		return nil, errors.New("a workspace set needs a root directory")
	}
	cleaned := cleanRelays(relays)
	if len(cleaned) == 0 {
		return nil, errors.New("a workspace set needs at least one relay")
	}
	// 0o700 throughout: the run directory holds signed evidence and, while the
	// service is running, a journal naming every command it processed.
	if err := os.MkdirAll(trimmed, 0o700); err != nil {
		return nil, err
	}
	// The canonical path matters: on macOS a temporary directory is reached
	// through a symlink, and a command that prints its own workspace prints
	// the resolved form.
	resolved, err := filepath.EvalSymlinks(trimmed)
	if err != nil {
		return nil, err
	}
	journalDir := filepath.Join(resolved, "service")
	if err := os.MkdirAll(journalDir, 0o700); err != nil {
		return nil, err
	}
	return &WorkspaceSet{
		Root:        resolved,
		JournalPath: filepath.Join(journalDir, "commands.json"),
		OutboxPath:  filepath.Join(journalDir, "outbox.json"),
		relays:      cleaned,
		created:     map[string]Workspace{},
		reports:     map[string]localindex.SyncReport{},
	}, nil
}

// Relays is the relay set every workspace in this run is configured against.
func (w *WorkspaceSet) Relays() []string {
	return append([]string(nil), w.relays...)
}

// CreateNamed builds one isolated workspace: a strict .manifest/workspace.json
// and a freshly migrated index.
//
// It goes through workspace.Initialize rather than writing the marker itself,
// so the corpus certifies the same publication path the product uses — marker
// written only after the index exists, and the index removed again if marker
// publication fails.
func (w *WorkspaceSet) CreateNamed(ctx context.Context, name, repository string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	trimmedName := strings.TrimSpace(name)
	if !workspaceNamePattern.MatchString(trimmedName) {
		return fmt.Errorf("workspace name %q must be a lowercase dashed identifier", name)
	}
	trimmedRepo := strings.TrimSpace(repository)
	if trimmedRepo == "" {
		return fmt.Errorf("workspace %s: a repository address is required", trimmedName)
	}

	w.mu.Lock()
	_, duplicate := w.created[trimmedName]
	w.mu.Unlock()
	if duplicate {
		return fmt.Errorf("workspace %s already exists", trimmedName)
	}

	root := filepath.Join(w.Root, trimmedName)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	result, err := workspace.Initialize(root, workspace.Config{
		Schema:         workspace.SchemaV1,
		RepositoryAddr: trimmedRepo,
		Relays:         w.Relays(),
		IndexPath:      workspace.DefaultIndexPath,
	}, workspace.InitOptions{
		InitializeIndex: func(path string) error {
			store, openErr := indexsqlite.Open(ctx, path, indexsqlite.Options{})
			if openErr != nil {
				return openErr
			}
			return store.Close()
		},
	})
	if err != nil {
		return fmt.Errorf("initialize workspace %s: %w", trimmedName, err)
	}

	created := Workspace{
		Name:       trimmedName,
		Root:       result.Root,
		Repository: result.Config.RepositoryAddr,
		IndexPath:  result.IndexPath,
		ConfigPath: result.ConfigPath,
		Relays:     w.Relays(),
	}
	w.mu.Lock()
	w.created[trimmedName] = created
	switch trimmedName {
	case SourceWorkspace:
		w.Source = created
	case DestinationWorkspace:
		w.Destination = created
	}
	w.mu.Unlock()
	return nil
}

// Named returns a previously created workspace.
func (w *WorkspaceSet) Named(name string) (Workspace, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	created, ok := w.created[strings.TrimSpace(name)]
	return created, ok
}

// Names lists every created workspace, sorted.
func (w *WorkspaceSet) Names() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	names := make([]string, 0, len(w.created))
	for name := range w.created {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// SyncUntilQualified runs the real verified refresh until the workspace holds
// complete, gap-free evidence for its repository.
//
// It waits for evidence rather than for time. Relay propagation is genuinely
// asynchronous, so an unqualified read is expected for a while and is not a
// product failure; the failure is an unqualified read that never resolves. The
// refresh runs with AllowIncomplete so an in-progress state is reported rather
// than raised, and the loop applies exactly the production completeness test.
// It never writes coverage itself: manufactured coverage would make a read
// look authoritative when nothing proved it.
func (w *WorkspaceSet) SyncUntilQualified(ctx context.Context, name string, minTasks, minComments int) error {
	target, ok := w.Named(name)
	if !ok {
		return fmt.Errorf("workspace %q was never created", name)
	}
	report, err := RefreshUntilQualified(ctx, IndexTarget{
		Name: target.Name, Repository: target.Repository, IndexPath: target.IndexPath,
		Relays: target.Relays, MinTasks: minTasks, MinComments: minComments,
	})
	if err != nil {
		return err
	}
	w.mu.Lock()
	w.reports[target.Name] = report
	w.mu.Unlock()
	return nil
}

// IndexTarget is one index the verified refresh maintains. It is a workspace's
// index in a scenario step and the coordinator's own indexed projection when
// the service must hold a graph before it can validate a mutation against it.
type IndexTarget struct {
	Name       string
	Repository string
	IndexPath  string
	Relays     []string
	// MinTasks is the number of tasks the refreshed projection must hold
	// before it is considered current.
	//
	// Coverage completeness alone does not mean "the mutation I just made is
	// visible": relay propagation is asynchronous, and a refresh can
	// legitimately report complete coverage of everything it has seen so far
	// while a just-published event has not arrived. A caller that is about to
	// read state it just wrote states how much of it it expects, so the wait
	// is for evidence rather than for time.
	MinTasks int
	// MinComments is the number of comments the refreshed projection must
	// hold, for the same reason and with the same discipline as MinTasks: a
	// comment is published as its own operation and arrives on its own
	// schedule, so a scenario that is about to read a comment it just wrote
	// states how many it expects rather than assuming the task count settled
	// the whole projection.
	MinComments int
}

// RefreshUntilQualified runs the real verified refresh until one index holds
// complete, gap-free evidence for its repository.
//
// It is the single implementation behind every refresh a live run performs, so
// the coordinator's index is brought current by exactly the path a deployment
// uses for it, and no caller can invent a cheaper definition of "synced".
func RefreshUntilQualified(ctx context.Context, target IndexTarget) (localindex.SyncReport, error) {
	if strings.TrimSpace(target.IndexPath) == "" || strings.TrimSpace(target.Repository) == "" {
		return localindex.SyncReport{}, fmt.Errorf("refresh %s: an index path and repository are required", target.Name)
	}
	ctx, cancel := withDefaultTimeout(ctx, DefaultSyncTimeout)
	defer cancel()

	store, err := indexsqlite.Open(ctx, target.IndexPath, indexsqlite.Options{})
	if err != nil {
		return localindex.SyncReport{}, fmt.Errorf("open index for %s: %w", target.Name, err)
	}
	defer func() { _ = store.Close() }()
	features := store.Features()

	dependencies := localindex.Dependencies{
		Store:         store,
		Relay:         indexer.NewDefaultNostrSource(),
		Authorizer:    localindex.NewPolicyAuthorizer(target.Relays),
		FTS5Available: features.FTS5Available,
		FTS5Enabled:   features.FTS5Enabled,
	}

	var last localindex.SyncReport
	projected, projectedComments := 0, 0
	for {
		report, refreshErr := localindex.Refresh(ctx, localindex.Config{
			Repository:          target.Repository,
			Relays:              target.Relays,
			IndexPath:           target.IndexPath,
			MaxEvents:           localindex.DefaultMaxEvents,
			ProtocolVersion:     localindex.DefaultProtocolVersion,
			MaterializerVersion: localindex.DefaultMaterializerVersion,
			AllowIncomplete:     true,
		}, dependencies)
		last = report
		if refreshErr != nil && !errors.Is(refreshErr, indexstore.ErrHistoryIncomplete) {
			return report, fmt.Errorf("refresh %s: %w", target.Name, refreshErr)
		}
		if qualified(report) {
			held, comments, countErr := countProjectedTasks(ctx, store, target.Repository)
			if countErr != nil {
				return report, fmt.Errorf("count projected tasks for %s: %w", target.Name, countErr)
			}
			if held >= target.MinTasks && comments >= target.MinComments {
				return report, nil
			}
			projected, projectedComments = held, comments
		}
		select {
		case <-ctx.Done():
			return last, fmt.Errorf("%s did not reach complete coverage of %d task(s) and %d comment(s) (state=%s reason=%s open_gaps=%d projected=%d projected_comments=%d): %w",
				target.Name, target.MinTasks, target.MinComments, last.Coverage.State, last.Coverage.Reason,
				len(last.Coverage.OpenGaps), projected, projectedComments, ctx.Err())
		case <-time.After(syncPollInterval):
		}
	}
}

// countProjectedTasks reports how many tasks, and how many comments across
// them, the active generation holds.
func countProjectedTasks(ctx context.Context, store indexstore.Store, repository string) (int, int, error) {
	count, comments := 0, 0
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !found {
			return err
		}
		snapshot, err := tx.RepositoryProjectionSnapshot(ctx, repository, generation)
		if err != nil {
			return err
		}
		count = len(snapshot.Tasks)
		comments = 0
		for _, task := range snapshot.Tasks {
			comments += len(task.Comments)
		}
		return nil
	})
	return count, comments, err
}

// Report returns the qualifying refresh evidence for a workspace, if it has
// one. Diagnostics record it so a passing run states what it proved, not only
// that it passed.
func (w *WorkspaceSet) Report(name string) (localindex.SyncReport, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	report, ok := w.reports[strings.TrimSpace(name)]
	return report, ok
}

// Diagnostics is the safe per-workspace projection for a diagnostic snapshot.
func (w *WorkspaceSet) Diagnostics() []WorkspaceDiagnostic {
	names := w.Names()
	diagnostics := make([]WorkspaceDiagnostic, 0, len(names))
	for _, name := range names {
		created, _ := w.Named(name)
		diagnostic := WorkspaceDiagnostic{Name: created.Name, Repository: created.Repository}
		if _, err := os.Stat(created.IndexPath); err == nil {
			diagnostic.IndexPresent = true
		}
		if report, ok := w.Report(name); ok {
			diagnostic.CoverageState = string(report.Coverage.State)
			diagnostic.OpenGaps = len(report.Coverage.OpenGaps)
			diagnostic.ActiveGeneration = report.ActiveGeneration
		}
		diagnostics = append(diagnostics, diagnostic)
	}
	return diagnostics
}

// Close removes the whole run directory, including every index and the durable
// service evidence.
func (w *WorkspaceSet) Close() error {
	if w == nil || w.Root == "" {
		return nil
	}
	return os.RemoveAll(w.Root)
}

// qualified is exactly the production completeness test. Restating it loosely
// here would let the corpus accept evidence the product would refuse.
func qualified(report localindex.SyncReport) bool {
	return !report.Incomplete &&
		report.Coverage.State == indexstore.CompletenessComplete &&
		len(report.Coverage.OpenGaps) == 0
}

func cleanRelays(relays []string) []string {
	seen := map[string]bool{}
	cleaned := make([]string, 0, len(relays))
	for _, relay := range relays {
		trimmed := strings.TrimSpace(relay)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		cleaned = append(cleaned, trimmed)
	}
	return cleaned
}
