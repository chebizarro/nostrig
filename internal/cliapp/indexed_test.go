package cliapp

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

type stubStore struct {
	indexstore.Store
	closed bool
}

func (s *stubStore) Close() error {
	s.closed = true
	return nil
}

type stubOpener struct {
	store *stubStore
	err   error
	path  string
}

func (o *stubOpener) OpenReadOnly(_ context.Context, path string) (indexstore.Store, error) {
	o.path = path
	if o.err != nil {
		return nil, o.err
	}
	return o.store, nil
}

func validResolvedRead() ResolvedIndexedRead {
	return ResolvedIndexedRead{RepositoryAddr: "30617:abc:repo", IndexPath: "/tmp/index.db", Timeout: time.Second}
}

func TestWithIndexedStoreValidatesRequiredConfiguration(t *testing.T) {
	runtime := NewRuntime(Dependencies{StoreOpener: &stubOpener{store: &stubStore{}}})
	noop := func(context.Context, indexstore.Store) error { return nil }

	cases := []struct {
		name     string
		resolved ResolvedIndexedRead
		want     ErrorKind
	}{
		{"missing repository", ResolvedIndexedRead{IndexPath: "/tmp/i.db", Timeout: time.Second}, ErrorUsage},
		{"missing index", ResolvedIndexedRead{RepositoryAddr: "r", Timeout: time.Second}, ErrorIncomplete},
		{"non-positive timeout", ResolvedIndexedRead{RepositoryAddr: "r", IndexPath: "/tmp/i.db"}, ErrorUsage},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			err := runtime.WithIndexedStore(context.Background(), testCase.resolved, noop)
			if got := Classify(err); got != testCase.want {
				t.Fatalf("Classify = %q, want %q (err %v)", got, testCase.want, err)
			}
		})
	}
}

func TestWithIndexedStoreClosesTheStoreAndBoundsTheContext(t *testing.T) {
	store := &stubStore{}
	runtime := NewRuntime(Dependencies{StoreOpener: &stubOpener{store: store}})

	var hadDeadline bool
	err := runtime.WithIndexedStore(context.Background(), validResolvedRead(), func(ctx context.Context, got indexstore.Store) error {
		_, hadDeadline = ctx.Deadline()
		if got != indexstore.Store(store) {
			t.Error("callback must receive the opened store")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithIndexedStore: %v", err)
	}
	if !hadDeadline {
		t.Error("the invocation context must be bounded by the timeout")
	}
	if !store.closed {
		t.Error("the store must be closed before returning")
	}
}

func TestWithIndexedStoreClassifiesIntegrityAndUnavailableIndexes(t *testing.T) {
	integrity := NewRuntime(Dependencies{StoreOpener: &stubOpener{err: indexstore.ErrIntegrityViolation}})
	err := integrity.WithIndexedStore(context.Background(), validResolvedRead(), func(context.Context, indexstore.Store) error { return nil })
	if got := Classify(err); got != ErrorIntegrity {
		t.Errorf("Classify = %q, want integrity", got)
	}

	missing := NewRuntime(Dependencies{StoreOpener: &stubOpener{err: errors.New("no such file")}})
	err = missing.WithIndexedStore(context.Background(), validResolvedRead(), func(context.Context, indexstore.Store) error { return nil })
	if got := Classify(err); got != ErrorIncomplete {
		t.Errorf("Classify = %q, want incomplete", got)
	}
}

func TestWithIndexedStoreRequiresACallback(t *testing.T) {
	runtime := NewRuntime(Dependencies{StoreOpener: &stubOpener{store: &stubStore{}}})
	if got := Classify(runtime.WithIndexedStore(context.Background(), validResolvedRead(), nil)); got != ErrorUsage {
		t.Fatalf("Classify = %q, want usage", got)
	}
}

func TestWorkspaceOverridesPreserveExplicitPresence(t *testing.T) {
	overrides := WorkspaceOverrides(WorkspaceOverrideRequest{RepositoryAddrSet: true})
	if overrides.RepositoryAddr == nil || *overrides.RepositoryAddr != "" {
		t.Fatal("an explicitly supplied empty repository must stay visible to strict validation")
	}
	if overrides.Relays != nil || overrides.SignerRef != nil || overrides.IndexPath != nil {
		t.Fatal("unset fields must remain absent")
	}
}
