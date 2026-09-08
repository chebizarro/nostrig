package identityadapter

import (
	"context"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/identitydaemon"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// The refusal paths the identity acceptance journey cannot reach.
//
// The journey drives every successful path through this package against a real
// index and a real daemon, which is where the behaviour is actually proven.
// What it cannot reach is what happens when the journal hands back something it
// should not, or when a caller forgets to supply a transport -- both of which
// are only observable at a boundary the journey never crosses.

func testSigner(t *testing.T) *nip34.PrivateKeySigner {
	t.Helper()
	key := gonostr.SecretKey{}
	key[31] = 33
	signer, err := nip34.NewPrivateKeySigner(key.Hex())
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func testRecipient() string {
	key := gonostr.SecretKey{}
	key[31] = 34
	return key.Public().Hex()
}

// preparedArtifact builds one genuinely signed and wrapped transport artifact,
// so the assertions below fail for the reason they name rather than because the
// bytes were never valid.
func preparedArtifact(t *testing.T, config Config, operation string) identitydaemon.Artifact {
	t.Helper()
	command, err := cliapp.BuildMutationCommand(operation, config.Recipient,
		map[string]any{"repo_addr": "30617:" + strings.Repeat("a", 64) + ":manifest", "team": "team"},
		time.Unix(1_700_000_000, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := config.prepareArtifact(context.Background(), operation, command, nil)
	if err != nil {
		t.Fatal(err)
	}
	return artifact
}

// A journaled artifact naming an operation this provisioner never issues is
// refused rather than published.
//
// The journal is owner-local state on disk. If it is ever edited, or a future
// daemon writes an operation this one does not understand, the failure has to
// be a refusal: publishing it would mean signing the identity authority's name
// onto a command nobody here decided to send.
func TestAJournaledSCIMArtifactWithAForeignOperationIsRefused(t *testing.T) {
	config := Config{
		Signer: testSigner(t), Runtime: cliapp.NewRuntime(cliapp.Dependencies{}),
		Transport: refusingTransport{t: t}, Recipient: testRecipient(),
	}
	provisioner := NewSCIMProvisioner(config, nil, "repository", "policy", "policy-event")

	artifact := preparedArtifact(t, config, "grant-issue")
	artifact.Operation = "task-claim"

	if _, err := provisioner.Publish(context.Background(), artifact); err == nil {
		t.Fatal("a journaled artifact naming a foreign operation was published")
	} else if !strings.Contains(err.Error(), "stored SCIM artifact operation is invalid") {
		t.Fatalf("the refusal does not name the stored operation: %v", err)
	}
}

// A tampered journal entry is refused before anything is published.
//
// RestorePreparedMutation proves the stored identifiers still match the stored
// bytes; this asserts the adapter actually runs it rather than trusting the
// artifact's own fields.
func TestATamperedJournalEntryIsRefusedBeforePublication(t *testing.T) {
	config := Config{
		Signer: testSigner(t), Runtime: cliapp.NewRuntime(cliapp.Dependencies{}),
		Transport: refusingTransport{t: t}, Recipient: testRecipient(),
	}
	provisioner := NewSCIMProvisioner(config, nil, "repository", "policy", "policy-event")

	artifact := preparedArtifact(t, config, "grant-issue")
	artifact.RequestEventID = strings.Repeat("b", 64)

	if _, err := provisioner.Publish(context.Background(), artifact); err == nil {
		t.Fatal("an artifact whose stored request ID does not match its bytes was published")
	}

	publisher := NewBindingPublisher(config, nil, "generation")
	binding := preparedArtifact(t, config, "identity-bind")
	binding.GiftWrapEventJSON = append([]byte(nil), []byte(`{"kind":1}`)...)
	if _, err := publisher.Publish(context.Background(), binding); err == nil {
		t.Fatal("a binding artifact whose gift wrap was replaced was published")
	}
}

// A Config with no transport uses the shipped relay transport.
//
// The default matters: a nil transport that silently did nothing would make a
// misconfigured daemon look like one that published successfully.
func TestTheDefaultTransportIsTheShippedRelayTransport(t *testing.T) {
	config := Config{
		Signer: testSigner(t), Runtime: cliapp.NewRuntime(cliapp.Dependencies{}), Recipient: testRecipient(),
	}
	if _, ok := config.transport().(RelayTransport); !ok {
		t.Fatalf("the default transport is %T, not the shipped RelayTransport", config.transport())
	}
	// And it really is wired to the runtime: with no relays configured, the
	// shipped path refuses rather than reporting a publication.
	artifact := preparedArtifact(t, config, "identity-bind")
	result, err := NewBindingPublisher(config, nil, "generation").Publish(context.Background(), artifact)
	if err == nil {
		t.Fatal("publication with no relay configured was reported as an attempt that could succeed")
	}
	if result.Acknowledged {
		t.Fatal("a refused publication was acknowledged")
	}
	if !strings.Contains(err.Error(), "relay") {
		t.Fatalf("the refusal does not name the missing relay: %v", err)
	}
}

// refusingTransport fails the test if it is ever reached: every case above must
// refuse before publication.
type refusingTransport struct{ t *testing.T }

func (r refusingTransport) Execute(context.Context, cliapp.MutationRequest, cliapp.PreparedMutation, nip34.Signer) (cliapp.MutationResult, error) {
	r.t.Helper()
	r.t.Fatal("the transport was reached; the artifact should have been refused before publication")
	return cliapp.MutationResult{}, nil
}
