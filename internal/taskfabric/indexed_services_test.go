package taskfabric

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
)

// The coordinator and the integration API answer reads from one composition.
// Copying this wiring into a second binary is how a read comes to behave
// differently depending on which process served it, so every read service the
// handler exposes must be attached here rather than assembled by a caller.
func TestAttachIndexedReadServicesLeavesNoReaderUnattached(t *testing.T) {
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	handler := &Handler{Audit: discardAudit{}}
	services := AttachIndexedReadServices(handler, store)

	// Named individually rather than reflected over the whole handler: this
	// struct also holds mutation preparers, and a rule that demanded every
	// field be non-nil would force a read-only deployment to attach a signer.
	readers := map[string]any{
		"TaskReads":              handler.TaskReads,
		"Projects":               handler.Projects,
		"ProjectGraph":           handler.ProjectGraph,
		"ProjectResolver":        handler.ProjectResolver,
		"Cycles":                 handler.Cycles,
		"CycleResolver":          handler.CycleResolver,
		"SavedViews":             handler.SavedViews,
		"SavedViewRuns":          handler.SavedViewRuns,
		"SavedViewDeltas":        handler.SavedViewDeltas,
		"ViewIntents":            handler.ViewIntents,
		"Intakes":                handler.Intakes,
		"Templates":              handler.Templates,
		"WorkflowConfigurations": handler.WorkflowConfigurations,
		"WorkflowResolver":       handler.WorkflowResolver,
		"NotificationState":      handler.NotificationState,
		"Inboxes":                handler.Inboxes,
		"TeamPolicyQueries":      handler.TeamPolicyQueries,
	}
	for name, reader := range readers {
		value := reflect.ValueOf(reader)
		if !value.IsValid() || (value.Kind() == reflect.Ptr && value.IsNil()) {
			t.Errorf("%s was not attached by the shared composition", name)
		}
	}

	// The returned repositories are the attached ones. A caller that also
	// prepares mutations must take its compare-and-swap basis from the reader
	// the read surface answers from, or a get and the update that follows it
	// could see different revisions.
	if handler.Projects != IndexstoreProjectStateRepository(services.Projects) {
		t.Error("the returned project reader is not the attached one")
	}
	if handler.SavedViews != IndexstoreSavedViewStateRepository(services.SavedViews) {
		t.Error("the returned saved-view reader is not the attached one")
	}
	if handler.Intakes != IndexstoreIntakeStateRepository(services.Intakes) {
		t.Error("the returned intake reader is not the attached one")
	}
	if services.Store != indexstore.Store(store) {
		t.Error("the composition reports a different store from the one it attached")
	}
}

// A composition over no store attaches nothing, and a nil reader refuses rather
// than reporting that a repository has nothing in it.
func TestAttachIndexedReadServicesWithoutAStoreAttachesNothing(t *testing.T) {
	handler := &Handler{Audit: discardAudit{}}
	AttachIndexedReadServices(handler, nil)
	if handler.TaskReads != nil || handler.Projects != nil || handler.SavedViews != nil {
		t.Fatal("a composition with no store attached a reader")
	}
}
