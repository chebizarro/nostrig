package nostr

import (
	"context"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

type intakeEventFixture struct {
	submitterKey gonostr.SecretKey
	submitter    string
	owner        string
	repository   string
	policy       string
	policyEvent  string
	intakeID     string
}

func newIntakeEventFixture(t *testing.T) intakeEventFixture {
	t.Helper()
	submitterKey := gonostr.Generate()
	ownerKey := gonostr.Generate()
	f := intakeEventFixture{
		submitterKey: submitterKey,
		submitter:    submitterKey.Public().Hex(),
		owner:        ownerKey.Public().Hex(),
		policyEvent:  "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0",
	}
	f.repository = "30617:" + f.owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	// The identity is content-bound, so it is derived exactly the way any
	// client must derive it.
	canonical, err := protocol.CanonicalIntakeRequestV1(f.request())
	if err != nil {
		t.Fatal(err)
	}
	f.intakeID = canonical.IntakeID
	return f
}

func (f intakeEventFixture) request() protocol.IntakeRequestV1 {
	return protocol.IntakeRequestV1{
		Schema:        protocol.SchemaIntakeRequestV1,
		Repository:    f.repository,
		Policy:        f.policy,
		PolicyEventID: f.policyEvent,
		Source:        protocol.IntakeSourceSelfService,
		Requester:     protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: f.submitter},
		Title:         "Docs build fails on a clean checkout",
	}
}

// An outside contributor's submission is a self-contained signed artifact. It
// builds, signs, and validates without a grant, a service, or an index -- which
// is the property that makes intake usable by somebody who has none of those.
func TestIntakeRequestEventIsSelfContained(t *testing.T) {
	f := newIntakeEventFixture(t)
	event, err := BuildIntakeRequestEntityEvent(f.request(), f.submitter, time.Unix(1_700_000_000, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if int(event.Kind) != protocol.KindCollaborationEntity {
		t.Fatalf("intake request built kind %d", event.Kind)
	}
	if err := event.Sign(f.submitterKey); err != nil {
		t.Fatal(err)
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(event)
	if err != nil {
		t.Fatalf("a signed intake request was rejected: %v", err)
	}
	decoded, err := protocol.DecodeIntakeRequest(*entity)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.IntakeID != f.intakeID {
		t.Fatalf("decoded intake id %q", decoded.IntakeID)
	}
	if !event.VerifySignature() {
		t.Fatal("the signed intake request does not verify")
	}
}

// Proof of work is ground before signing, against the author's public key. The
// ID commits to that key, so grinding without it would destroy the work the
// moment the event was signed -- which is why an unset key is a refusal.
func TestGrindIntakeProofOfWorkSurvivesSigning(t *testing.T) {
	f := newIntakeEventFixture(t)
	event, err := BuildIntakeRequestEntityEvent(f.request(), f.submitter, time.Unix(1_700_000_000, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	// Work ground against an unset public key would be destroyed by signing,
	// so an authorless event is refused rather than mined.
	authorless := *event
	authorless.PubKey = gonostr.PubKey{}
	if _, err := GrindIntakeProofOfWork(context.Background(), &authorless, 8); err == nil {
		t.Fatal("work was ground against an unset public key")
	}

	const target = 10
	observed, err := GrindIntakeProofOfWork(context.Background(), event, target)
	if err != nil {
		t.Fatal(err)
	}
	if observed < target {
		t.Fatalf("grinding reached %d bits, wanted %d", observed, target)
	}
	beforeSigning := event.GetID().Hex()
	if err := event.Sign(f.submitterKey); err != nil {
		t.Fatal(err)
	}
	if event.ID.Hex() != beforeSigning {
		t.Fatal("signing changed the event ID and destroyed the proof of work")
	}

	// The whole point is that the derived admission decision now admits it.
	evidence, err := protocol.IntakeEventEvidence(event)
	if err != nil {
		t.Fatal(err)
	}
	if len(evidence.NonceTargets) != 1 || evidence.NonceTargets[0] != target {
		t.Fatalf("evidence declared %v", evidence.NonceTargets)
	}
	applied := protocol.AppliedRepositoryPolicyV1{
		Repository:    f.repository,
		Policy:        f.policy,
		PolicyEventID: f.policyEvent,
		Settings: protocol.RepositoryPolicy{
			Schema:               protocol.SchemaRepositoryPolicyV1,
			Writers:              []string{},
			CheckpointPublishers: []string{},
			Coordination: protocol.RepositoryCoordinationPolicy{
				Mode: protocol.CoordinationEventual, Authorities: []string{},
				DefaultLeaseSeconds: 60, MaxLeaseSeconds: 600,
			},
			Intake: &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeProofOfWork, MinDifficultyBits: target},
		},
	}
	admission, err := protocol.EvaluateIntakeAdmission(applied, evidence)
	if err != nil {
		t.Fatal(err)
	}
	if !admission.Admitted() {
		t.Fatalf("a request carrying the required work produced %+v", admission)
	}
	// The same request without the commitment is quarantined, never invalid.
	if _, err := protocol.ValidateCollaborationEntityEvent(event); err != nil {
		t.Fatalf("a request carrying work was structurally rejected: %v", err)
	}

	// A grind that is cancelled leaves nothing behind: no signature, no
	// publication, and no artifact the caller could mistake for a submission.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	fresh, err := BuildIntakeRequestEntityEvent(f.request(), f.submitter, time.Unix(1_700_000_000, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := GrindIntakeProofOfWork(ctx, fresh, protocol.MaxIntakeDifficultyBits); err == nil {
		t.Fatal("a cancelled grind returned a result")
	}
	if fresh.Sig != ([64]byte{}) {
		t.Fatal("a cancelled grind signed the event")
	}
}

func TestIntakeConfigurationAndDecisionEventsBuild(t *testing.T) {
	f := newIntakeEventFixture(t)
	configuration := protocol.IntakeConfigurationV1{
		Schema:        protocol.SchemaIntakeConfigurationV1,
		Repository:    f.repository,
		Policy:        f.policy,
		PolicyEventID: f.policyEvent,
		SLAPolicies: []protocol.IntakeSLAPolicyV1{
			{ID: "standard", RespondWithinSeconds: 86_400, ResolveWithinSeconds: 604_800},
		},
		DefaultSLAPolicy: "standard",
	}
	configurationEvent, err := BuildIntakeConfigurationEntityEvent(configuration, time.Unix(1_700_000_000, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	// The configuration must be signed by the repository owner, so a
	// submitter-signed one is refused after the fact.
	if err := configurationEvent.Sign(f.submitterKey); err != nil {
		t.Fatal(err)
	}
	if _, err := protocol.ValidateCollaborationEntityEvent(configurationEvent); err == nil {
		t.Fatal("a configuration signed by a non-owner was accepted")
	}

	coordinate, err := protocol.IntakeRequestCoordinate(f.submitter, f.repository, f.intakeID)
	if err != nil {
		t.Fatal(err)
	}
	decision := protocol.IntakeDecisionV1{
		Intake:        coordinate,
		IntakeEventID: f.policyEvent,
		Reason:        protocol.IntakeReasonActionable,
		LinkedTask:    "manifest-1",
	}
	at := time.Unix(1_700_000_000, 0).UTC()
	event, err := BuildIntakeDecisionEvent(protocol.OpTriageAccept, decision, f.policy, f.policyEvent, "", nil, at)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := protocol.ValidateOperationEvent(event)
	if err != nil {
		t.Fatalf("a valid triage decision event was rejected: %v", err)
	}
	if operation.Domain != protocol.DomainTriage || operation.Op != protocol.OpTriageAccept {
		t.Fatalf("decision event carried %s/%s", operation.Domain, operation.Op)
	}
	// The intake coordinate is a public `a` tag, so a reader can find every
	// decision about one request without decoding the whole triage stream.
	found := false
	for _, tag := range event.Tags {
		if len(tag) >= 2 && tag[0] == protocol.TagAddress && tag[1] == coordinate {
			found = true
		}
	}
	if !found {
		t.Fatal("the decision does not tag the intake coordinate it decided")
	}
	decoded, err := protocol.DecodeIntakeDecision(*operation, at.Unix())
	if err != nil {
		t.Fatal(err)
	}
	if decoded.LinkedTask != "manifest-1" {
		t.Fatalf("decoded linked task %q", decoded.LinkedTask)
	}
}
