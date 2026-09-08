package identity

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/identityadapter"
	"github.com/chebizarro/nostrig/internal/identitydaemon"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// The adapters between the daemon and the coordinator.
//
// These are the SHIPPED ones. internal/identityadapter holds the exact code
// `manifest identity daemon` runs, so the events this journey signs, the
// parents they name, the epoch they rotate to, and the gift-wrapped ContextVM
// envelope they travel in are all produced by production code rather than by a
// second implementation that agrees with it as long as somebody keeps both in
// step.
//
// Three things are supplied here, and each is supplied for a stated reason:
//
//   - journeyTransport replaces the relay hop. It is the one step that requires
//     a live relay, and replacing it is what makes the journey hermetic. It
//     unwraps nothing: it reads the same ContextVM request the coordinator would
//     read, ingests the signed events out of it through the REAL indexer, and
//     answers with the acknowledgement the coordinator would answer with --
//     which is then checked by the shipped cliapp.ValidateMutationACK.
//
//   - recordingSCIMProvisioner and recordingBindingPublisher observe. They
//     record what passed through and delegate every decision to the shipped
//     adapter. Nothing here builds an event.
//
//   - a deterministic clock, because the projected state this journey asserts
//     against is dated, and a wall-clock event in it would be refused for skew
//     by the very resolver the assertions run through.

// journeyClock is the instant source the shipped adapters build events at. It
// advances one second per reading so two operations prepared in the same test
// step cannot collide on a ContextVM correlation ID, which is derived from the
// instant.
type journeyClock struct {
	at    time.Time
	calls int
}

func (c *journeyClock) now() time.Time {
	c.calls++
	return c.at.Add(time.Duration(c.calls) * time.Second)
}

// adapterConfig wires the shipped adapters to this journey's authority seam,
// coordinator, and transport.
func (f *fixture) adapterConfig() identityadapter.Config {
	return identityadapter.Config{
		Signer:    f.authority,
		Runtime:   cliapp.NewRuntime(cliapp.Dependencies{}),
		Transport: journeyTransport{f: f},
		Recipient: f.coordinator,
		Timeout:   time.Minute,
		Now:       f.clock.now,
	}
}

// --- the transport seam -----------------------------------------------------

// journeyTransport is the coordinator, minus the relays.
//
// It reads the signed events out of the ContextVM request the shipped adapter
// prepared -- not out of a struct this test kept on the side -- and puts them
// through the real indexer. An operation whose envelope carried the wrong
// events, or none, materializes nothing here for exactly the reason it would
// materialize nothing in production.
type journeyTransport struct{ f *fixture }

func (t journeyTransport) Execute(_ context.Context, request cliapp.MutationRequest, prepared cliapp.PreparedMutation, _ nip34.Signer) (cliapp.MutationResult, error) {
	result := cliapp.MutationResult{
		Operation:      request.CLIOperation,
		RequestEventID: prepared.RequestEventID(), PublishedEventID: prepared.PublishedEventID(),
		CorrelationID: prepared.CorrelationID(), EvidenceIDs: []string{},
	}
	if t.f.transportStalls() {
		// The gift wrap never reached a relay. The prepared artifact is already
		// journaled, which is the crash window the resume exists for.
		return result, errors.New("relay unreachable")
	}
	params, err := contextVMParams(prepared.InnerEvent())
	if err != nil {
		return result, err
	}
	acknowledgement := map[string]any{}
	switch request.CLIOperation {
	case "identity-bind":
		event, err := paramEvent(params, "identity_binding_event")
		if err != nil {
			return result, err
		}
		t.f.ingest(event)
		acknowledgement["operation_id"] = event.ID.Hex()
		acknowledgement["identity_binding_event_id"] = event.ID.Hex()
	case "grant-issue", "grant-revoke":
		security, err := paramEvent(params, "security_event")
		if err != nil {
			return result, err
		}
		t.f.ingest(security)
		acknowledgement["operation_id"] = security.ID.Hex()
		if rotation, err := paramEvent(params, "rotation_event"); err == nil && rotation != nil {
			t.f.ingest(rotation)
			acknowledgement["rotation_event_id"] = rotation.ID.Hex()
			t.f.recordEpoch(rotation, paramEvents(params, "distribution_events"))
		}
	default:
		return result, errors.New("the journey transport was asked to publish " + request.CLIOperation)
	}
	encoded, err := json.Marshal(acknowledgement)
	if err != nil {
		return result, err
	}
	result.Acknowledged, result.Result = true, encoded
	// The shipped acknowledgement contract, run against the answer this
	// transport gave. A coordinator reply the CLI would refuse must be refused
	// here too, or the journey would be resting on an answer production never
	// accepts.
	if err := cliapp.ValidateMutationACK(request.CLIOperation, result.Result); err != nil {
		result.Error = err.Error()
		return result, err
	}
	return result, nil
}

// decodeEvent decodes one signed event out of stored bytes.
func decodeEvent(t *testing.T, raw []byte) *gonostr.Event {
	t.Helper()
	var event gonostr.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode published event: %v", err)
	}
	return &event
}

// artifactParams reads the ContextVM request parameters one published artifact
// carried, which is the exact request a coordinator would decode.
func artifactParams(t *testing.T, artifact identitydaemon.Artifact) map[string]json.RawMessage {
	t.Helper()
	params, err := contextVMParams(decodeEvent(t, artifact.InnerEventJSON))
	if err != nil {
		t.Fatalf("decode published ContextVM request: %v", err)
	}
	return params
}

// contextVMParams reads the parameters out of the prepared inner event, which
// is the exact request the coordinator would decode.
func contextVMParams(inner *gonostr.Event) (map[string]json.RawMessage, error) {
	if inner == nil {
		return nil, errors.New("the prepared artifact carries no inner ContextVM request")
	}
	var request struct {
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal([]byte(inner.Content), &request); err != nil {
		return nil, err
	}
	params := map[string]json.RawMessage{}
	if err := json.Unmarshal(request.Params, &params); err != nil {
		return nil, err
	}
	return params, nil
}

func paramEvent(params map[string]json.RawMessage, key string) (*gonostr.Event, error) {
	raw, ok := params[key]
	if !ok || len(raw) == 0 {
		return nil, errors.New("the ContextVM request carries no " + key)
	}
	var event gonostr.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		return nil, err
	}
	return &event, nil
}

func paramEvents(params map[string]json.RawMessage, key string) []*gonostr.Event {
	raw, ok := params[key]
	if !ok || len(raw) == 0 {
		return nil
	}
	var events []*gonostr.Event
	if json.Unmarshal(raw, &events) != nil {
		return nil
	}
	return events
}

// --- observers over the shipped adapters ------------------------------------

// recordingBindingPublisher delegates every decision to the shipped publisher
// and records what passed through, so the assertions can talk about artifacts
// without the harness owning their construction.
type recordingBindingPublisher struct {
	inner     *identityadapter.BindingPublisher
	published []identitydaemon.Artifact
}

func (p *recordingBindingPublisher) Prepare(ctx context.Context, binding protocol.IdentityBindingV1) (identitydaemon.Artifact, error) {
	return p.inner.Prepare(ctx, binding)
}

func (p *recordingBindingPublisher) Publish(ctx context.Context, artifact identitydaemon.Artifact) (identitydaemon.PublishResult, error) {
	p.published = append(p.published, copyArtifact(artifact))
	return p.inner.Publish(ctx, artifact)
}

func (p *recordingBindingPublisher) Materialized(ctx context.Context, binding protocol.IdentityBindingV1, generation string) (bool, error) {
	return p.inner.Materialized(ctx, binding, generation)
}

// recordingSCIMProvisioner is the same arrangement for the SCIM half. `stall`
// is not a decision either: it makes the TRANSPORT fail, which is where a relay
// failure actually happens.
type recordingSCIMProvisioner struct {
	inner     *identityadapter.SCIMProvisioner
	changes   []identitydaemon.SCIMChange
	published []identitydaemon.Artifact
	stall     bool
}

func (p *recordingSCIMProvisioner) Prepare(ctx context.Context, change identitydaemon.SCIMChange) (identitydaemon.SCIMPrepared, error) {
	p.changes = append(p.changes, change)
	return p.inner.Prepare(ctx, change)
}

func (p *recordingSCIMProvisioner) Publish(ctx context.Context, artifact identitydaemon.Artifact) (identitydaemon.PublishResult, error) {
	p.published = append(p.published, copyArtifact(artifact))
	return p.inner.Publish(ctx, artifact)
}

func (p *recordingSCIMProvisioner) Materialized(ctx context.Context, target identitydaemon.SCIMTarget) (bool, error) {
	return p.inner.Materialized(ctx, target)
}

// copyArtifact takes the bytes away from the caller, so a later byte-identity
// assertion compares what was actually sent rather than a slice somebody reused.
func copyArtifact(artifact identitydaemon.Artifact) identitydaemon.Artifact {
	stored := artifact
	stored.InnerEventJSON = append([]byte(nil), artifact.InnerEventJSON...)
	stored.GiftWrapEventJSON = append([]byte(nil), artifact.GiftWrapEventJSON...)
	return stored
}

// --- projection readers -----------------------------------------------------

func securityParents(snapshot indexstore.TeamPolicySnapshot, team string) []string {
	for _, record := range snapshot.TeamSecurity {
		if record.Key.Team == team {
			return indexstore.SortedUniqueStrings(append([]string(nil), record.Frontier...))
		}
	}
	return nil
}

func currentEpoch(snapshot indexstore.TeamPolicySnapshot, team string) uint64 {
	var epoch uint64
	for _, record := range snapshot.TeamSecurity {
		if record.Key.Team == team && record.Epoch > epoch {
			epoch = record.Epoch
		}
	}
	return epoch
}

// giftWrapRecipient is the only recipient a published envelope names in the
// clear. Reading it off the wrap rather than off a delivery struct is what
// makes the exclusion assertion a property of what was published.
func giftWrapRecipient(wrap *gonostr.Event) string {
	value, ok := nip34.TagFirst(wrap, "p")
	if !ok {
		return ""
	}
	return value
}

// requireRotationPayload decodes the rotation a transport observed.
func rotationEpoch(t *testing.T, rotation *gonostr.Event) uint64 {
	t.Helper()
	operation, err := protocol.ValidateOperationEvent(rotation)
	if err != nil {
		t.Fatalf("the published rotation is not a valid operation event: %v", err)
	}
	payload, err := protocol.DecodeSecurityOperation(*operation, int64(rotation.CreatedAt))
	if err != nil {
		t.Fatalf("the published rotation does not decode: %v", err)
	}
	rotationPayload, ok := payload.(protocol.TeamKeyRotationV1)
	if !ok {
		t.Fatal("the published rotation is not a team key rotation")
	}
	return rotationPayload.Epoch
}
