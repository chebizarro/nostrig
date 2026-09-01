package taskfabric

import (
	"context"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type testFormulaState struct{ record *indexstore.FormulaRecord }

func (s testFormulaState) LoadFormula(context.Context, indexstore.FormulaKey) (*indexstore.FormulaRecord, error) {
	return s.record, nil
}

func TestFormulaPublicationPreservesCallerSignedEntityAndCAS(t *testing.T) {
	signer, err := nip34.NewPrivateKeySigner(gonostr.Generate().Hex())
	if err != nil {
		t.Fatal(err)
	}
	pubkey, err := signer.GetPublicKey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	repository := nip34.RepoAddress(pubkey.Hex(), "test")
	formula, err := protocol.CanonicalFormulaV1(protocol.FormulaV1{Schema: protocol.SchemaFormulaV1, FormulaID: "build", Name: "Build", Category: protocol.FormulaCategoryWork, Steps: []protocol.FormulaStepV1{{Key: "root", Title: "Root"}}}, repository)
	if err != nil {
		t.Fatal(err)
	}
	event, err := nip34.BuildFormulaEntityEvent(formula, repository, time.Unix(100, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err = signer.SignEvent(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	preparer := FormulaMutationPreparer{State: testFormulaState{}}
	request := FormulaPublishRequest{Repository: repository, SignedEntity: *event, CommandID: strings.Repeat("a", 64), CommandSigner: event.PubKey.Hex()}
	bundle, err := preparer.PrepareFormulaPublish(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.ResourceKind != ResourceKindFormula || bundle.EntityEvent == nil || bundle.EntityEvent.ID != event.ID || bundle.EntityEvent.Content != event.Content || len(bundle.Operations) != 0 || bundle.ResultFormula == nil {
		t.Fatalf("bundle=%#v", bundle)
	}
	publications := signedPublicationBundle(bundle)
	if len(publications.Events) != 1 || publications.Events[0].DependsOnStage != "" || publications.Events[0].Event.ID != event.ID {
		t.Fatalf("publications=%#v", publications)
	}
	current := &indexstore.FormulaRecord{Key: indexstore.FormulaKey{Repository: repository, FormulaID: formula.FormulaID}, EventID: strings.Repeat("b", 64)}
	preparer.State = testFormulaState{record: current}
	if _, err = preparer.PrepareFormulaPublish(context.Background(), request); err == nil {
		t.Fatal("missing expected event ID accepted")
	}
	request.ExpectedEventID = current.EventID
	if _, err = preparer.PrepareFormulaPublish(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	request.CommandSigner = gonostr.Generate().Public().Hex()
	if _, err = preparer.PrepareFormulaPublish(context.Background(), request); err == nil {
		t.Fatal("wrong command signer accepted")
	}
}
