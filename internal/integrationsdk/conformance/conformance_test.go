package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/integrationsdk"
)

const brokenFixtureEnv = "NOSTRIG_RUN_BROKEN_ADAPTER_FIXTURE"

func TestFakeForgeWriterRecordsAnIsolatedWriteAndReceipt(t *testing.T) {
	fake := &FakeForgeWriter{Receipt: integrationsdk.ForgeWriteReceipt{ProviderID: "42", ProviderRevision: "rev-2"}}
	var _ integrationsdk.ForgeWriter = fake
	payload := json.RawMessage(`{"state":"closed"}`)
	receipt, err := fake.Write(context.Background(), integrationsdk.ForgeWrite{IdempotencyKey: "operation-1", OriginMarker: "nostrig:operation-1", Payload: payload})
	if err != nil || receipt != fake.Receipt || len(fake.Writes) != 1 {
		t.Fatalf("receipt=%#v writes=%d err=%v", receipt, len(fake.Writes), err)
	}
	payload[2] = 'X'
	if !json.Valid(fake.Writes[0].Payload) {
		t.Fatal("fake retained the caller payload buffer")
	}
}

func TestConformanceRejectsDeliberatelyBrokenAdapter(t *testing.T) {
	if os.Getenv(brokenFixtureEnv) == "1" {
		RunObservationSource(t, func(*testing.T) Driver { return &brokenDriver{scenario: Baseline} })
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestConformanceRejectsDeliberatelyBrokenAdapter$", "-test.v")
	cmd.Env = append(os.Environ(), brokenFixtureEnv+"=1")
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("deliberately broken adapter passed conformance")
	}
	if !strings.Contains(string(output), "duplicate_and_reordered_observations") {
		t.Fatalf("negative fixture failed for the wrong reason:\n%s", output)
	}
}

type brokenDriver struct {
	scenario Scenario
	contacts []string
}

func (d *brokenDriver) Source(generation string) integrationsdk.ObservationSource {
	return brokenSource{driver: d, generation: generation}
}
func (d *brokenDriver) SetScenario(s Scenario) { d.scenario = s }
func (d *brokenDriver) ResetContacts()         { d.contacts = nil }
func (d *brokenDriver) ContactedOrigins() []string {
	return append([]string(nil), d.contacts...)
}
func (d *brokenDriver) ConfiguredOrigins() []string { return []string{"fixture://configured"} }
func (d *brokenDriver) Secret() string              { return "" }
func (d *brokenDriver) Close()                      {}

type brokenSource struct {
	driver     *brokenDriver
	generation string
}

func (s brokenSource) Poll(_ context.Context, cursor integrationsdk.Cursor) (integrationsdk.ObservationBatch, error) {
	s.driver.contacts = append(s.driver.contacts, "fixture://configured")
	var state struct {
		Position string `json:"position"`
	}
	if err := integrationsdk.DecodeCursor(cursor, integrationsdk.CursorGeneration(s.generation), &state); err != nil {
		return integrationsdk.ObservationBatch{Cursor: cursor}, err
	}
	if s.driver.scenario == PartialTraversal {
		return integrationsdk.ObservationBatch{Cursor: "broken-advanced"}, errors.New("partial traversal")
	}
	observation := integrationsdk.Observation{
		LogicalKey: "commit:one",
		Reference:  integrationsdk.SourceReference{Binding: "fixture", ExternalID: "commit:one", Revision: "one", Digest: "one"},
		ObservedAt: time.Unix(1, 0).UTC(), Payload: []byte(`{"commit_sha":"0123456"}`),
	}
	state.Position = "one"
	next, _ := integrationsdk.EncodeCursor(integrationsdk.CursorGeneration(s.generation), state)
	batch := integrationsdk.ObservationBatch{Observations: []integrationsdk.Observation{observation}, Cursor: next}
	if s.driver.scenario == DuplicateReordered {
		batch.Observations = append(batch.Observations, observation)
	}
	if s.driver.scenario == NotModified {
		batch.Cursor, batch.Unchanged = cursor, true
	}
	return batch, nil
}
