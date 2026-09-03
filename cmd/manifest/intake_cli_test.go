package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// intakeCLIOutsider is the caller this whole surface exists for: somebody with
// a key and nothing else -- no grant, no writer entry, no service.
func intakeCLIOutsider(t *testing.T) gonostr.SecretKey {
	t.Helper()
	var signer gonostr.SecretKey
	signer[31] = 71
	t.Setenv("NOSTR_PRIVATE_KEY", signer.Hex())
	return signer
}

func intakeCLIFixture(t *testing.T) (repository, policy, policyEvent string) {
	t.Helper()
	// The repository is owned by somebody else entirely. That is the point: the
	// submitter is not its owner and not on its writer list.
	var ownerKey gonostr.SecretKey
	ownerKey[31] = 11
	owner := ownerKey.Public().Hex()
	repository = "30617:" + owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	return repository, "30910:" + owner + ":" + policyD, strings.Repeat("c", 64)
}

func writeIntakeFile(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A submitter should not have to write JSON to file a request, and the identity
// is derived from the content rather than invented -- so the same words always
// produce the same coordinate, and different words never share one.
func TestIntakeValidateCLIBuildsFromFlagsAndDerivesAnIdentity(t *testing.T) {
	signer := intakeCLIOutsider(t)
	repository, policy, policyEvent := intakeCLIFixture(t)
	submitter := signer.Public().Hex()

	output, err := runWorkflowCLI("intake", "validate", "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Docs build fails on a clean checkout",
		"--body", "make docs exits 2 with no output.",
		"--form", "component=docs", "--form", "severity=medium",
		"--submitter", submitter)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope intakeValidationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if !envelope.Valid || envelope.Schema != intakeValidationSchema {
		t.Fatalf("envelope=%#v", envelope)
	}
	if !protocol.IntakeIdentifier(envelope.IntakeID) {
		t.Fatalf("derived intake id %q is not canonical", envelope.IntakeID)
	}
	want, err := protocol.IntakeRequestCoordinate(submitter, repository, envelope.IntakeID)
	if err != nil {
		t.Fatal(err)
	}
	if envelope.Coordinate != want {
		t.Fatalf("coordinate = %s, wanted %s", envelope.Coordinate, want)
	}
	if envelope.Source != string(protocol.IntakeSourceSelfService) || envelope.Requester != submitter {
		t.Fatalf("source=%s requester=%s", envelope.Source, envelope.Requester)
	}
	if envelope.FormFields != 2 || len(envelope.Digest) != 64 {
		t.Fatalf("form=%d digest=%q", envelope.FormFields, envelope.Digest)
	}
	// No pin was named, so there is no evidence left to resolve, and no policy
	// was supplied, so admission is unresolved rather than quarantined.
	if !envelope.EvidenceResolved || len(envelope.EvidencePending) != 0 {
		t.Fatalf("evidence=%+v", envelope.EvidencePending)
	}
	if envelope.Admission != nil || envelope.AdmissionReason == "" {
		t.Fatalf("admission=%+v reason=%q", envelope.Admission, envelope.AdmissionReason)
	}

	// The identity is a function of the content: identical words derive the
	// same coordinate, and one changed word derives a different one. That is
	// what stops a correction from displacing the request it corrects.
	repeat, err := runWorkflowCLI("intake", "validate", "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Docs build fails on a clean checkout",
		"--body", "make docs exits 2 with no output.",
		"--form", "component=docs", "--form", "severity=medium",
		"--submitter", submitter)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, repeat)
	}
	var repeated intakeValidationEnvelope
	if err := json.Unmarshal([]byte(repeat), &repeated); err != nil {
		t.Fatal(err)
	}
	if repeated.IntakeID != envelope.IntakeID || repeated.Coordinate != envelope.Coordinate {
		t.Fatal("the same request derived two identities")
	}
	changed, err := runWorkflowCLI("intake", "validate", "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Docs build fails on a clean checkout",
		"--body", "make docs exits 2 with no output, on macOS.",
		"--form", "component=docs", "--form", "severity=medium",
		"--submitter", submitter)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, changed)
	}
	var corrected intakeValidationEnvelope
	if err := json.Unmarshal([]byte(changed), &corrected); err != nil {
		t.Fatal(err)
	}
	if corrected.IntakeID == envelope.IntakeID {
		t.Fatal("a corrected request derived the same identity and would displace the original")
	}

	// A request nobody could act on is refused before a signature is spent.
	if output, err := runWorkflowCLI("intake", "validate", "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--submitter", submitter); err == nil {
		t.Fatalf("a titleless request validated: %s", output)
	}

	// A relayed request must name an opaque reference, because no signature
	// attests an identity an adapter merely asserts.
	if output, err := runWorkflowCLI("intake", "validate", "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Customer cannot log in", "--source", "email",
		"--submitter", submitter); err == nil {
		t.Fatalf("a relayed request with no requester ref validated: %s", output)
	}
	relayed, err := runWorkflowCLI("intake", "validate", "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Customer cannot log in", "--source", "email",
		"--requester-ref", "customer/41f2", "--submitter", submitter)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, relayed)
	}
	var relayedEnvelope intakeValidationEnvelope
	if err := json.Unmarshal([]byte(relayed), &relayedEnvelope); err != nil {
		t.Fatal(err)
	}
	if relayedEnvelope.Requester != "customer/41f2" {
		t.Fatalf("relayed requester = %q", relayedEnvelope.Requester)
	}

	// --requester-ref is meaningless for a self-asserted source, and a flag
	// that quietly does nothing is worse than one that refuses.
	if output, err := runWorkflowCLI("intake", "validate", "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Docs build fails", "--requester-ref", "customer/41f2",
		"--submitter", submitter); err == nil {
		t.Fatalf("--requester-ref applied to a self-service request: %s", output)
	}

	// And a flag disagreeing with a stated requester is a refusal, not an
	// override: a signed request must say what its author wrote.
	document := writeIntakeFile(t, "relayed.json",
		`{"title":"Customer cannot log in","source":"email","requester":{"type":"opaque","ref":"customer/aaaa"}}`)
	if output, err := runWorkflowCLI("intake", "validate", document, "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--requester-ref", "customer/bbbb", "--submitter", submitter); err == nil {
		t.Fatalf("a conflicting --requester-ref overrode the document: %s", output)
	}
}

// Validation keeps three answers apart. A quarantined request is valid, and
// nothing in the CLI is allowed to say otherwise.
func TestIntakeValidateCLISeparatesValidityFromAdmission(t *testing.T) {
	signer := intakeCLIOutsider(t)
	repository, policy, policyEvent := intakeCLIFixture(t)
	submitter := signer.Public().Hex()

	closedPolicy := writeIntakeFile(t, "policy.json", `{"schema":"manifest.repository-policy.v1",`+
		`"writers":[],"checkpoint_publishers":[],`+
		`"coordination":{"mode":"eventual","authorities":[],"default_lease_seconds":60,"max_lease_seconds":600}}`)
	output, err := runWorkflowCLI("intake", "validate", "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Docs build fails", "--submitter", submitter,
		"--policy-file", closedPolicy)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope intakeValidationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	// Valid, and not admitted. Both at once.
	if !envelope.Valid {
		t.Fatal("a quarantined request was reported as invalid")
	}
	if envelope.Admission == nil || envelope.Admission.Admitted() {
		t.Fatalf("admission=%+v", envelope.Admission)
	}
	if len(envelope.Admission.Reasons) != 1 || envelope.Admission.Reasons[0] != protocol.IntakeReasonDisabled {
		t.Fatalf("reasons=%v", envelope.Admission.Reasons)
	}

	openPolicy := writeIntakeFile(t, "open.json", `{"schema":"manifest.repository-policy.v1",`+
		`"writers":[],"checkpoint_publishers":[],`+
		`"coordination":{"mode":"eventual","authorities":[],"default_lease_seconds":60,"max_lease_seconds":600},`+
		`"intake":{"mode":"anyone"}}`)
	output, err = runWorkflowCLI("intake", "validate", "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Docs build fails", "--submitter", submitter,
		"--policy-file", openPolicy)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	envelope = intakeValidationEnvelope{}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Admission == nil || !envelope.Admission.Admitted() {
		t.Fatalf("an open repository produced %+v", envelope.Admission)
	}

	// A policy file with trailing content is refused rather than previewed
	// against whichever document happened to parse first.
	trailing := writeIntakeFile(t, "trailing.json", `{"schema":"manifest.repository-policy.v1",`+
		`"writers":[],"checkpoint_publishers":[],`+
		`"coordination":{"mode":"eventual","authorities":[],"default_lease_seconds":60,"max_lease_seconds":600},`+
		`"intake":{"mode":"anyone"}}`+"\n"+`{"schema":"manifest.repository-policy.v1"}`)
	output, err = runWorkflowCLI("intake", "validate", "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Docs build fails", "--submitter", submitter,
		"--policy-file", trailing)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	envelope = intakeValidationEnvelope{}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Admission != nil || envelope.AdmissionReason == "" {
		t.Fatalf("a two-document policy file was previewed: %+v", envelope.Admission)
	}

	// A pinned revision the CLI holds no index for is pending evidence, not a
	// failure and not a quarantine.
	template, err := protocol.EntityCoordinate(protocol.EntityTemplate, strings.Split(repository, ":")[1], repository, "bug-report")
	if err != nil {
		t.Fatal(err)
	}
	output, err = runWorkflowCLI("intake", "validate", "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Docs build fails", "--submitter", submitter,
		"--template-ref", template, "--template-event-id", strings.Repeat("d", 64))
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	envelope = intakeValidationEnvelope{}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if !envelope.Valid || envelope.EvidenceResolved {
		t.Fatalf("envelope=%#v", envelope)
	}
	if len(envelope.EvidencePending) != 1 || envelope.EvidencePending[0] != "template-revision" {
		t.Fatalf("pending=%v", envelope.EvidencePending)
	}

	// A template named without its exact revision is refused: form semantics
	// resolved through a replaceable coordinate would let a later revision
	// change whether an already-signed request was well formed.
	if output, err := runWorkflowCLI("intake", "validate", "--json",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Docs build fails", "--submitter", submitter,
		"--template-ref", template); err == nil {
		t.Fatalf("an unpinned template validated: %s", output)
	}
}

// A dry-run submission signs the canonical entity and publishes nothing. The
// signed bytes are what a relay would store, so this is where the submission
// path is proven rather than assumed.
func TestIntakeSubmitCLIDryRunSignsAndPublishesNothing(t *testing.T) {
	signer := intakeCLIOutsider(t)
	repository, policy, policyEvent := intakeCLIFixture(t)
	submitter := signer.Public().Hex()

	output, err := runWorkflowCLI("intake", "submit", "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Docs build fails on a clean checkout", "--form", "component=docs")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope intakeSubmitEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatalf("output=%s err=%v", output, err)
	}
	if !envelope.DryRun || envelope.Event == nil || envelope.Submitter != submitter {
		t.Fatalf("envelope=%#v", envelope)
	}
	if len(envelope.Relays) != 0 || envelope.Accepted != 0 {
		t.Fatal("a dry run reported relay activity")
	}
	// The signed event has to be one a relay-direct reader accepts on its own,
	// with no index and no service in the path.
	entity, err := protocol.ValidateCollaborationEntityEvent(envelope.Event)
	if err != nil {
		t.Fatalf("the signed submission is invalid: %v", err)
	}
	request, err := protocol.DecodeIntakeRequest(*entity)
	if err != nil {
		t.Fatal(err)
	}
	if request.Requester.PubKey != submitter || request.IntakeID != envelope.IntakeID {
		t.Fatalf("request=%+v", request)
	}
	if !envelope.Event.VerifySignature() {
		t.Fatal("the submission signature does not verify")
	}

	// Proof of work survives signing, which is the only reason it is worth
	// grinding before the signature rather than after.
	output, err = runWorkflowCLI("intake", "submit", "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Docs build fails on a clean checkout", "--pow-bits", "8")
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	envelope = intakeSubmitEnvelope{}
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Difficulty < 8 {
		t.Fatalf("ground difficulty %d", envelope.Difficulty)
	}
	observed, err := protocol.IntakeDifficultyBits(envelope.EventID)
	if err != nil {
		t.Fatal(err)
	}
	if observed < 8 {
		t.Fatalf("the signed event carries %d bits", observed)
	}
	if _, err := protocol.ValidateCollaborationEntityEvent(envelope.Event); err != nil {
		t.Fatalf("a submission carrying work is invalid: %v", err)
	}
}

// A document and a flag that disagree is a refusal, not a silent rewrite: a
// signed request must say what its author wrote.
func TestIntakeSubmitCLIRefusesToRewriteTheAuthorsRequest(t *testing.T) {
	intakeCLIOutsider(t)
	repository, policy, policyEvent := intakeCLIFixture(t)
	document := writeIntakeFile(t, "intake.json", `{"title":"What I actually wrote"}`)

	output, err := runWorkflowCLI("intake", "submit", document, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent,
		"--title", "Something else entirely")
	if err == nil {
		t.Fatalf("a conflicting flag overrode the document: %s", output)
	}

	// The document alone, with only pins supplied, is accepted.
	output, err = runWorkflowCLI("intake", "submit", document, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent)
	if err != nil {
		t.Fatalf("err=%v output=%s", err, output)
	}
	var envelope intakeSubmitEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Event == nil {
		t.Fatal("the document produced no event")
	}

	// A decided field is not something the schema can express, so a requester
	// who tries to assert one is refused at decode time.
	forged := writeIntakeFile(t, "forged.json", `{"title":"Please accept me","triage_state":"accepted"}`)
	if output, err := runWorkflowCLI("intake", "submit", forged, "--json", "--dry-run",
		"--repo-addr", repository, "--policy", policy, "--policy-event-id", policyEvent); err == nil {
		t.Fatalf("a requester asserted a triage state: %s", output)
	}
}
