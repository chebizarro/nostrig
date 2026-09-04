package protocol

import (
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
)

type intakeFixture struct {
	owner       string
	outsider    string
	writer      string
	repository  string
	otherRepo   string
	policy      string
	policyEvent string
	coordinate  string
	otherIntake string
	intakeID    string
	otherID     string
	template    string
	intakeEvent string
}

func newIntakeFixture(t *testing.T) intakeFixture {
	t.Helper()
	f := intakeFixture{
		// Curve-valid keys: an intake request and an intake configuration are
		// both validated as events, so their authors must be real public keys.
		owner:       "be55e82474fd49b25a0722bc8325bf89eaa91a297b7d41ac350d338101cb48f5",
		outsider:    "b45fbbc9adbce5d0bcd52a8582789672a222c58ead84bbe656cf0a7132735420",
		writer:      "7d9fa451d60bea2158cd409d1c1cfcad20e6da815d8b8e076a09752a1ca3ffbb",
		policyEvent: tpKey(0xc0),
		intakeEvent: tpKey(0xc1),
	}
	f.repository = "30617:" + f.owner + ":manifest"
	f.otherRepo = "30617:" + f.owner + ":other"
	policyD, err := EntityDValue(EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.template, err = EntityCoordinate(EntityTemplate, f.owner, f.repository, "bug-report"); err != nil {
		t.Fatal(err)
	}
	// The identity is content-bound, so the fixture derives it the same way
	// every client must rather than inventing one.
	canonical, err := CanonicalIntakeRequestV1(f.request())
	if err != nil {
		t.Fatal(err)
	}
	f.intakeID = canonical.IntakeID
	if f.coordinate, err = IntakeRequestCoordinate(f.outsider, f.repository, f.intakeID); err != nil {
		t.Fatal(err)
	}
	other := f.request()
	other.Title = "Something else entirely"
	otherCanonical, err := CanonicalIntakeRequestV1(other)
	if err != nil {
		t.Fatal(err)
	}
	f.otherID = otherCanonical.IntakeID
	if f.otherIntake, err = IntakeRequestCoordinate(f.outsider, f.repository, f.otherID); err != nil {
		t.Fatal(err)
	}
	return f
}

// applied wraps a policy with the claim about where it came from, which is what
// admission is evaluated against.
func (f intakeFixture) applied(settings *RepositoryIntakeSettingsV1) AppliedRepositoryPolicyV1 {
	return AppliedRepositoryPolicyV1{
		Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent,
		Settings: f.policyWith(settings),
	}
}

func (f intakeFixture) request() IntakeRequestV1 {
	return IntakeRequestV1{
		Schema:        SchemaIntakeRequestV1,
		Repository:    f.repository,
		Policy:        f.policy,
		PolicyEventID: f.policyEvent,
		Source:        IntakeSourceSelfService,
		Requester:     IntakeRequesterV1{Type: IntakeRequesterPrincipal, PubKey: f.outsider},
		Title:         "Docs build fails on a clean checkout",
		Body:          "make docs exits 2 with no output.",
		Form: IntakeFormV1{Fields: []IntakeFormFieldV1{
			{Key: "component", Value: "docs"},
			{Key: "severity", Value: "medium"},
		}},
	}
}

func (f intakeFixture) policyWith(settings *RepositoryIntakeSettingsV1) RepositoryPolicy {
	return RepositoryPolicy{
		Schema:               SchemaRepositoryPolicyV1,
		Writers:              []string{f.writer},
		CheckpointPublishers: []string{},
		Coordination: RepositoryCoordinationPolicy{
			Mode: CoordinationCoordinated, Authorities: []string{f.writer},
			DefaultLeaseSeconds: 60, MaxLeaseSeconds: 600,
		},
		Intake: settings,
	}
}

func (f intakeFixture) decision(reason IntakeDecisionReasonV1) IntakeDecisionV1 {
	return IntakeDecisionV1{
		Schema:                 SchemaIntakeDecisionV1,
		Intake:                 f.coordinate,
		IntakeEventID:          f.intakeEvent,
		Reason:                 reason,
		PreviousFrontierDigest: FrontierDigest(nil),
	}
}

func (f intakeFixture) operation(op OperationName, decision IntakeDecisionV1) Operation {
	encoded, err := json.Marshal(decision)
	if err != nil {
		panic(err)
	}
	return Operation{
		Schema:        SchemaOperationV1,
		Domain:        DomainTriage,
		Op:            op,
		Repository:    f.repository,
		Targets:       []string{f.coordinate},
		Policy:        f.policy,
		PolicyEventID: f.policyEvent,
		Value:         encoded,
	}
}

// The proposal/accepted distinction has to be structural, not a rule somebody
// remembers to enforce. A requester signs a request; there is no field anywhere
// in the wire schema that lets them say a triager accepted them, so the JSON a
// hostile submitter would have to produce does not decode at all.
func TestIntakeRequestCannotExpressADecision(t *testing.T) {
	f := newIntakeFixture(t)
	canonical, err := CanonicalIntakeRequestV1(f.request())
	if err != nil {
		t.Fatal(err)
	}
	entity, err := BuildIntakeRequestEntity(f.request())
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeIntakeRequest(entity)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, canonical) {
		t.Fatal("intake request did not round-trip")
	}

	// Every decided field a Linear-class intake record eventually carries, as
	// a requester would try to assert it. Strict decoding refuses each one
	// because the schema has no such field.
	for _, field := range []string{
		`"triage_state":"accepted"`,
		`"state":"accepted"`,
		`"disposition":"admitted"`,
		`"linked_task":"task-1"`,
		`"merged_into":"task-1"`,
		`"sla_breached_at":1700000000`,
	} {
		raw := strings.TrimSuffix(string(entity.Data), "}") + "," + field + "}"
		tampered := entity
		tampered.Data = json.RawMessage(raw)
		if _, err := DecodeIntakeRequest(tampered); err == nil {
			t.Fatalf("a requester asserted %s and it was accepted", field)
		}
	}

	// And the reflected shape is checked directly, so a future field addition
	// has to face this test rather than slip past the JSON above.
	forbidden := map[string]struct{}{
		"triage_state": {}, "state": {}, "disposition": {}, "linked_task": {},
		"merged_into": {}, "merge_target": {}, "route_target": {}, "snooze_until": {},
	}
	structType := reflect.TypeOf(IntakeRequestV1{})
	for index := 0; index < structType.NumField(); index++ {
		name, _, _ := strings.Cut(structType.Field(index).Tag.Get("json"), ",")
		if _, bad := forbidden[name]; bad {
			t.Fatalf("manifest.intake-request.v1 grew a decided field %q; decisions belong in the triage operation stream", name)
		}
	}
}

// A triager cannot publish a successor revision of somebody else's request,
// because a replaceable coordinate is keyed on its author. That is why triage
// is an operation stream, and the coordinate arithmetic is asserted here so the
// argument stays true rather than merely written down.
func TestIntakeCoordinateIsKeyedOnItsRequester(t *testing.T) {
	f := newIntakeFixture(t)
	submitter, repository, intakeID, err := ParseIntakeRequestCoordinate(f.coordinate)
	if err != nil {
		t.Fatal(err)
	}
	if submitter != f.outsider || repository != f.repository || intakeID != f.intakeID {
		t.Fatalf("intake coordinate decomposed to %q/%q/%q", submitter, repository, intakeID)
	}
	triagerCoordinate, err := IntakeRequestCoordinate(f.writer, f.repository, f.intakeID)
	if err != nil {
		t.Fatal(err)
	}
	if triagerCoordinate == f.coordinate {
		t.Fatal("a triager can address the requester's own replaceable coordinate")
	}

	// Two requesters minting the same identifier is harmless, and that is the
	// reason the projection must key on the coordinate rather than the id.
	collision, err := IntakeRequestCoordinate(f.owner, f.repository, f.intakeID)
	if err != nil {
		t.Fatal(err)
	}
	if collision == f.coordinate {
		t.Fatal("two submitters sharing an intake id collided on one coordinate")
	}
}

func TestIntakeRequestIdentityAndBounds(t *testing.T) {
	f := newIntakeFixture(t)
	derived, err := CanonicalIntakeRequestV1(f.request())
	if err != nil {
		t.Fatal(err)
	}
	if !IntakeIdentifier(derived.IntakeID) {
		t.Fatalf("derived intake id %q is not canonical", derived.IntakeID)
	}
	for _, bad := range []string{
		"", "short", strings.Repeat("1", 63), strings.Repeat("1", 65),
		strings.Repeat("A", 64), "intake-" + strings.Repeat("1", 57),
	} {
		if IntakeIdentifier(bad) {
			t.Fatalf("intake id %q was accepted", bad)
		}
	}

	cases := []struct {
		name   string
		mutate func(*IntakeRequestV1)
	}{
		{"unknown schema", func(r *IntakeRequestV1) { r.Schema = "manifest.intake-request.v2" }},
		{"an identity that is not the content digest", func(r *IntakeRequestV1) { r.IntakeID = tpKey(0xee) }},
		{"non-repository scope", func(r *IntakeRequestV1) { r.Repository = "30910:" + f.owner + ":x:y:z" }},
		{"policy of another repository", func(r *IntakeRequestV1) {
			d, _ := EntityDValue(EntityPolicy, f.otherRepo, "current")
			r.Policy = "30910:" + f.owner + ":" + d
		}},
		{"missing policy pin", func(r *IntakeRequestV1) { r.PolicyEventID = "" }},
		{"unknown source", func(r *IntakeRequestV1) { r.Source = "carrier-pigeon" }},
		{"empty title", func(r *IntakeRequestV1) { r.Title = "" }},
		{"untrimmed title", func(r *IntakeRequestV1) { r.Title = "  padded  " }},
		{"oversized title", func(r *IntakeRequestV1) { r.Title = strings.Repeat("x", MaxIntakeTitleBytes+1) }},
		{"NUL in body", func(r *IntakeRequestV1) { r.Body = "before\x00after" }},
		{"oversized body", func(r *IntakeRequestV1) { r.Body = strings.Repeat("x", MaxIntakeBodyBytes+1) }},
		{"too many form fields", func(r *IntakeRequestV1) {
			fields := make([]IntakeFormFieldV1, 0, MaxIntakeFormFields+1)
			for index := 0; index <= MaxIntakeFormFields; index++ {
				fields = append(fields, IntakeFormFieldV1{Key: "k" + hex.EncodeToString([]byte{byte(index)}), Value: "v"})
			}
			r.Form.Fields = fields
		}},
		{"repeated form key", func(r *IntakeRequestV1) {
			r.Form.Fields = []IntakeFormFieldV1{{Key: "component", Value: "a"}, {Key: "component", Value: "b"}}
		}},
		{"uppercase form key", func(r *IntakeRequestV1) {
			r.Form.Fields = []IntakeFormFieldV1{{Key: "Component", Value: "a"}}
		}},
		{"empty form value", func(r *IntakeRequestV1) {
			r.Form.Fields = []IntakeFormFieldV1{{Key: "component", Value: ""}}
		}},
		{"oversized form value", func(r *IntakeRequestV1) {
			r.Form.Fields = []IntakeFormFieldV1{{Key: "component", Value: strings.Repeat("x", MaxIntakeFormValueBytes+1)}}
		}},
		{"form values over the aggregate cap", func(r *IntakeRequestV1) {
			fields := make([]IntakeFormFieldV1, 0, MaxIntakeFormFields)
			for index := 0; index < MaxIntakeFormFields; index++ {
				fields = append(fields, IntakeFormFieldV1{
					Key:   "k" + hex.EncodeToString([]byte{byte(index)}),
					Value: strings.Repeat("x", MaxIntakeFormValueBytes),
				})
			}
			r.Form.Fields = fields
		}},
		{"template without a revision pin", func(r *IntakeRequestV1) { r.Form.TemplateRef = f.template }},
		{"template revision without a template", func(r *IntakeRequestV1) { r.Form.TemplateEventID = f.policyEvent }},
		{"template of another repository", func(r *IntakeRequestV1) {
			other, err := EntityCoordinate(EntityTemplate, f.owner, f.otherRepo, "bug-report")
			if err != nil {
				t.Fatal(err)
			}
			r.Form.TemplateRef, r.Form.TemplateEventID = other, f.policyEvent
		}},
		{"sla policy without a configuration pin", func(r *IntakeRequestV1) { r.SLAPolicy = "standard" }},
		{"configuration pin without an sla policy", func(r *IntakeRequestV1) { r.ConfigurationEventID = f.policyEvent }},
		{"supersedes another repository", func(r *IntakeRequestV1) {
			other, err := IntakeRequestCoordinate(f.outsider, f.otherRepo, f.otherID)
			if err != nil {
				t.Fatal(err)
			}
			r.SupersedesIntake = other
		}},
		{"principal requester carrying a ref", func(r *IntakeRequestV1) { r.Requester.Ref = "customer/41f2" }},
		{"stranger public key that is not on the curve", func(r *IntakeRequestV1) { r.Requester.PubKey = "zz" }},
		{"relayed request naming a principal", func(r *IntakeRequestV1) { r.Source = IntakeSourceEmail }},
		{"opaque requester with a URL ref", func(r *IntakeRequestV1) {
			r.Source = IntakeSourceEmail
			r.Requester = IntakeRequesterV1{Type: IntakeRequesterOpaque, Ref: "https://example.com/hook"}
		}},
		{"opaque requester carrying a pubkey", func(r *IntakeRequestV1) {
			r.Source = IntakeSourceEmail
			r.Requester = IntakeRequesterV1{Type: IntakeRequesterOpaque, Ref: "customer/41f2", PubKey: f.outsider}
		}},
	}
	for _, testCase := range cases {
		request := f.request()
		testCase.mutate(&request)
		if _, err := CanonicalIntakeRequestV1(request); err == nil {
			t.Fatalf("%s was accepted", testCase.name)
		}
	}

	// The valid relayed shape, so the refusals above are about the rule and
	// not about the source being unusable.
	relayed := f.request()
	relayed.Source = IntakeSourceIntegration
	relayed.Requester = IntakeRequesterV1{Type: IntakeRequesterOpaque, Ref: "customer/41f2"}
	canonicalRelayed, err := CanonicalIntakeRequestV1(relayed)
	if err != nil {
		t.Fatalf("a valid relayed request was rejected: %v", err)
	}
	if err := ValidateIntakeRequest(canonicalRelayed); err != nil {
		t.Fatalf("a canonical relayed request was rejected: %v", err)
	}
	// A relayed request derives a different identity from the same words,
	// because the requester is part of the content.
	if canonicalRelayed.IntakeID == f.intakeID {
		t.Fatal("changing the requester did not change the derived identity")
	}
}

// Form fields are sorted, so two clients that gathered the same answers in a
// different order sign the same bytes.
func TestIntakeRequestCanonicalizesFormOrder(t *testing.T) {
	f := newIntakeFixture(t)
	shuffled := f.request()
	shuffled.Form.Fields = []IntakeFormFieldV1{
		{Key: "severity", Value: "medium"},
		{Key: "component", Value: "docs"},
	}
	canonical, err := CanonicalIntakeRequestV1(shuffled)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateIntakeRequest(shuffled); err == nil {
		t.Fatal("an unordered form was reported as already canonical")
	}
	expected, err := IntakeRequestDigest(f.request())
	if err != nil {
		t.Fatal(err)
	}
	got, err := IntakeRequestDigest(canonical)
	if err != nil {
		t.Fatal(err)
	}
	if got != expected {
		t.Fatal("two clients with the same answers produced different digests")
	}
}

// A self-asserted requester must be the signer. Only the outer event knows who
// that was, so the rule lives at event validation.
func TestIntakeRequestSignerRule(t *testing.T) {
	f := newIntakeFixture(t)
	request := f.request()
	entity, err := BuildIntakeRequestEntity(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateCollaborationEntityEvent(tpEntityEvent(t, entity, f.outsider)); err != nil {
		t.Fatalf("a valid intake event was rejected: %v", err)
	}
	// The same signed request, replayed by somebody else, is refused: an
	// adapter cannot mint requests in a person's name.
	if _, err := ValidateCollaborationEntityEvent(tpEntityEvent(t, entity, f.writer)); err == nil {
		t.Fatal("a self-service request signed by somebody other than its requester was accepted")
	}

	// A relayed request names an opaque reference, so no signer rule applies
	// beyond the submission itself.
	relayed := f.request()
	relayed.Source = IntakeSourceEmail
	relayed.Requester = IntakeRequesterV1{Type: IntakeRequesterOpaque, Ref: "customer/41f2"}
	relayedEntity, err := BuildIntakeRequestEntity(relayed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateCollaborationEntityEvent(tpEntityEvent(t, relayedEntity, f.writer)); err != nil {
		t.Fatalf("a relayed request was rejected: %v", err)
	}

	if err := ValidateIntakeRequestSigner(request, "not-a-key"); err == nil {
		t.Fatal("a malformed signer was accepted")
	}

	// A content-bound identity makes a self-superseding request
	// unconstructable: naming a coordinate changes the content, which changes
	// the digest, which changes the coordinate. The signer-level check remains
	// as the belt to that braces, and it compares full coordinates rather than
	// d values -- which is what lets one submitter supersede another submitter's
	// request even if the two derived the same digest.
	loop := f.request()
	loop.SupersedesIntake = f.coordinate
	canonicalLoop, err := CanonicalIntakeRequestV1(loop)
	if err != nil {
		t.Fatal(err)
	}
	if canonicalLoop.IntakeID == f.intakeID {
		t.Fatal("naming a superseded request did not change the derived identity")
	}
	if err := ValidateIntakeRequestSigner(canonicalLoop, f.outsider); err != nil {
		t.Fatalf("superseding an earlier request of one's own was refused: %v", err)
	}

	// The belt itself: a request whose own coordinate equals the one it names
	// is refused, proven by asking the signer rule about exactly that pairing.
	selfNaming := f.request()
	selfNaming.Requester = IntakeRequesterV1{Type: IntakeRequesterPrincipal, PubKey: f.outsider}
	selfCanonical, err := CanonicalIntakeRequestV1(selfNaming)
	if err != nil {
		t.Fatal(err)
	}
	own, err := IntakeRequestCoordinate(f.outsider, f.repository, selfCanonical.IntakeID)
	if err != nil {
		t.Fatal(err)
	}
	selfCanonical.SupersedesIntake = own
	if err := ValidateIntakeRequestSigner(selfCanonical, f.outsider); err == nil {
		t.Fatal("a request naming its own coordinate as superseded was accepted")
	}
	// The same pairing from a different signer is superseding somebody else's
	// request, which is allowed -- so the check is a coordinate comparison and
	// not a d comparison.
	relayedLoop := selfCanonical
	relayedLoop.Source = IntakeSourceIntegration
	relayedLoop.Requester = IntakeRequesterV1{Type: IntakeRequesterOpaque, Ref: "customer/41f2"}
	if err := ValidateIntakeRequestSigner(relayedLoop, f.writer); err != nil {
		t.Fatalf("superseding another submitter's request was refused: %v", err)
	}
}

// A policy written before intake existed opens nothing. Fail-closed here is the
// difference between a repository that has not configured intake and one that
// accepts anything.
func TestIntakeSettingsFailClosed(t *testing.T) {
	f := newIntakeFixture(t)
	legacy := f.policyWith(nil)
	if err := ValidateRepositoryPolicy(legacy); err != nil {
		t.Fatalf("a policy without intake settings was rejected: %v", err)
	}
	if mode := legacy.ResolvedIntakeSettings().Mode; mode != IntakeModeDisabled {
		t.Fatalf("an absent intake field resolved to %q, not disabled", mode)
	}
	// An explicitly empty settings object is the same statement, not a
	// permissive one.
	empty := f.policyWith(&RepositoryIntakeSettingsV1{})
	if mode := empty.ResolvedIntakeSettings().Mode; mode != IntakeModeDisabled {
		t.Fatalf("empty intake settings resolved to %q, not disabled", mode)
	}

	invalid := []struct {
		name     string
		settings RepositoryIntakeSettingsV1
	}{
		{"unknown mode", RepositoryIntakeSettingsV1{Mode: "open-season"}},
		{"allowlist mode with no allowlist", RepositoryIntakeSettingsV1{Mode: IntakeModeAllowlist}},
		{"allowlist mode with difficulty", RepositoryIntakeSettingsV1{Mode: IntakeModeAllowlist, Allowlist: []string{f.outsider}, MinDifficultyBits: 8}},
		{"anyone mode with an allowlist", RepositoryIntakeSettingsV1{Mode: IntakeModeAnyone, Allowlist: []string{f.outsider}}},
		{"disabled mode with difficulty", RepositoryIntakeSettingsV1{Mode: IntakeModeDisabled, MinDifficultyBits: 8}},
		{"work mode with no difficulty", RepositoryIntakeSettingsV1{Mode: IntakeModeProofOfWork}},
		{"work mode with an allowlist", RepositoryIntakeSettingsV1{Mode: IntakeModeProofOfWork, MinDifficultyBits: 8, Allowlist: []string{f.outsider}}},
		{"difficulty beyond an event id", RepositoryIntakeSettingsV1{Mode: IntakeModeProofOfWork, MinDifficultyBits: MaxIntakeDifficultyBits + 1}},
		{"unsorted allowlist", RepositoryIntakeSettingsV1{Mode: IntakeModeAllowlist, Allowlist: []string{f.outsider, f.writer}}},
	}
	for _, testCase := range invalid {
		settings := testCase.settings
		if err := ValidateRepositoryPolicy(f.policyWith(&settings)); err == nil {
			t.Fatalf("%s was accepted", testCase.name)
		}
	}
}

// Admission is derived, and it distinguishes "not admitted" from "invalid" and
// from "could not tell".
func TestIntakeAdmissionIsDerivedAndQuarantinesRatherThanDrops(t *testing.T) {
	f := newIntakeFixture(t)
	evidence := IntakeEventEvidenceV1{Author: f.outsider, EventID: f.intakeEvent}

	disabled, err := EvaluateIntakeAdmission(f.applied(nil), evidence)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.Admitted() || len(disabled.Reasons) != 1 || disabled.Reasons[0] != IntakeReasonDisabled {
		t.Fatalf("a closed repository produced %+v", disabled)
	}

	anyone, err := EvaluateIntakeAdmission(f.applied(&RepositoryIntakeSettingsV1{Mode: IntakeModeAnyone}), evidence)
	if err != nil {
		t.Fatal(err)
	}
	if !anyone.Admitted() || len(anyone.Reasons) != 0 {
		t.Fatalf("an open repository produced %+v", anyone)
	}

	allowlist := &RepositoryIntakeSettingsV1{Mode: IntakeModeAllowlist, Allowlist: []string{f.outsider}}
	admitted, err := EvaluateIntakeAdmission(f.applied(allowlist), evidence)
	if err != nil {
		t.Fatal(err)
	}
	if !admitted.Admitted() {
		t.Fatalf("an allowlisted submitter produced %+v", admitted)
	}
	stranger, err := EvaluateIntakeAdmission(f.applied(allowlist), IntakeEventEvidenceV1{
		Author: "3f7f19a429e69fed43019952cf3ea5e43c6416421d751d319ef211036df6e674", EventID: f.intakeEvent,
	})
	if err != nil {
		t.Fatal(err)
	}
	if stranger.Admitted() || stranger.Reasons[0] != IntakeReasonNotAllowlisted {
		t.Fatalf("a stranger produced %+v", stranger)
	}

	// A writer and the owner are admitted in every mode, including disabled:
	// they can already author anything in the repository, so refusing their
	// request would only move the same work to a different door.
	for _, author := range []string{f.writer, f.owner} {
		result, err := EvaluateIntakeAdmission(f.applied(nil), IntakeEventEvidenceV1{
			Author: author, EventID: f.intakeEvent,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.Admitted() || !result.SubmitterIsWriter {
			t.Fatalf("author %s produced %+v in a closed repository", author[:8], result)
		}
	}

	// Unresolvable evidence is an error, never a quarantine: "I could not
	// tell" and "this is spam" must not land in the same field.
	if _, err := EvaluateIntakeAdmission(AppliedRepositoryPolicyV1{Repository: f.repository}, evidence); err == nil {
		t.Fatal("an unusable policy produced an admission decision instead of an error")
	}
	if _, err := EvaluateIntakeAdmission(f.applied(nil), IntakeEventEvidenceV1{Author: "nope", EventID: f.intakeEvent}); err == nil {
		t.Fatal("a malformed submitter produced an admission decision instead of an error")
	}
	// A policy coordinate naming another repository cannot supply this
	// repository's writers or intake settings.
	foreign := f.applied(&RepositoryIntakeSettingsV1{Mode: IntakeModeAnyone})
	foreign.Repository = f.otherRepo
	if _, err := EvaluateIntakeAdmission(foreign, evidence); err == nil {
		t.Fatal("a policy from another repository decided this repository's admission")
	}
	// And the decision records the revision it was derived from.
	if disabled.PolicyEventID != f.policyEvent {
		t.Fatalf("admission recorded policy revision %q", disabled.PolicyEventID)
	}
}

// Proof of work is measured in bits, and the declared target is part of the
// statement. Counting hex characters would round every requirement to a
// multiple of four.
func TestIntakeProofOfWorkIsMeasuredInBits(t *testing.T) {
	f := newIntakeFixture(t)
	policy := f.applied(&RepositoryIntakeSettingsV1{Mode: IntakeModeProofOfWork, MinDifficultyBits: 12})

	// 000f... is exactly 12 leading zero bits; a nibble count would call it 3.
	twelveBits := "000f" + strings.Repeat("0", 60)
	if got, err := IntakeDifficultyBits(twelveBits); err != nil || got != 12 {
		t.Fatalf("difficulty of %s was %d (%v)", twelveBits[:8], got, err)
	}
	elevenBits := "001f" + strings.Repeat("0", 60)
	if got, err := IntakeDifficultyBits(elevenBits); err != nil || got != 11 {
		t.Fatalf("difficulty of %s was %d (%v)", elevenBits[:8], got, err)
	}

	cases := []struct {
		name     string
		evidence IntakeEventEvidenceV1
		admitted bool
		reason   IntakeAdmissionReasonV1
	}{
		{"no commitment at all", IntakeEventEvidenceV1{Author: f.outsider, EventID: twelveBits}, false, IntakeReasonWorkMissing},
		{"exactly the required work", IntakeEventEvidenceV1{Author: f.outsider, EventID: twelveBits, NonceTargets: []int{12}}, true, ""},
		{"one bit short", IntakeEventEvidenceV1{Author: f.outsider, EventID: elevenBits, NonceTargets: []int{12}}, false, IntakeReasonWorkInsufficient},
		{"declared below the minimum", IntakeEventEvidenceV1{Author: f.outsider, EventID: twelveBits, NonceTargets: []int{4}}, false, IntakeReasonWorkUnderDeclared},
	}
	for _, testCase := range cases {
		result, err := EvaluateIntakeAdmission(policy, testCase.evidence)
		if err != nil {
			t.Fatalf("%s: %v", testCase.name, err)
		}
		if result.Admitted() != testCase.admitted {
			t.Fatalf("%s produced %+v", testCase.name, result)
		}
		if testCase.reason != "" && (len(result.Reasons) == 0 || result.Reasons[0] != testCase.reason) {
			t.Fatalf("%s produced reasons %v, wanted %q", testCase.name, result.Reasons, testCase.reason)
		}
	}

	// A malformed commitment is refused rather than ignored: silently dropping
	// it would read as "no work supplied" for somebody who did the work.
	entity, err := BuildIntakeRequestEntity(f.request())
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []gonostr.Tag{
		{TagNonce, "12"},
		{TagNonce, "12", "300"},
		{TagNonce, "twelve", "12"},
		{TagNonce, "12", "bits"},
	} {
		event := tpEntityEvent(t, entity, f.outsider)
		event.Tags = append(event.Tags, tag)
		if _, err := ValidateCollaborationEntityEvent(event); err == nil {
			t.Fatalf("nonce tag %v was accepted", tag)
		}
	}
	event := tpEntityEvent(t, entity, f.outsider)
	event.Tags = append(event.Tags, gonostr.Tag{TagNonce, "9001", "12"})
	if _, err := ValidateCollaborationEntityEvent(event); err != nil {
		t.Fatalf("a well-formed nonce tag was rejected: %v", err)
	}
	// Work is never required for structural validity: whether it is required
	// is a policy question, and failing it quarantines rather than invalidates.
	if _, err := ValidateCollaborationEntityEvent(tpEntityEvent(t, entity, f.outsider)); err != nil {
		t.Fatalf("a request with no work was structurally rejected: %v", err)
	}
}

func TestIntakeConfigurationIsOwnerSignedAndPinnable(t *testing.T) {
	f := newIntakeFixture(t)
	configuration := IntakeConfigurationV1{
		Schema:        SchemaIntakeConfigurationV1,
		Repository:    f.repository,
		Policy:        f.policy,
		PolicyEventID: f.policyEvent,
		SLAPolicies: []IntakeSLAPolicyV1{
			{ID: "standard", RespondWithinSeconds: 86_400, ResolveWithinSeconds: 604_800},
		},
		DefaultSLAPolicy: "standard",
	}
	if err := ValidateIntakeConfiguration(configuration); err != nil {
		t.Fatalf("a valid configuration was rejected: %v", err)
	}
	entity, err := BuildIntakeConfigurationEntity(configuration)
	if err != nil {
		t.Fatal(err)
	}
	if entity.ID != IntakeConfigurationEntityID {
		t.Fatalf("configuration id is %q", entity.ID)
	}
	decoded, err := DecodeIntakeConfiguration(entity)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, configuration) {
		t.Fatal("configuration did not round-trip")
	}
	if _, err := ValidateCollaborationEntityEvent(tpEntityEvent(t, entity, f.owner)); err != nil {
		t.Fatalf("an owner-signed configuration was rejected: %v", err)
	}
	// A triager cannot set the windows they will be measured against.
	if _, err := ValidateCollaborationEntityEvent(tpEntityEvent(t, entity, f.writer)); err == nil {
		t.Fatal("a non-owner published an intake configuration")
	}
	// The coordinate is fully determined by the repository, so a client can
	// ask for the configuration without first learning who may write it.
	coordinate, err := IntakeConfigurationCoordinate(f.repository)
	if err != nil {
		t.Fatal(err)
	}
	owner, repository, err := ParseIntakeConfigurationCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	if owner != f.owner || repository != f.repository {
		t.Fatalf("configuration coordinate decomposed to %q/%q", owner, repository)
	}
	forged, err := EntityCoordinate(EntityIntakeConfiguration, f.writer, f.repository, IntakeConfigurationEntityID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ParseIntakeConfigurationCoordinate(forged); err == nil {
		t.Fatal("a configuration coordinate authored by a non-owner parsed")
	}

	invalid := []struct {
		name   string
		mutate func(*IntakeConfigurationV1)
	}{
		{"unknown schema", func(c *IntakeConfigurationV1) { c.Schema = "manifest.intake-configuration.v2" }},
		{"repeated policy id", func(c *IntakeConfigurationV1) {
			c.SLAPolicies = append(c.SLAPolicies, IntakeSLAPolicyV1{ID: "standard", RespondWithinSeconds: 1, ResolveWithinSeconds: 2})
		}},
		{"zero window", func(c *IntakeConfigurationV1) { c.SLAPolicies[0].RespondWithinSeconds = 0 }},
		{"negative window", func(c *IntakeConfigurationV1) { c.SLAPolicies[0].ResolveWithinSeconds = -1 }},
		{"resolve before respond", func(c *IntakeConfigurationV1) { c.SLAPolicies[0].ResolveWithinSeconds = 60 }},
		{"window beyond the horizon", func(c *IntakeConfigurationV1) {
			c.SLAPolicies[0].ResolveWithinSeconds = MaxIntakeSLAWindowSeconds + 1
		}},
		{"undeclared default", func(c *IntakeConfigurationV1) { c.DefaultSLAPolicy = "premium" }},
	}
	for _, testCase := range invalid {
		candidate := IntakeConfigurationV1{
			Schema: configuration.Schema, Repository: configuration.Repository,
			Policy: configuration.Policy, PolicyEventID: configuration.PolicyEventID,
			SLAPolicies:      append([]IntakeSLAPolicyV1(nil), configuration.SLAPolicies...),
			DefaultSLAPolicy: configuration.DefaultSLAPolicy,
		}
		testCase.mutate(&candidate)
		if _, err := CanonicalIntakeConfigurationV1(candidate); err == nil {
			t.Fatalf("%s was accepted", testCase.name)
		}
	}
}

// SLA deadlines are a pure function of a signed instant and an owner-signed
// window, and breach is decided from them without anybody publishing a
// timestamp.
func TestIntakeSLADeadlinesAndBreachAreDerived(t *testing.T) {
	policy := IntakeSLAPolicyV1{ID: "standard", RespondWithinSeconds: 100, ResolveWithinSeconds: 1000}
	deadlines, err := IntakeSLADeadlines(1_700_000_000, policy)
	if err != nil {
		t.Fatal(err)
	}
	if deadlines.RespondBy != 1_700_000_100 || deadlines.ResolveBy != 1_700_001_000 {
		t.Fatalf("deadlines were %+v", deadlines)
	}
	again, err := IntakeSLADeadlines(1_700_000_000, policy)
	if err != nil || again != deadlines {
		t.Fatal("deadline derivation is not deterministic")
	}
	if _, err := IntakeSLADeadlines(0, policy); err == nil {
		t.Fatal("a non-positive instant produced deadlines")
	}

	cases := []struct {
		name              string
		satisfiedAt       int64
		evaluationInstant int64
		breached          bool
	}{
		{"answered inside the window", 1_700_000_050, 1_700_009_999, false},
		{"answered exactly on the deadline", 1_700_000_100, 1_700_009_999, false},
		{"answered one second late", 1_700_000_101, 1_700_000_102, true},
		{"unanswered and not yet due", 0, 1_700_000_099, false},
		{"unanswered exactly at the deadline", 0, 1_700_000_100, false},
		{"unanswered and overdue", 0, 1_700_000_101, true},
	}
	for _, testCase := range cases {
		got := IntakeSLABreached(deadlines.RespondBy, testCase.satisfiedAt, testCase.evaluationInstant)
		if got != testCase.breached {
			t.Fatalf("%s: breach was %v", testCase.name, got)
		}
	}

	// Snoozing answers the response window but does not resolve the request.
	if !operationInList(IntakeSLAResponseOperations(), OpTriageSnooze) {
		t.Fatal("a snooze does not count as a response")
	}
	if operationInList(IntakeSLAResolutionOperations(), OpTriageSnooze) {
		t.Fatal("a snooze counts as a resolution")
	}
	if operationInList(IntakeSLAResponseOperations(), OpTriageAdmissionSet) {
		t.Fatal("moderating the queue counts as answering the request")
	}
	if !operationInList(IntakeSLAResponseOperations(), OpTriageWithdraw) || !operationInList(IntakeSLAResolutionOperations(), OpTriageWithdraw) {
		t.Fatal("requester withdrawal does not settle both SLA obligations")
	}
}

// A requester does not choose their own service-level window. The rule cannot
// live in the request canonicalizer, which has no configuration to check, so it
// is code the projection calls rather than prose in a document.
func TestIntakeSLASelectionIsNotTheRequestersChoice(t *testing.T) {
	f := newIntakeFixture(t)
	configurationEvent := tpKey(0xc2)
	configuration := IntakeConfigurationV1{
		Schema:        SchemaIntakeConfigurationV1,
		Repository:    f.repository,
		Policy:        f.policy,
		PolicyEventID: f.policyEvent,
		SLAPolicies: []IntakeSLAPolicyV1{
			{ID: "premium", RespondWithinSeconds: 3_600, ResolveWithinSeconds: 86_400},
			{ID: "standard", RespondWithinSeconds: 86_400, ResolveWithinSeconds: 604_800},
		},
		DefaultSLAPolicy: "standard",
	}

	// Naming the default, pinned to the revision it was read from, is fine.
	defaulted := f.request()
	defaulted.SLAPolicy, defaulted.ConfigurationEventID = "standard", configurationEvent
	if err := ValidateIntakeRequestSLASelection(defaulted, configuration, configurationEvent); err != nil {
		t.Fatalf("naming the default was rejected: %v", err)
	}

	// Naming the tighter declared policy is not: it would let a requester
	// manufacture a breach.
	upgraded := defaulted
	upgraded.SLAPolicy = "premium"
	if err := ValidateIntakeRequestSLASelection(upgraded, configuration, configurationEvent); err == nil {
		t.Fatal("a requester selected a non-default sla policy")
	}

	// A request pinning a different configuration revision is not judged
	// against this one.
	stale := defaulted
	stale.ConfigurationEventID = tpKey(0xc3)
	if err := ValidateIntakeRequestSLASelection(stale, configuration, configurationEvent); err == nil {
		t.Fatal("a request pinning another configuration revision was evaluated against this one")
	}

	// Naming the default and pinning it yields exactly that policy.
	effective, ok, err := EffectiveIntakeSLAPolicy(defaulted, configuration, configurationEvent)
	if err != nil || !ok || effective.ID != "standard" {
		t.Fatalf("effective policy = %+v ok=%v err=%v", effective, ok, err)
	}
	deadlines, err := IntakeSLADeadlines(1_700_000_000, effective)
	if err != nil {
		t.Fatal(err)
	}
	if deadlines.RespondBy != 1_700_086_400 {
		t.Fatalf("deadlines = %+v", deadlines)
	}

	// Naming none is well formed and means no deadline applies -- not "apply
	// whatever the current default is". Falling back would make the deadline
	// depend on which configuration revision the evaluator held, so two
	// projectors would derive different answers for one signed request and
	// rebuild equivalence would fail.
	silent := f.request()
	if err := ValidateIntakeRequestSLASelection(silent, configuration, configurationEvent); err != nil {
		t.Fatalf("naming no sla policy was rejected: %v", err)
	}
	if _, ok, err := EffectiveIntakeSLAPolicy(silent, configuration, configurationEvent); err != nil || ok {
		t.Fatalf("omitting the sla policy produced a deadline: ok=%v err=%v", ok, err)
	}
	tighter := configuration
	tighter.DefaultSLAPolicy = "premium"
	if _, ok, err := EffectiveIntakeSLAPolicy(silent, tighter, configurationEvent); err != nil || ok {
		t.Fatalf("a different default changed the answer for one signed request: ok=%v err=%v", ok, err)
	}

	// A repository declaring no default has no selectable policy at all.
	undefaulted := configuration
	undefaulted.DefaultSLAPolicy = ""
	if err := ValidateIntakeRequestSLASelection(defaulted, undefaulted, configurationEvent); err == nil {
		t.Fatal("an sla policy was selected where the repository declares no default")
	}
	if _, ok, err := EffectiveIntakeSLAPolicy(silent, undefaulted, configurationEvent); err != nil || ok {
		t.Fatalf("a repository with no default produced ok=%v err=%v", ok, err)
	}

	// A configuration for another repository cannot judge this request.
	foreign := configuration
	foreign.Repository = f.otherRepo
	if err := ValidateIntakeRequestSLASelection(defaulted, foreign, configurationEvent); err == nil {
		t.Fatal("a configuration from another repository was applied")
	}
}

// A decision names the exact revision it decided, so republishing at the same
// coordinate cannot inherit somebody else's decision.
func TestIntakeDecisionPinsTheExactRevision(t *testing.T) {
	f := newIntakeFixture(t)
	decision := f.decision(IntakeReasonActionable)
	decision.LinkedTask = "manifest-1"
	operation := f.operation(OpTriageAccept, decision)
	decoded, err := DecodeIntakeDecision(operation, 1_700_000_000)
	if err != nil {
		t.Fatalf("a valid acceptance was rejected: %v", err)
	}
	if decoded.IntakeEventID != f.intakeEvent {
		t.Fatalf("decision pinned %q", decoded.IntakeEventID)
	}

	unpinned := decision
	unpinned.IntakeEventID = ""
	if _, err := DecodeIntakeDecision(f.operation(OpTriageAccept, unpinned), 1_700_000_000); err == nil {
		t.Fatal("a decision without a revision pin was accepted")
	}

	// The target and the payload cannot disagree about which request was
	// decided.
	mismatched := decision
	mismatched.Intake = f.otherIntake
	if _, err := DecodeIntakeDecision(f.operation(OpTriageAccept, mismatched), 1_700_000_000); err == nil {
		t.Fatal("a decision naming a different request than its target was accepted")
	}

	// The parent frontier is committed, so a truncated parent list is a
	// refusal rather than a different position in the stream.
	reparented := f.operation(OpTriageAccept, decision)
	reparented.Parents = []string{strings.Repeat("9", 64)}
	if _, err := DecodeIntakeDecision(reparented, 1_700_000_000); err == nil {
		t.Fatal("a decision whose parents disagree with its frontier digest was accepted")
	}
}

// Withdrawal is an additive wire revision rather than an extension of the
// frozen V1 vocabulary. The new schema is valid for exactly one operation, and
// only the submitter encoded in the intake coordinate may sign it.
func TestIntakeWithdrawalIsVersionedAndAuthorBound(t *testing.T) {
	f := newIntakeFixture(t)
	withdrawal := f.decision(IntakeReasonRequesterWithdrawal)
	withdrawal.Schema = SchemaIntakeDecisionV2

	operation, err := BuildIntakeDecisionOperation(OpTriageWithdraw, withdrawal, f.policy, f.policyEvent, "", nil, 1_700_000_000)
	if err != nil {
		t.Fatalf("build withdrawal: %v", err)
	}
	decoded, err := DecodeIntakeDecision(operation, 1_700_000_000)
	if err != nil || decoded.Schema != SchemaIntakeDecisionV2 {
		t.Fatalf("decode withdrawal = %+v err=%v", decoded, err)
	}
	if _, err := ValidateOperationEvent(tpOperationEvent(t, operation, f.outsider, 1_700_000_000)); err != nil {
		t.Fatalf("submitter-authored withdrawal was rejected: %v", err)
	}
	if _, err := ValidateOperationEvent(tpOperationEvent(t, operation, f.owner, 1_700_000_000)); err == nil {
		t.Fatal("repository owner withdrew somebody else's intake")
	}
	if _, err := ValidateOperationEvent(tpOperationEvent(t, operation, f.writer, 1_700_000_000)); err == nil {
		t.Fatal("triager withdrew somebody else's intake")
	}

	v1 := withdrawal
	v1.Schema = SchemaIntakeDecisionV1
	if _, err := DecodeIntakeDecision(f.operation(OpTriageWithdraw, v1), 1_700_000_000); err == nil {
		t.Fatal("triage/withdraw was accepted under the frozen V1 schema")
	}
	v2Decline := f.decision(IntakeReasonOutOfScope)
	v2Decline.Schema = SchemaIntakeDecisionV2
	if _, err := DecodeIntakeDecision(f.operation(OpTriageDecline, v2Decline), 1_700_000_000); err == nil {
		t.Fatal("a frozen V1 operation was accepted under the withdrawal schema")
	}

	for name, mutate := range map[string]func(*IntakeDecisionV1){
		"foreign reason": func(d *IntakeDecisionV1) { d.Reason = IntakeReasonOutOfScope },
		"narrative note": func(d *IntakeDecisionV1) { d.Note = "changed my mind" },
		"linked task":    func(d *IntakeDecisionV1) { d.LinkedTask = "manifest-1" },
	} {
		candidate := withdrawal
		mutate(&candidate)
		if _, err := DecodeIntakeDecision(f.operation(OpTriageWithdraw, candidate), 1_700_000_000); err == nil {
			t.Fatalf("withdrawal with %s was accepted", name)
		}
	}
	withGrant := f.operation(OpTriageWithdraw, withdrawal)
	withGrant.Grant = f.policyEvent
	if _, err := DecodeIntakeDecision(withGrant, 1_700_000_000); err == nil {
		t.Fatal("withdrawal carrying a grant was accepted")
	}
	withImport := f.operation(OpTriageWithdraw, withdrawal)
	withImport.Import = &ImportMetadata{BatchID: "batch", Source: "legacy", SourceID: "withdrawal"}
	if _, err := DecodeIntakeDecision(withImport, 1_700_000_000); err == nil {
		t.Fatal("withdrawal carrying import metadata was accepted")
	}
}

func TestIntakeDecisionActionFieldsAreExclusive(t *testing.T) {
	f := newIntakeFixture(t)
	valid := []struct {
		op       OperationName
		decision func() IntakeDecisionV1
	}{
		{OpTriageAccept, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonActionable)
			d.LinkedTask = "manifest-1"
			return d
		}},
		{OpTriageDecline, func() IntakeDecisionV1 { return f.decision(IntakeReasonOutOfScope) }},
		{OpTriageMerge, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonDuplicate)
			d.MergeTarget = &IntakeMergeTargetV1{Type: IntakeMergeIntoIntake, Intake: f.otherIntake, IntakeEventID: f.policyEvent}
			return d
		}},
		{OpTriageMerge, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonDuplicate)
			d.MergeTarget = &IntakeMergeTargetV1{Type: IntakeMergeIntoTask, Task: "manifest-7"}
			return d
		}},
		{OpTriageSnooze, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonDeferred)
			d.SnoozeUntil = 1_700_086_400
			return d
		}},
		{OpTriageRoute, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonOwnedElsewhere)
			d.RouteTarget = &IntakeRouteTargetV1{Type: IntakeRouteToQueue, Queue: "platform"}
			return d
		}},
		{OpTriageAdmissionSet, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonFalsePositive)
			d.Disposition = IntakeDispositionAdmitted
			return d
		}},
		{OpTriageAdmissionSet, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonSpam)
			d.Disposition = IntakeDispositionQuarantined
			return d
		}},
		{OpTriageWithdraw, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonRequesterWithdrawal)
			d.Schema = SchemaIntakeDecisionV2
			return d
		}},
	}
	for _, testCase := range valid {
		if _, err := DecodeIntakeDecision(f.operation(testCase.op, testCase.decision()), 1_700_000_000); err != nil {
			t.Fatalf("a valid %s was rejected: %v", testCase.op, err)
		}
	}

	invalid := []struct {
		name     string
		op       OperationName
		decision func() IntakeDecisionV1
	}{
		{"accept without a task", OpTriageAccept, func() IntakeDecisionV1 { return f.decision(IntakeReasonActionable) }},
		{"decline carrying a task", OpTriageDecline, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonOutOfScope)
			d.LinkedTask = "manifest-1"
			return d
		}},
		{"merge without a target", OpTriageMerge, func() IntakeDecisionV1 { return f.decision(IntakeReasonDuplicate) }},
		{"merge into itself", OpTriageMerge, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonDuplicate)
			d.MergeTarget = &IntakeMergeTargetV1{Type: IntakeMergeIntoIntake, Intake: f.coordinate, IntakeEventID: f.policyEvent}
			return d
		}},
		{"merge into an unpinned intake", OpTriageMerge, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonDuplicate)
			d.MergeTarget = &IntakeMergeTargetV1{Type: IntakeMergeIntoIntake, Intake: f.otherIntake}
			return d
		}},
		{"merge target carrying both kinds", OpTriageMerge, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonDuplicate)
			d.MergeTarget = &IntakeMergeTargetV1{Type: IntakeMergeIntoTask, Task: "manifest-7", Intake: f.otherIntake}
			return d
		}},
		{"snooze into the past", OpTriageSnooze, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonDeferred)
			d.SnoozeUntil = 1_699_999_999
			return d
		}},
		{"snooze beyond the horizon", OpTriageSnooze, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonDeferred)
			d.SnoozeUntil = 1_700_000_000 + MaxIntakeSnoozeHorizonSeconds + 1
			return d
		}},
		{"route without a target", OpTriageRoute, func() IntakeDecisionV1 { return f.decision(IntakeReasonOwnedElsewhere) }},
		{"route to an unknown target type", OpTriageRoute, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonOwnedElsewhere)
			d.RouteTarget = &IntakeRouteTargetV1{Type: "team", Queue: "platform"}
			return d
		}},
		{"admission-set without a disposition", OpTriageAdmissionSet, func() IntakeDecisionV1 {
			return f.decision(IntakeReasonFalsePositive)
		}},
		{"releasing as spam", OpTriageAdmissionSet, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonSpam)
			d.Disposition = IntakeDispositionAdmitted
			return d
		}},
		{"quarantining as a false positive", OpTriageAdmissionSet, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonFalsePositive)
			d.Disposition = IntakeDispositionQuarantined
			return d
		}},
		{"accepting for a spam reason", OpTriageAccept, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonSpam)
			d.LinkedTask = "manifest-1"
			return d
		}},
		{"declining as actionable", OpTriageDecline, func() IntakeDecisionV1 { return f.decision(IntakeReasonActionable) }},
		{"unknown reason", OpTriageDecline, func() IntakeDecisionV1 { return f.decision("because") }},
		{"disposition on a decline", OpTriageDecline, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonSpam)
			d.Disposition = IntakeDispositionQuarantined
			return d
		}},
		{"untrimmed note", OpTriageDecline, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonOutOfScope)
			d.Note = "  padded  "
			return d
		}},
		{"oversized note", OpTriageDecline, func() IntakeDecisionV1 {
			d := f.decision(IntakeReasonOutOfScope)
			d.Note = strings.Repeat("x", MaxIntakeDecisionNoteBytes+1)
			return d
		}},
	}
	for _, testCase := range invalid {
		if _, err := DecodeIntakeDecision(f.operation(testCase.op, testCase.decision()), 1_700_000_000); err == nil {
			t.Fatalf("%s was accepted", testCase.name)
		}
	}
}

// A triage operation is about a request, never about a task, and the generic
// "requires value" fallback must never be what reserves its name.
func TestTriageOperationEnvelopeIsConstrained(t *testing.T) {
	f := newIntakeFixture(t)
	decision := f.decision(IntakeReasonOutOfScope)

	untyped := f.operation(OpTriageDecline, decision)
	untyped.Value = json.RawMessage(`{"anything":true}`)
	if _, err := DecodeIntakeDecision(untyped, 1_700_000_000); err == nil {
		t.Fatal("an untyped triage value was accepted")
	}

	cases := []struct {
		name   string
		mutate func(*Operation)
	}{
		{"task selector", func(o *Operation) { o.TaskID = "manifest-1" }},
		{"field selector", func(o *Operation) { o.Field = "status" }},
		{"dependency edge", func(o *Operation) { o.Edge = &DependencyEdge{ID: "e", Source: "a", Target: "b", Type: "blocks"} }},
		{"checkpoint base", func(o *Operation) { o.BaseCheckpoint = "30911:" + f.owner + ":task:x:y" }},
		{"workflow pin", func(o *Operation) { o.Workflow, o.WorkflowEventID = "30910:x:workflow:y:current", f.policyEvent }},
		{"no target", func(o *Operation) { o.Targets = nil }},
		{"two targets", func(o *Operation) { o.Targets = []string{f.coordinate, f.otherIntake} }},
		{"a target that is not an intake", func(o *Operation) { o.Targets = []string{f.policy} }},
		{"no value", func(o *Operation) { o.Value = nil }},
	}
	for _, testCase := range cases {
		operation := f.operation(OpTriageDecline, decision)
		testCase.mutate(&operation)
		if _, err := DecodeIntakeDecision(operation, 1_700_000_000); err == nil {
			t.Fatalf("a triage operation with a %s was accepted", testCase.name)
		}
	}

	// A decision anchored in a repository other than the request's is refused.
	foreign := f.operation(OpTriageDecline, decision)
	foreign.Repository = f.otherRepo
	if _, err := DecodeIntakeDecision(foreign, 1_700_000_000); err == nil {
		t.Fatal("a decision in the wrong repository was accepted")
	}

	// A non-positive signed instant cannot bound a snooze horizon.
	if _, err := DecodeIntakeDecision(f.operation(OpTriageDecline, decision), 0); err == nil {
		t.Fatal("a decision with no signed instant was accepted")
	}
}

// Structural validation can only prove a pin is a well-formed event ID. The
// resolver is the chokepoint that proves it belongs to the coordinate beside
// it, because a decision applied to A while audited against B fails silently.
func TestIntakeDecisionPinsAreBoundToResolvedRevisions(t *testing.T) {
	f := newIntakeFixture(t)
	canonical, err := CanonicalIntakeRequestV1(f.request())
	if err != nil {
		t.Fatal(err)
	}
	subject := ResolvedIntakeRevisionV1{Coordinate: f.coordinate, EventID: f.intakeEvent, CreatedAt: 1_699_999_000, Request: canonical}
	if err := subject.Validate(); err != nil {
		t.Fatalf("a consistent resolved revision was rejected: %v", err)
	}

	decision := f.decision(IntakeReasonOutOfScope)
	if err := ValidateIntakeDecisionPins(decision, 1_700_000_000, subject, nil); err != nil {
		t.Fatalf("a correctly pinned decision was rejected: %v", err)
	}

	// A pin that is well-formed hex but belongs to another revision is caught
	// here and nowhere else.
	wrongRevision := decision
	wrongRevision.IntakeEventID = tpKey(0xc5)
	if _, err := DecodeIntakeDecision(f.operation(OpTriageDecline, wrongRevision), 1_700_000_000); err != nil {
		t.Fatalf("structural validation was expected to accept a well-formed foreign pin: %v", err)
	}
	if err := ValidateIntakeDecisionPins(wrongRevision, 1_700_000_000, subject, nil); err == nil {
		t.Fatal("a decision pinning another revision was bound to this one")
	}

	// A resolved revision whose payload disagrees with its coordinate is
	// refused, so a mis-indexed row cannot enter the fold.
	mismatched := subject
	other := f.request()
	other.Title = "Something else entirely"
	if mismatched.Request, err = CanonicalIntakeRequestV1(other); err != nil {
		t.Fatal(err)
	}
	if err := mismatched.Validate(); err == nil {
		t.Fatal("a resolved revision whose payload does not match its coordinate was accepted")
	}

	// A merge into another intake must resolve its survivor; a merge into a
	// task must not.
	otherCanonical, err := CanonicalIntakeRequestV1(other)
	if err != nil {
		t.Fatal(err)
	}
	survivor := ResolvedIntakeRevisionV1{Coordinate: f.otherIntake, EventID: tpKey(0xc6), CreatedAt: 1_699_999_000, Request: otherCanonical}
	merge := f.decision(IntakeReasonDuplicate)
	merge.MergeTarget = &IntakeMergeTargetV1{Type: IntakeMergeIntoIntake, Intake: f.otherIntake, IntakeEventID: survivor.EventID}
	if err := ValidateIntakeDecisionPins(merge, 1_700_000_000, subject, &survivor); err != nil {
		t.Fatalf("a correctly pinned merge was rejected: %v", err)
	}
	if err := ValidateIntakeDecisionPins(merge, 1_700_000_000, subject, nil); err == nil {
		t.Fatal("a merge into another intake was accepted with no resolved survivor")
	}
	staleSurvivor := survivor
	staleSurvivor.EventID = tpKey(0xc7)
	if err := ValidateIntakeDecisionPins(merge, 1_700_000_000, subject, &staleSurvivor); err == nil {
		t.Fatal("a merge whose survivor pin does not match the resolved revision was accepted")
	}
	taskMerge := f.decision(IntakeReasonDuplicate)
	taskMerge.MergeTarget = &IntakeMergeTargetV1{Type: IntakeMergeIntoTask, Task: "manifest-7"}
	if err := ValidateIntakeDecisionPins(taskMerge, 1_700_000_000, subject, &survivor); err == nil {
		t.Fatal("a merge into a task resolved a surviving intake")
	}
	if err := ValidateIntakeDecisionPins(taskMerge, 1_700_000_000, subject, nil); err != nil {
		t.Fatalf("a merge into a task was rejected: %v", err)
	}

	// A decision whose target coordinate is not the resolved one is refused.
	elsewhere := decision
	elsewhere.Intake = f.otherIntake
	if err := ValidateIntakeDecisionPins(elsewhere, 1_700_000_000, subject, nil); err == nil {
		t.Fatal("a decision about another request was bound to this one")
	}

	// A decision cannot answer a request that had not been signed yet. That is
	// not a late answer, it is an incoherent one.
	if err := ValidateIntakeDecisionPins(decision, subject.CreatedAt-1, subject, nil); err == nil {
		t.Fatal("a decision predating the revision it decided was accepted")
	}

	// Evidence built by hand, rather than extracted from an event, cannot
	// declare two proof-of-work targets and be judged by the friendlier one.
	if err := (IntakeEventEvidenceV1{Author: f.outsider, EventID: f.intakeEvent, NonceTargets: []int{30, 1}}).Validate(); err == nil {
		t.Fatal("evidence declaring two proof-of-work targets was accepted")
	}
	if err := (IntakeEventEvidenceV1{Author: f.outsider, EventID: f.intakeEvent, NonceTargets: []int{MaxIntakeDifficultyBits + 1}}).Validate(); err == nil {
		t.Fatal("evidence declaring an impossible proof-of-work target was accepted")
	}
	twoTargets := f.applied(&RepositoryIntakeSettingsV1{Mode: IntakeModeProofOfWork, MinDifficultyBits: 1})
	if _, err := EvaluateIntakeAdmission(twoTargets, IntakeEventEvidenceV1{
		Author: f.outsider, EventID: "000f" + strings.Repeat("0", 60), NonceTargets: []int{30, 1},
	}); err == nil {
		t.Fatal("admission judged a submission declaring two proof-of-work targets")
	}
}

func TestTriageVocabularyIsClosedAndComplete(t *testing.T) {
	operations := TriageOperations()
	expected := []OperationName{
		OpTriageAccept, OpTriageAdmissionSet, OpTriageDecline,
		OpTriageMerge, OpTriageRoute, OpTriageSnooze, OpTriageWithdraw,
	}
	if !reflect.DeepEqual(operations, expected) {
		t.Fatalf("triage operations are %v", operations)
	}
	for _, op := range operations {
		domain, ok := op.Domain()
		if !ok || domain != DomainTriage {
			t.Fatalf("operation %q is not in the triage domain", op)
		}
		family, ok := op.Family()
		if !ok || family != FamilyTriage {
			t.Fatalf("operation %q is not in the triage family", op)
		}
	}
	if !DomainTriage.Valid() || DomainTriage.Topic() != "manifest:triage" {
		t.Fatalf("triage domain topic is %q", DomainTriage.Topic())
	}
	if OperationName("triage/reopen").Valid() {
		t.Fatal("an unknown triage operation validated")
	}

	// Every state has exactly one operation that establishes it, except `new`,
	// which is the fold's identity element and is therefore never authored.
	for _, state := range IntakeStates() {
		if state == IntakeStateNew {
			continue
		}
		found := 0
		for _, op := range operations {
			if established, ok := IntakeDecisionState(op); ok && established == state {
				found++
			}
		}
		if found != 1 {
			t.Fatalf("state %q is established by %d operations", state, found)
		}
	}
	if _, ok := IntakeDecisionState(OpTriageAdmissionSet); ok {
		t.Fatal("moderating the queue establishes a triage state")
	}
	for _, state := range []IntakeStateV1{IntakeStateAccepted, IntakeStateDeclined, IntakeStateMerged, IntakeStateWithdrawn} {
		if !state.Terminal() {
			t.Fatalf("state %q is not terminal", state)
		}
	}
	for _, state := range []IntakeStateV1{IntakeStateNew, IntakeStateSnoozed, IntakeStateRouted} {
		if state.Terminal() {
			t.Fatalf("state %q is terminal", state)
		}
	}

	// Every reason names at least one operation it may accompany, and every
	// vocabulary accessor agrees with the map behind it.
	for _, reason := range IntakeDecisionReasons() {
		if !reason.Valid() || len(IntakeDecisionReasonOperations(reason)) == 0 {
			t.Fatalf("reason %q accompanies no operation", reason)
		}
	}
	if IntakeDecisionReasonV1("looks-wrong").Valid() {
		t.Fatal("an unknown decision reason validated")
	}
	if IntakeDecisionReasonV1(IntakeReasonRequesterWithdrawal).Valid() || len(IntakeDecisionReasonOperations(IntakeReasonRequesterWithdrawal)) != 0 {
		t.Fatal("the V2 withdrawal reason leaked into the frozen V1 vocabulary")
	}
	if IntakeStateWithdrawn.ValidV1() || stateInList(IntakeStatesV1(), IntakeStateWithdrawn) {
		t.Fatal("the V2 withdrawn state leaked into the frozen V1 state vocabulary")
	}
	for _, sources := range [][]string{
		vocabularyStrings(IntakeSources()), vocabularyStrings(IntakeModes()),
		vocabularyStrings(IntakeDispositions()), vocabularyStrings(IntakeAdmissionReasons()),
		vocabularyStrings(IntakeRequesterTypes()), vocabularyStrings(IntakeMergeTargetTypes()),
		vocabularyStrings(IntakeRouteTargetTypes()),
	} {
		for index := 1; index < len(sources); index++ {
			if sources[index-1] >= sources[index] {
				t.Fatalf("vocabulary %v is not sorted and unique", sources)
			}
		}
	}
	intakeNS, ok := EntityIntake.Namespace()
	if !ok || intakeNS != "intake" {
		t.Fatalf("intake namespace is %q", intakeNS)
	}
	configNS, ok := EntityIntakeConfiguration.Namespace()
	if !ok || configNS != "intake-config" {
		t.Fatalf("intake configuration namespace is %q", configNS)
	}
}

func stateInList(values []IntakeState, target IntakeState) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func vocabularyStrings[T ~string](values []T) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		out = append(out, string(value))
	}
	return out
}
