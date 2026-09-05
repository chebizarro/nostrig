// Package conformance provides the reusable version-1 adapter conformance
// suite. Adapter tests supply a Driver backed by their normal source
// constructor and a provider fixture server.
package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/chebizarro/nostrig/internal/integrationsdk"
)

type Scenario string

const (
	Baseline           Scenario = "baseline"
	PartialTraversal   Scenario = "partial_traversal"
	DuplicateReordered Scenario = "duplicate_reordered"
	NotModified        Scenario = "not_modified"
	SecretExposure     Scenario = "secret_exposure"
)

// Driver adapts a provider fixture server to the common suite. Source must
// construct the real adapter under test. Calling Source twice with the same
// generation simulates restart; a different generation simulates changed
// public adapter configuration.
type Driver interface {
	Source(generation string) integrationsdk.ObservationSource
	SetScenario(Scenario)
	ResetContacts()
	ContactedOrigins() []string
	ConfiguredOrigins() []string
	Secret() string
	Close()
}

type Factory func(*testing.T) Driver

// RunObservationSource runs every version-1 read-side conformance case.
func RunObservationSource(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("cursor rollback after partial traversal", func(t *testing.T) {
		driver := factory(t)
		defer driver.Close()
		source := driver.Source("generation-a")
		first := pollOK(t, source, "")
		driver.SetScenario(PartialTraversal)
		failed, err := source.Poll(context.Background(), first.Cursor)
		if err == nil {
			t.Fatal("partial traversal succeeded")
		}
		if failed.Cursor != first.Cursor || len(failed.Observations) != 0 {
			t.Fatalf("failed traversal returned cursor/data: %#v", failed)
		}
	})
	t.Run("duplicate and reordered observations", func(t *testing.T) {
		driver := factory(t)
		defer driver.Close()
		baseline := pollOK(t, driver.Source("generation-a"), "")
		driver.SetScenario(DuplicateReordered)
		got := pollOK(t, driver.Source("generation-a"), "")
		assertEquivalent(t, baseline.Observations, got.Observations)
	})
	t.Run("restart resume", func(t *testing.T) {
		driver := factory(t)
		defer driver.Close()
		first := pollOK(t, driver.Source("generation-a"), "")
		driver.SetScenario(NotModified)
		resumed := pollOK(t, driver.Source("generation-a"), first.Cursor)
		if !resumed.Unchanged || resumed.Cursor != first.Cursor {
			t.Fatalf("restart did not resume unchanged: %#v", resumed)
		}
	})
	t.Run("secret redaction", func(t *testing.T) {
		driver := factory(t)
		defer driver.Close()
		secret := driver.Secret()
		if secret == "" {
			t.Skip("adapter has no credential")
		}
		driver.SetScenario(SecretExposure)
		batch, err := driver.Source("generation-a").Poll(context.Background(), "")
		raw, _ := json.Marshal(batch)
		combined := string(raw)
		if err != nil {
			combined += err.Error()
		}
		if strings.Contains(combined, secret) {
			t.Fatal("adapter exposed fixture secret")
		}
	})
	t.Run("stale generation rejection", func(t *testing.T) {
		driver := factory(t)
		defer driver.Close()
		first := pollOK(t, driver.Source("generation-a"), "")
		_, err := driver.Source("generation-b").Poll(context.Background(), first.Cursor)
		if !errors.Is(err, integrationsdk.ErrStaleGeneration) {
			t.Fatalf("stale cursor error = %v", err)
		}
	})
	t.Run("network boundary", func(t *testing.T) {
		driver := factory(t)
		defer driver.Close()
		driver.ResetContacts()
		pollOK(t, driver.Source("generation-a"), "")
		configured := stringSet(driver.ConfiguredOrigins())
		contacts := driver.ContactedOrigins()
		if len(contacts) == 0 {
			t.Fatal("fixture observed no adapter network boundary")
		}
		for _, origin := range contacts {
			if !configured[origin] {
				t.Fatalf("unconfigured origin contacted: %s", origin)
			}
		}
	})
	t.Run("304 no change", func(t *testing.T) {
		driver := factory(t)
		defer driver.Close()
		source := driver.Source("generation-a")
		first := pollOK(t, source, "")
		driver.SetScenario(NotModified)
		second := pollOK(t, source, first.Cursor)
		if !second.Unchanged || second.Cursor != first.Cursor {
			t.Fatalf("not-modified poll changed state: %#v", second)
		}
	})
}

func pollOK(t *testing.T, source integrationsdk.ObservationSource, cursor integrationsdk.Cursor) integrationsdk.ObservationBatch {
	t.Helper()
	batch, err := source.Poll(context.Background(), cursor)
	if err != nil {
		t.Fatal(err)
	}
	if batch.Cursor == "" {
		t.Fatal("complete traversal returned an empty cursor")
	}
	return batch
}

func assertEquivalent(t *testing.T, want, got []integrationsdk.Observation) {
	t.Helper()
	canonical := func(values []integrationsdk.Observation) ([]string, bool) {
		seen := map[integrationsdk.LogicalKey]bool{}
		out := make([]string, 0, len(values))
		for _, value := range values {
			if value.LogicalKey == "" || seen[value.LogicalKey] {
				return nil, false
			}
			seen[value.LogicalKey] = true
			out = append(out, fmt.Sprintf("%s\x00%s\x00%s", value.LogicalKey, value.Reference.Revision, value.Reference.Digest))
		}
		sort.Strings(out)
		return out, true
	}
	left, leftOK := canonical(want)
	right, rightOK := canonical(got)
	if !leftOK || !rightOK || strings.Join(left, "\n") != strings.Join(right, "\n") {
		t.Fatalf("observation identity differs after duplicate/reorder: want=%v got=%v", left, right)
	}
}

func stringSet(values []string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, value := range values {
		out[value] = true
	}
	return out
}

// FakeForgeWriter is a concurrency-safe harness fake and performs no I/O.
type FakeForgeWriter struct {
	mu      sync.Mutex
	Writes  []integrationsdk.ForgeWrite
	Receipt integrationsdk.ForgeWriteReceipt
	Err     error
}

func (f *FakeForgeWriter) Write(ctx context.Context, write integrationsdk.ForgeWrite) (integrationsdk.ForgeWriteReceipt, error) {
	if err := ctx.Err(); err != nil {
		return integrationsdk.ForgeWriteReceipt{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	write.Payload = append(json.RawMessage(nil), write.Payload...)
	f.Writes = append(f.Writes, write)
	return f.Receipt, f.Err
}

// ForgeWriterDriver adapts a real writer and fixture server to the reusable
// write-side invariant suite.
type ForgeWriterDriver interface {
	Writer() integrationsdk.ForgeWriter
	Write(kind string) integrationsdk.ForgeWrite
	PostCount(kind string) int
	PostedBodies() []string
	SetFailure(bool)
	Secret() string
	Close()
}

type ForgeWriterFactory func(*testing.T) ForgeWriterDriver

func RunForgeWriterSuite(t *testing.T, factory ForgeWriterFactory) {
	t.Helper()
	for _, kind := range []string{integrationsdk.ForgeWriteComment, integrationsdk.ForgeWriteStatus} {
		t.Run(kind+" idempotency and marker", func(t *testing.T) {
			driver := factory(t)
			defer driver.Close()
			write := driver.Write(kind)
			first, err := driver.Writer().Write(context.Background(), write)
			if err != nil {
				t.Fatal(err)
			}
			second, err := driver.Writer().Write(context.Background(), write)
			if err != nil {
				t.Fatal(err)
			}
			if first.ProviderID == "" || first.ProviderRevision == "" || first != second {
				t.Fatalf("receipts first=%#v second=%#v", first, second)
			}
			if driver.PostCount(kind) != 1 {
				t.Fatalf("posts=%d", driver.PostCount(kind))
			}
			found := false
			for _, body := range driver.PostedBodies() {
				if strings.Contains(body, write.OriginMarker) || strings.Contains(body, integrationsdk.StatusDescription(write.IdempotencyKey)) {
					found = true
				}
			}
			if !found {
				t.Fatal("provider write omitted machine-readable origin marker")
			}
		})
	}
	t.Run("secret redaction", func(t *testing.T) {
		driver := factory(t)
		defer driver.Close()
		driver.SetFailure(true)
		receipt, err := driver.Writer().Write(context.Background(), driver.Write(integrationsdk.ForgeWriteComment))
		raw, _ := json.Marshal(receipt)
		combined := string(raw)
		if err != nil {
			combined += err.Error()
		}
		if strings.Contains(combined, driver.Secret()) {
			t.Fatal("writer exposed fixture secret")
		}
	})
}
