package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"

	gonostr "fiatjaf.com/nostr"
)

// An intake request is what somebody outside the writer list can say.
//
// This is the one entity family a non-writer may author, and that is the whole
// point of it: a customer, an outside contributor, or an agent with no grant
// has to be able to state a request in signed form, or the only way into a
// repository's work queue is through somebody who already has write access.
// Submission is therefore bounded by the repository policy's intake settings
// rather than by the writer list, it fails closed when no owner has opted in,
// and a submission that fails the admission test is quarantined rather than
// dropped.
//
// What this schema deliberately cannot express is a decision. There is no
// triage state here, no disposition, no linked task, and no merged-into
// reference -- not as fields that validation refuses, but as fields that do not
// exist. The proposal/accepted distinction is structural: a document labelled
// `manifest.intake-request.v1` is a request and can only be a request, so there
// is no shape a requester can sign that asserts a triager accepted them. The
// decided state is the deterministic fold of the `triage` operation stream over
// this request, and it lives in the projection, never on this wire form.
const SchemaIntakeRequestV1 = "manifest.intake-request.v1"

// Frozen intake request bounds.
//
// The aggregate caps exist because the per-field caps do not add up to a
// publishable event: thirty-two four-kilobyte values is 128 KiB of form data
// before title, body, and JSON overhead, and relay event limits vary. The
// complete canonical payload is bounded so the request that validates locally
// is one a relay will plausibly accept -- though nothing in a protocol can
// promise that, so the submission command reports per-relay results.
const (
	// MaxIntakeTitleBytes bounds the required one-line summary.
	MaxIntakeTitleBytes = 512
	// MaxIntakeBodyBytes bounds the optional narrative.
	MaxIntakeBodyBytes = 16 << 10
	// MaxIntakeFormFields bounds how many structured answers one request may
	// carry.
	MaxIntakeFormFields = 32
	// MaxIntakeFormKeyBytes bounds one form key.
	MaxIntakeFormKeyBytes = 64
	// MaxIntakeFormValueBytes bounds one form value.
	MaxIntakeFormValueBytes = 4 << 10
	// MaxIntakeFormTotalValueBytes bounds every form value together.
	MaxIntakeFormTotalValueBytes = 32 << 10
	// MaxIntakeRequestBytes bounds the complete canonical typed payload.
	MaxIntakeRequestBytes = 64 << 10
	// MaxIntakeRequesterRefBytes bounds an opaque requester reference. It uses
	// the shared opaque-reference grammar, so the field cannot express a URL,
	// an address, a credential, or whitespace: a signed request is readable by
	// everyone who can read the repository, and an adapter that can resolve
	// "who is customer 41f2" already holds that mapping out of band.
	MaxIntakeRequesterRefBytes = 128
)

// IntakeSourceV1 is the closed vocabulary of where a request came from.
//
// Source is descriptive, never authorizing. An outside submitter picking
// `integration` gains nothing: admission is decided from the event's author
// against owner-signed settings, and the source only says how the request
// reached the repository.
type IntakeSourceV1 string

const (
	// IntakeSourceSelfService is a person stating their own request. The
	// requester is that person, and it must be the signer.
	IntakeSourceSelfService IntakeSourceV1 = "self-service"
	// IntakeSourceAgent is an autonomous agent stating its own request. It is
	// held to the same rule as self-service -- the requester is the signer --
	// so an agent is a principal submitting for itself, never a conduit for
	// somebody whose identity it merely asserts. Agents relaying requests on
	// behalf of a third party use `integration`, whose requester is opaque and
	// therefore visibly unattested.
	IntakeSourceAgent IntakeSourceV1 = "agent"
	// IntakeSourceIntegration is an adapter relaying a request from another
	// system.
	IntakeSourceIntegration IntakeSourceV1 = "integration"
	// IntakeSourceEmail is a request that arrived by mail.
	IntakeSourceEmail IntakeSourceV1 = "email"
	// IntakeSourceImport is a request carried over from a prior tracker.
	IntakeSourceImport IntakeSourceV1 = "import"
)

var intakeSources = map[IntakeSourceV1]struct{}{
	IntakeSourceSelfService: {}, IntakeSourceAgent: {}, IntakeSourceIntegration: {},
	IntakeSourceEmail: {}, IntakeSourceImport: {},
}

func (s IntakeSourceV1) Valid() bool {
	_, ok := intakeSources[s]
	return ok
}

// SelfAsserted reports whether a source requires the requester to be the
// signer. These are the sources where the request names a principal who signed
// it; every other source names an opaque reference nobody has attested.
func (s IntakeSourceV1) SelfAsserted() bool {
	return s == IntakeSourceSelfService || s == IntakeSourceAgent
}

// IntakeSources returns the complete sorted source vocabulary so consumers and
// documentation are checked against it rather than a hand-maintained copy.
func IntakeSources() []IntakeSourceV1 {
	out := make([]IntakeSourceV1, 0, len(intakeSources))
	for source := range intakeSources {
		out = append(out, source)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// IntakeRequesterTypeV1 is the closed vocabulary of who a request is for.
//
// It is a discriminated union rather than two optional fields, because two
// optional fields admit a request that names both a public key and an opaque
// reference and leaves a reader to decide which one is the requester.
type IntakeRequesterTypeV1 string

const (
	// IntakeRequesterPrincipal names a Nostr principal.
	IntakeRequesterPrincipal IntakeRequesterTypeV1 = "principal"
	// IntakeRequesterOpaque names a reference some adapter resolves out of
	// band. Nothing about that adapter, and no address of the requester, is in
	// signed state.
	IntakeRequesterOpaque IntakeRequesterTypeV1 = "opaque"
)

func (t IntakeRequesterTypeV1) Valid() bool {
	return t == IntakeRequesterPrincipal || t == IntakeRequesterOpaque
}

// IntakeRequesterTypes returns the complete sorted requester vocabulary.
func IntakeRequesterTypes() []IntakeRequesterTypeV1 {
	return []IntakeRequesterTypeV1{IntakeRequesterOpaque, IntakeRequesterPrincipal}
}

// IntakeRequesterV1 is who the request is for, which is not necessarily who
// signed it. The signer is always the submitter, and the submitter is the only
// identity admission is decided against.
type IntakeRequesterV1 struct {
	Type IntakeRequesterTypeV1 `json:"type"`
	// PubKey is set exactly for a principal requester.
	PubKey string `json:"pubkey,omitempty"`
	// Ref is set exactly for an opaque requester.
	Ref string `json:"ref,omitempty"`
}

// IntakeFormFieldV1 is one structured answer.
type IntakeFormFieldV1 struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// IntakeFormV1 is the bounded structured part of a request.
//
// When a template is named it is pinned to an exact revision, because form
// semantics that resolved through a replaceable coordinate would let a later
// template revision retroactively change whether an already-signed request was
// well formed. Validating field keys and values against a template's
// DEFINITIONS is the templates workstream's contract (nostrig-bhx): this
// revision checks the pin structurally and treats definition conformance as
// advisory, evaluated only when that exact template revision is available and
// never by falling back to the current one.
type IntakeFormV1 struct {
	TemplateRef     string              `json:"template_ref,omitempty"`
	TemplateEventID string              `json:"template_event_id,omitempty"`
	Fields          []IntakeFormFieldV1 `json:"fields,omitempty"`
}

// IntakeRequestV1 is the closed typed payload of a kind-30910 intake entity.
//
// There is no `previous_event_id` and no succession rule, and that omission is
// deliberate. Nostr replacement is selected by created_at, not by a named
// predecessor, so an in-place correction can make the exact revision a triager
// decided unavailable from the relays that dropped it -- which is precisely the
// audit property this family exists to have. A correction is therefore a new
// request under a new identity that names the one it supersedes, and every
// triage decision pins the exact intake revision it decided so a republished
// coordinate can never inherit a decision made about different words.
type IntakeRequestV1 struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	// Policy and PolicyEventID pin the repository policy revision the
	// requester read the intake settings from. They are audit evidence of what
	// the submitter was told, not the authority for admission: admission is
	// decided against the policy revision in force when the request is
	// projected, so revising policy does not retroactively quarantine every
	// request signed before it.
	Policy        string `json:"policy"`
	PolicyEventID string `json:"policy_event_id"`
	// IntakeID is the lowercase SHA-256 of the canonical request with this
	// field empty. It is derived rather than chosen, and that is what turns the
	// audit guarantee from a convention into a structural fact.
	//
	// Dropping in-place corrections is not enough by itself: with a chosen
	// identifier, nothing stops a submitter from publishing different words at
	// the same replaceable coordinate, and relays retain only the newer event
	// -- so a decision that pinned the revision a triager actually read would
	// point at content nobody can fetch any more. Binding identity to content
	// makes that impossible rather than discouraged: different words are a
	// different coordinate, so a correction cannot displace the request it
	// corrects, and republishing byte-identical content is idempotent.
	IntakeID  string            `json:"intake_id"`
	Source    IntakeSourceV1    `json:"source"`
	Requester IntakeRequesterV1 `json:"requester"`
	Title     string            `json:"title"`
	Body      string            `json:"body,omitempty"`
	Form      IntakeFormV1      `json:"form"`
	// SLAPolicy names the service-level policy this request is measured
	// against. A requester may not choose it freely: it must equal the
	// repository's default, or be absent when the repository declares none.
	// Free selection would let a hostile requester pick the slowest window to
	// suppress a breach or the tightest one to manufacture it.
	SLAPolicy string `json:"sla_policy,omitempty"`
	// ConfigurationEventID pins the exact intake-configuration revision the
	// named SLA policy was read from, so the windows a request is judged
	// against are the ones that existed when it was made.
	ConfigurationEventID string `json:"configuration_event_id,omitempty"`
	// SupersedesIntake optionally names the intake coordinate this request
	// replaces. It is a claim by the requester, not an authorization: a
	// triager decides whether to merge them.
	SupersedesIntake string `json:"supersedes_intake,omitempty"`
}

// IntakeRequestID derives the content-bound identity of one request: the
// lowercase SHA-256 of the canonical payload with intake_id empty.
//
// Two submitters sending identical words derive the same identifier. That is
// harmless, because the author participates in the coordinate -- and it is also
// why the projection MUST key on the coordinate and never on the identifier
// alone.
func IntakeRequestID(input IntakeRequestV1) (string, error) {
	payload := input
	payload.IntakeID = ""
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode intake request identity: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// IntakeIdentifier reports whether value is a canonical intake identifier: a
// lowercase SHA-256 digest.
//
// The grammar is fixed rather than "some bounded string" so an identifier
// cannot carry Unicode, mixed case, or visually confusable characters, and it
// is a digest rather than a random value so that identity and content cannot
// come apart.
func IntakeIdentifier(value string) bool {
	return lowerHexID(value)
}

// RepositoryCoordinateOwner returns the public key that owns a kind-30617
// repository coordinate. The owner is part of the coordinate, so ownership is a
// structural fact rather than something a reader has to be told.
func RepositoryCoordinateOwner(repository string) (string, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", err
	}
	parts := strings.SplitN(repository, ":", 3)
	owner := parts[1]
	if !lowerHexID(owner) {
		return "", fmt.Errorf("repository coordinate owner must be a lowercase public key")
	}
	return owner, nil
}

// IntakeRequestDValue builds intake:<encoded-repository>:<intake-id>.
//
// A request is anchored at its repository rather than at a team or a project,
// because triage is where a request is assigned to either of those: anchoring
// at a destination would require a requester to know the answer to the question
// they are asking.
func IntakeRequestDValue(repository, intakeID string) (string, error) {
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", fmt.Errorf("intake repository: %w", err)
	}
	if !IntakeIdentifier(intakeID) {
		return "", fmt.Errorf("intake id must be a lowercase SHA-256 digest")
	}
	return EntityDValue(EntityIntake, repository, intakeID)
}

// IntakeRequestCoordinate builds the addressable kind-30910 coordinate of one
// request. The submitter is its author, so the coordinate names them.
func IntakeRequestCoordinate(submitter, repository, intakeID string) (string, error) {
	if _, err := IntakeRequestDValue(repository, intakeID); err != nil {
		return "", err
	}
	return EntityCoordinate(EntityIntake, submitter, repository, intakeID)
}

// ParseIntakeRequestCoordinate decomposes an intake coordinate into its
// submitter, anchor repository, and intake id.
func ParseIntakeRequestCoordinate(coordinate string) (submitter, repository, intakeID string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	repository, intakeID, err = parseEntityCoordinate(coordinate, EntityIntake)
	if err != nil {
		return "", "", "", err
	}
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", "", "", fmt.Errorf("intake coordinate scope: %w", err)
	}
	if !IntakeIdentifier(intakeID) {
		return "", "", "", fmt.Errorf("intake coordinate id must be a lowercase SHA-256 digest")
	}
	submitter = parts[1]
	if !lowerHexID(submitter) {
		return "", "", "", fmt.Errorf("intake coordinate submitter must be a lowercase public key")
	}
	return submitter, repository, intakeID, nil
}

// IntakeCoordinateRepository returns the anchor repository of an intake
// coordinate without requiring the caller to name the rest of it.
func IntakeCoordinateRepository(coordinate string) (string, error) {
	_, repository, _, err := ParseIntakeRequestCoordinate(coordinate)
	return repository, err
}

// CanonicalIntakeRequestV1 validates a request payload and returns its
// canonical form. Form fields are sorted by key, so two clients that gathered
// the same answers in a different order produce the same bytes.
func CanonicalIntakeRequestV1(input IntakeRequestV1) (IntakeRequestV1, error) {
	payload := input
	if payload.Schema != SchemaIntakeRequestV1 {
		return IntakeRequestV1{}, fmt.Errorf("intake request schema must be %s", SchemaIntakeRequestV1)
	}
	if err := validateRepositoryCoordinate(payload.Repository); err != nil {
		return IntakeRequestV1{}, fmt.Errorf("repository: %w", err)
	}
	if err := validatePolicyCoordinate(payload.Policy, payload.Repository); err != nil {
		return IntakeRequestV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return IntakeRequestV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if !payload.Source.Valid() {
		return IntakeRequestV1{}, fmt.Errorf("unknown intake source %q", payload.Source)
	}
	requester, err := canonicalIntakeRequester(payload.Source, payload.Requester)
	if err != nil {
		return IntakeRequestV1{}, err
	}
	payload.Requester = requester
	if !intakeText(payload.Title, MaxIntakeTitleBytes) {
		return IntakeRequestV1{}, fmt.Errorf("title must be canonical non-empty UTF-8 no longer than %d bytes", MaxIntakeTitleBytes)
	}
	if isSentinelTitle(payload.Title) {
		return IntakeRequestV1{}, fmt.Errorf("sentinel titles are reserved and must not be submitted as new content")
	}
	if payload.Body != "" && !intakeText(payload.Body, MaxIntakeBodyBytes) {
		return IntakeRequestV1{}, fmt.Errorf("body must be canonical UTF-8 no longer than %d bytes", MaxIntakeBodyBytes)
	}
	form, err := canonicalIntakeForm(payload.Repository, payload.Form)
	if err != nil {
		return IntakeRequestV1{}, err
	}
	payload.Form = form

	switch {
	case payload.SLAPolicy == "":
		if payload.ConfigurationEventID != "" {
			return IntakeRequestV1{}, fmt.Errorf("configuration_event_id requires an sla_policy")
		}
	default:
		if !teamPolicyIdentifier(payload.SLAPolicy) {
			return IntakeRequestV1{}, fmt.Errorf("sla_policy must be a canonical lowercase identifier no longer than %d bytes", MaxTeamPolicyIdentifierBytes)
		}
		if !lowerHexID(payload.ConfigurationEventID) {
			// A window that resolved through a replaceable coordinate would let
			// a later configuration revision change the deadline an existing
			// request is judged against, which is the one thing a service-level
			// commitment cannot survive.
			return IntakeRequestV1{}, fmt.Errorf("an sla_policy must pin the configuration_event_id it was read from")
		}
	}

	if payload.SupersedesIntake != "" {
		repository, err := IntakeCoordinateRepository(payload.SupersedesIntake)
		if err != nil {
			return IntakeRequestV1{}, fmt.Errorf("supersedes_intake: %w", err)
		}
		if repository != payload.Repository {
			return IntakeRequestV1{}, fmt.Errorf("supersedes_intake is not anchored in repository %s", payload.Repository)
		}
		// Whether it names *this* request is settled where the signer is
		// known: two submitters may derive the same identifier from identical
		// words, so comparing the d value alone would refuse one of them the
		// right to supersede the other.
	}

	// The identity is derived from everything above, so it is computed last and
	// then required to match. An empty value is completed rather than refused,
	// which lets a caller hand over a document without an identity; a caller
	// that stated one has to have stated the right one.
	identity, err := IntakeRequestID(payload)
	if err != nil {
		return IntakeRequestV1{}, err
	}
	switch payload.IntakeID {
	case "":
		payload.IntakeID = identity
	case identity:
	default:
		return IntakeRequestV1{}, fmt.Errorf("intake_id is not the digest of the request content")
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return IntakeRequestV1{}, fmt.Errorf("encode intake request: %w", err)
	}
	if len(encoded) > MaxIntakeRequestBytes {
		return IntakeRequestV1{}, fmt.Errorf("intake request exceeds %d bytes", MaxIntakeRequestBytes)
	}
	return payload, nil
}

// ValidateIntakeRequest reports whether a request is valid and already
// canonical.
func ValidateIntakeRequest(payload IntakeRequestV1) error {
	canonical, err := CanonicalIntakeRequestV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("intake request is not canonically ordered")
	}
	return nil
}

// ValidateIntakeRequestSigner enforces the rules that only the outer event can
// settle. A payload canonicalizer never sees who signed it, so the one rule
// that matters most -- that a self-asserted requester is the signer -- has to
// be checked where the signature is.
func ValidateIntakeRequestSigner(payload IntakeRequestV1, signer string) error {
	if !lowerHexID(signer) {
		return fmt.Errorf("intake submitter must be a lowercase public key")
	}
	if payload.Source.SelfAsserted() {
		if payload.Requester.Type != IntakeRequesterPrincipal {
			return fmt.Errorf("a %s request must name a principal requester", payload.Source)
		}
		if payload.Requester.PubKey != signer {
			return fmt.Errorf("a %s request must be signed by its requester", payload.Source)
		}
	}
	if payload.SupersedesIntake != "" {
		// Only a full coordinate settles self-reference. Comparing d values
		// would refuse a submitter the right to supersede somebody else's
		// request that happened to derive the same content digest.
		self, err := IntakeRequestCoordinate(signer, payload.Repository, payload.IntakeID)
		if err != nil {
			return err
		}
		if payload.SupersedesIntake == self {
			return fmt.Errorf("supersedes_intake must not name this request")
		}
	}
	return nil
}

// BuildIntakeRequestEntity constructs the kind-30910 intake entity. Its generic
// scope is the anchor repository and its generic id is the intake id, so `d` is
// intake:<encoded-repository>:<intake-id>.
func BuildIntakeRequestEntity(payload IntakeRequestV1) (CollaborationEntity, error) {
	canonical, err := CanonicalIntakeRequestV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	return buildTeamPolicyEntity(EntityIntake, canonical.Repository, canonical.IntakeID, canonical)
}

// DecodeIntakeRequest strictly decodes an intake entity and proves that its
// generic identity agrees with its typed payload.
func DecodeIntakeRequest(entity CollaborationEntity) (IntakeRequestV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return IntakeRequestV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityIntake {
		return IntakeRequestV1{}, fmt.Errorf("entity is not an intake request")
	}
	var payload IntakeRequestV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return IntakeRequestV1{}, fmt.Errorf("decode intake request: %w", err)
	}
	if err := ValidateIntakeRequest(payload); err != nil {
		return IntakeRequestV1{}, err
	}
	if entity.Scope != payload.Repository || entity.ID != payload.IntakeID {
		return IntakeRequestV1{}, fmt.Errorf("intake request entity identity does not match data")
	}
	return payload, nil
}

// IntakeRequestDigest is the stable identity of one canonical request payload.
func IntakeRequestDigest(payload IntakeRequestV1) (string, error) {
	canonical, err := CanonicalIntakeRequestV1(payload)
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		return "", fmt.Errorf("encode intake request: %w", err)
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:]), nil
}

// ValidateIntakeNonceTags bounds the shape of any NIP-13 commitment an event
// carries. Presence is never required here: whether work is required is an
// owner-signed policy question, and a submission that does not satisfy it is
// quarantined rather than made structurally invalid.
func ValidateIntakeNonceTags(event *gonostr.Event) error {
	if event == nil {
		return fmt.Errorf("event is nil")
	}
	count := 0
	for _, tag := range event.Tags {
		if len(tag) == 0 || tag[0] != TagNonce {
			continue
		}
		count++
		if count > 1 {
			return fmt.Errorf("a nonce tag must occur at most once")
		}
		if len(tag) != 3 {
			// NIP-13 requires the committed target difficulty alongside the
			// nonce. Without it a miner can grind to whatever difficulty it
			// happened to reach and present the luckiest result as intent.
			return fmt.Errorf("a nonce tag must carry a nonce and a committed target difficulty")
		}
		if !decimalDigits(tag[1]) {
			return fmt.Errorf("a nonce tag nonce must be decimal digits")
		}
		if _, ok := parseDifficultyBits(tag[2]); !ok {
			return fmt.Errorf("a nonce tag target difficulty must be 0..%d", MaxIntakeDifficultyBits)
		}
	}
	return nil
}

func canonicalIntakeRequester(source IntakeSourceV1, input IntakeRequesterV1) (IntakeRequesterV1, error) {
	requester := input
	if !requester.Type.Valid() {
		return IntakeRequesterV1{}, fmt.Errorf("requester.type must be principal or opaque")
	}
	switch requester.Type {
	case IntakeRequesterPrincipal:
		if requester.Ref != "" {
			return IntakeRequesterV1{}, fmt.Errorf("a principal requester must not carry a ref")
		}
		if !lowerHexID(requester.PubKey) {
			return IntakeRequesterV1{}, fmt.Errorf("requester.pubkey must be a lowercase public key")
		}
	case IntakeRequesterOpaque:
		if requester.PubKey != "" {
			return IntakeRequesterV1{}, fmt.Errorf("an opaque requester must not carry a pubkey")
		}
		if !OpaqueReference(requester.Ref, MaxIntakeRequesterRefBytes) {
			return IntakeRequesterV1{}, fmt.Errorf("requester.ref must be an opaque lowercase reference no longer than %d bytes", MaxIntakeRequesterRefBytes)
		}
	}
	if source.SelfAsserted() && requester.Type != IntakeRequesterPrincipal {
		return IntakeRequesterV1{}, fmt.Errorf("a %s request must name a principal requester", source)
	}
	if !source.SelfAsserted() && requester.Type != IntakeRequesterOpaque {
		// A relayed request names an opaque reference precisely so nobody
		// mistakes an unattested identity for a verified one: an adapter can
		// assert any public key it likes, and there is no signature behind it.
		return IntakeRequesterV1{}, fmt.Errorf("a %s request must name an opaque requester, because no signature attests a relayed identity", source)
	}
	return requester, nil
}

func canonicalIntakeForm(repository string, input IntakeFormV1) (IntakeFormV1, error) {
	form := input
	switch {
	case form.TemplateRef == "":
		if form.TemplateEventID != "" {
			return IntakeFormV1{}, fmt.Errorf("form.template_event_id requires a template_ref")
		}
	default:
		scope, id, err := parseEntityCoordinate(form.TemplateRef, EntityTemplate)
		if err != nil {
			return IntakeFormV1{}, fmt.Errorf("form.template_ref: %w", err)
		}
		if err := validateRepositoryCoordinate(scope); err != nil {
			return IntakeFormV1{}, fmt.Errorf("form.template_ref scope: %w", err)
		}
		if scope != repository {
			return IntakeFormV1{}, fmt.Errorf("form.template_ref is not anchored in repository %s", repository)
		}
		if !teamPolicyIdentifier(id) {
			return IntakeFormV1{}, fmt.Errorf("form.template_ref id must be a canonical lowercase identifier")
		}
		if !lowerHexID(form.TemplateEventID) {
			return IntakeFormV1{}, fmt.Errorf("a template_ref must pin the exact template_event_id it was filled against")
		}
	}

	if len(form.Fields) == 0 {
		form.Fields = nil
		return form, nil
	}
	if len(form.Fields) > MaxIntakeFormFields {
		return IntakeFormV1{}, fmt.Errorf("form carries more than %d fields", MaxIntakeFormFields)
	}
	fields := append([]IntakeFormFieldV1(nil), form.Fields...)
	sort.Slice(fields, func(i, j int) bool { return fields[i].Key < fields[j].Key })
	total := 0
	for index, field := range fields {
		if !intakeFormKey(field.Key) {
			return IntakeFormV1{}, fmt.Errorf("form field key %q is not a canonical lowercase key no longer than %d bytes", field.Key, MaxIntakeFormKeyBytes)
		}
		if index > 0 && fields[index-1].Key == field.Key {
			return IntakeFormV1{}, fmt.Errorf("form field key %q is repeated", field.Key)
		}
		if field.Value == "" || !intakeText(field.Value, MaxIntakeFormValueBytes) {
			return IntakeFormV1{}, fmt.Errorf("form field %q must carry canonical non-empty UTF-8 no longer than %d bytes", field.Key, MaxIntakeFormValueBytes)
		}
		total += len(field.Value)
	}
	if total > MaxIntakeFormTotalValueBytes {
		return IntakeFormV1{}, fmt.Errorf("form field values total more than %d bytes", MaxIntakeFormTotalValueBytes)
	}
	form.Fields = fields
	return form, nil
}

// intakeText bounds a canonical human-readable value: trimmed, valid UTF-8, and
// free of NUL.
func intakeText(value string, maxBytes int) bool {
	if value == "" || len(value) > maxBytes {
		return false
	}
	if value != strings.TrimSpace(value) || !utf8.ValidString(value) {
		return false
	}
	return !strings.ContainsRune(value, '\x00')
}

// isSentinelTitle mirrors taskmodel.IsSentinelTitle for the intake validation
// layer, which cannot import taskmodel without creating a cycle. When a new
// sentinel is added to taskmodel it must be duplicated here.
func isSentinelTitle(s string) bool {
	return strings.TrimSpace(s) == "[purged]"
}

// intakeFormKey bounds a form key. Keys are machine-readable, because a
// template definition and a projection both index them.
func intakeFormKey(value string) bool {
	if value == "" || len(value) > MaxIntakeFormKeyBytes {
		return false
	}
	for index := 0; index < len(value); index++ {
		c := value[index]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '-' || c == '_' || c == '.':
			if index == 0 || index == len(value)-1 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func decimalDigits(value string) bool {
	if value == "" || len(value) > 32 {
		return false
	}
	for index := 0; index < len(value); index++ {
		if value[index] < '0' || value[index] > '9' {
			return false
		}
	}
	return true
}
