package taskfabric

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// The gateway answers canonical, non-mutating methods and nothing else. A
// mutation reached through a read path would publish nothing and report
// success, and an alias would let a caller address a capability by a name no
// grant scope may name.
func TestProjectedReadGatewayRefusesAnythingButCanonicalReads(t *testing.T) {
	service := ProjectedReadService{Handler: &Handler{Audit: discardAudit{}}}
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0).UTC()
	repository := "30617:" + strings.Repeat("a", 64) + ":manifest"

	for name, method := range map[string]string{
		"mutation":        "task/create",
		"alias":           "queue/dequeue",
		"unknown":         "task/nonesuch",
		"unanswered read": "memory/list",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := service.Execute(ctx, ProjectedReadRequest{
				Method: method, Params: map[string]any{"repo_addr": repository}, Caller: "caller", At: now,
			})
			if !errors.Is(err, ErrProjectedReadUnsupported) {
				t.Fatalf("%s (%s) was not refused as unsupported: %v", name, method, err)
			}
		})
	}

	// An evaluation instant is required: a read whose answer depends on the
	// clock -- a cycle phase, an intake SLA -- must not silently take one.
	if _, err := service.Execute(ctx, ProjectedReadRequest{
		Method: "cycle/list", Params: map[string]any{"repo_addr": repository}, Caller: "caller",
	}); err == nil {
		t.Fatal("a projected read with no evaluation instant was accepted")
	}
}

// A parameter the method does not declare is one the dispatcher reads nowhere:
// accepted, answered, and silently ignored. That is the same defect class the
// bd parameter rules close on the mutation surface.
func TestProjectedReadGatewayRefusesUndeclaredAndMissingParameters(t *testing.T) {
	service := ProjectedReadService{Handler: &Handler{Audit: discardAudit{}}}
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0).UTC()
	repository := "30617:" + strings.Repeat("a", 64) + ":manifest"

	if _, err := service.Execute(ctx, ProjectedReadRequest{
		Method: "task/list", Caller: "caller", At: now,
		Params: map[string]any{"repo_addr": repository, "not_a_parameter": "x"},
	}); err == nil || !strings.Contains(err.Error(), "not_a_parameter") {
		t.Fatalf("an undeclared parameter was accepted: %v", err)
	}
	if _, err := service.Execute(ctx, ProjectedReadRequest{
		Method: "task/get", Caller: "caller", At: now,
		Params: map[string]any{"repo_addr": repository},
	}); err == nil || !strings.Contains(err.Error(), "task_id") {
		t.Fatalf("a missing required parameter was accepted: %v", err)
	}
}

// Every method the gateway advertises must be one it answers, and every
// canonical task read must be advertised. A published scope the gateway does
// not serve sends an integration to request a grant that buys it nothing.
func TestProjectedReadMethodsAreExactlyTheAnsweredReads(t *testing.T) {
	advertised := map[string]bool{}
	for _, method := range ProjectedReadMethods() {
		if advertised[method] {
			t.Fatalf("%s is advertised twice", method)
		}
		advertised[method] = true
		descriptor, ok := methodDescriptor(method)
		if !ok {
			t.Fatalf("%s is advertised but not registered", method)
		}
		if descriptor.Mutation != MutationNone {
			t.Errorf("%s is advertised as a read but declares mutation %q", method, descriptor.Mutation)
		}
		if descriptor.Name != method {
			t.Errorf("%s is advertised under a non-canonical name", method)
		}
	}
	for _, method := range []string{
		"task/get", "task/list", "task/search", "task/history", "task/graph",
		"project/get", "project/list", "cycle/get", "cycle/list",
		"view/get", "view/list", "view/run", "intake/show", "intake/list",
	} {
		if !advertised[method] {
			t.Errorf("%s is not answerable through the projected read gateway", method)
		}
	}
}

// limitedSavedViewState reproduces the store's own limiting semantics: the
// query's Limit bounds the scan, exactly as the SQL LIMIT does. A stub that
// ignored the limit could not see the defect this test closes.
type limitedSavedViewState struct {
	list []indexstore.SavedViewRecord
}

func (s *limitedSavedViewState) LoadSavedView(context.Context, string, string) (indexstore.SavedViewRecord, bool, error) {
	return indexstore.SavedViewRecord{}, false, nil
}

func (s *limitedSavedViewState) LoadSavedViewRevision(context.Context, string, string) (indexstore.SavedViewRecord, bool, error) {
	return indexstore.SavedViewRecord{}, false, nil
}

func (s *limitedSavedViewState) ListSavedViews(_ context.Context, query indexstore.SavedViewQuery) ([]indexstore.SavedViewRecord, error) {
	if query.Limit > 0 && len(s.list) > query.Limit {
		return s.list[:query.Limit], nil
	}
	return s.list, nil
}

// A listing's page size bounds what the caller may see, never what the store
// scanned.
//
// Pushing the requested limit into the store let rows the caller may not see
// consume the page before anybody checked whether they were visible: a listing
// bounded at two returned one, and the shortfall was exactly a count of
// somebody else's personal views.
func TestSavedViewListingAppliesVisibilityBeforeTheRequestedLimit(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	hidden := f.view(t, f.other, protocol.ViewScopePersonal, "aaa-theirs", "")
	first := f.view(t, f.owner, protocol.ViewScopePersonal, "bbb-mine", "")
	second := f.view(t, f.owner, protocol.ViewScopePersonal, "ccc-mine", "")
	state := &limitedSavedViewState{list: []indexstore.SavedViewRecord{
		f.record(t, hidden, strings.Repeat("1", 64)),
		f.record(t, first, strings.Repeat("2", 64)),
		f.record(t, second, strings.Repeat("3", 64)),
	}}
	handler := &Handler{SavedViews: state}

	result, err := handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/list"),
		map[string]any{"repo_addr": f.repository, "limit": "2"}, f.owner, f.at)
	if err != nil {
		t.Fatal(err)
	}
	listing := result.(SavedViewListResult)
	if len(listing.Views) != 2 {
		t.Fatalf("a page bounded at two returned %d visible views; an invisible row consumed the page", len(listing.Views))
	}
	for _, view := range listing.Views {
		if view.Owner != f.owner {
			t.Fatalf("the listing exposed a view owned by %s", view.Owner)
		}
	}
}

// A scan that hits its bound before the visible page is filled is a prefix of
// an unknown remainder. Returning it as though it were the whole answer is the
// silent truncation the bound exists to make visible.
func TestSavedViewListingRefusesWhenTheScanBoundIsReachedFirst(t *testing.T) {
	f := newSavedViewFixture(t)
	ctx := context.Background()
	records := make([]indexstore.SavedViewRecord, 0, savedViewVisibilityScanLimit)
	hidden := f.record(t, f.view(t, f.other, protocol.ViewScopePersonal, "theirs", ""), strings.Repeat("1", 64))
	for len(records) < savedViewVisibilityScanLimit {
		records = append(records, hidden)
	}
	handler := &Handler{SavedViews: &limitedSavedViewState{list: records}}

	_, err := handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/list"),
		map[string]any{"repo_addr": f.repository, "limit": "5"}, f.owner, f.at)
	if !errors.Is(err, indexstore.ErrHygieneScanLimit) {
		t.Fatalf("a bounded scan was reported as a complete listing: %v", err)
	}
	// A requested page larger than the scan bound is refused outright rather
	// than accepted and then quietly truncated.
	if _, err := handler.dispatchSavedViewQuery(ctx, viewQueryDescriptor(t, "view/list"),
		map[string]any{"repo_addr": f.repository, "limit": "10001"}, f.owner, f.at); err == nil {
		t.Fatal("a page larger than the scan bound was accepted")
	}
}
