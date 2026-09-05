package protocol

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
)

var updateWebCustomerVectors = flag.Bool("update-web-customer-vectors", false, "update browser customer entity vectors")

const webCustomerVectorPath = "testdata/web/v1/customer-entities.json"

type webEntityVector struct {
	Name      string        `json:"name"`
	About     string        `json:"about"`
	Event     gonostr.Event `json:"event"`
	Accepted  bool          `json:"accepted"`
	Type      string        `json:"type,omitempty"`
	Canonical string        `json:"canonical,omitempty"`
	Error     string        `json:"error,omitempty"`
}

type webRuleVocabularyRow struct {
	Rule              string   `json:"rule"`
	EvaluatorRevision string   `json:"evaluator_revision"`
	SubjectType       string   `json:"subject_type"`
	SourceTypes       []string `json:"source_types"`
}

type webCustomerCorpus struct {
	Schema  string                 `json:"schema"`
	Vectors []webEntityVector      `json:"vectors"`
	Rules   []webRuleVocabularyRow `json:"customer_sla_rules"`
}

// mutateEntityData rewrites the entity content's data object in place, keeping
// the tags (and therefore type, scope, and id agreement) untouched, so the
// refusal exercised is the typed data validator rather than the envelope.
func mutateEntityData(t *testing.T, event *gonostr.Event, mutate func(map[string]any)) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(event.Content), &body); err != nil {
		t.Fatal(err)
	}
	data, ok := body["data"].(map[string]any)
	if !ok {
		t.Fatal("entity content has no data object")
	}
	mutate(data)
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	event.Content = string(encoded)
}

func webCustomerVectors(t *testing.T) []webEntityVector {
	t.Helper()
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	policyD, err := EntityDValue(EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := "30910:" + owner + ":" + policyD
	policyEvent := strings.Repeat("b", 64)
	at := time.Unix(1_700_000_000, 0).UTC()
	organization, err := EntityCoordinate(EntityOrganization, owner, repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	team, err := EntityCoordinate(EntityTeam, owner, organization, "platform")
	if err != nil {
		t.Fatal(err)
	}
	intakeD, err := EntityDValue(EntityIntake, repository, strings.Repeat("1", 64))
	if err != nil {
		t.Fatal(err)
	}
	intake := "30910:" + owner + ":" + intakeD
	customerCoordinate, err := CustomerCoordinate(owner, repository, "acme")
	if err != nil {
		t.Fatal(err)
	}

	customer := CustomerV1{
		Schema: SchemaCustomerV1, ID: "acme", CustomerCoordinate: customerCoordinate,
		Repository: repository, Policy: policy, PolicyEventID: policyEvent,
		Action: CustomerActionCreate, Name: "Acme", Tier: "strategic",
	}
	linked := customer
	linked.Action = CustomerActionLinkRequest
	linked.PreviousEventID = strings.Repeat("c", 64)
	linked.RequestLinks = []CustomerRequestLinkV1{{Kind: CustomerRequestIntake, Ref: intake}}
	origins := ConversationOriginsV1{
		Schema: SchemaConversationOriginsV1, Repository: repository, Policy: policy, PolicyEventID: policyEvent,
		Origins: []string{"https://mail.example.com", "https://support.slack.com"},
	}
	sla := SLAPolicyV1{
		Schema: SchemaSLAPolicyV1, Repository: repository, Policy: policy, PolicyEventID: policyEvent,
		Tiers: []SLATierTargetV1{
			{Tier: "standard", ResponseSeconds: 3600, ResolutionSeconds: 86400},
			{Tier: "strategic", ResponseSeconds: 600, ResolutionSeconds: 7200},
		},
	}
	routing := RoutingRulesV1{
		Schema: SchemaRoutingRuleV1, Repository: repository, Policy: policy, PolicyEventID: policyEvent,
		Rules: []RoutingRuleV1{
			{ID: "strategic-platform", Match: RoutingMatchV1{Tier: "strategic"},
				Route: RoutingRouteV1{Queue: "platform", Reason: IntakeReasonOwnedElsewhere, OwnerType: RoutingOwnerTeam, Team: team}},
			{ID: "acme-direct", Disabled: true, Match: RoutingMatchV1{Customer: "acme", Source: IntakeSourceSelfService},
				Route: RoutingRouteV1{Queue: "acme-desk", Reason: IntakeReasonCapacity, OwnerType: RoutingOwnerPrincipal, Principal: strings.Repeat("d", 64)}},
			{ID: "catch-all", Route: RoutingRouteV1{Queue: "triage", Reason: IntakeReasonOwnedElsewhere, OwnerType: RoutingOwnerPrincipal, Principal: strings.Repeat("e", 64)}},
		},
	}

	build := func(kind string, payload any) gonostr.Event {
		t.Helper()
		var event *gonostr.Event
		var err error
		switch kind {
		case "customer":
			event, err = buildCustomerVectorEvent(payload.(CustomerV1), at)
		case "conversation-origins":
			entity, buildErr := BuildConversationOriginsEntity(payload.(ConversationOriginsV1))
			if buildErr != nil {
				t.Fatal(buildErr)
			}
			event, err = buildEntityVectorEvent(entity, owner, at)
		case "sla-policy":
			entity, buildErr := BuildSLAPolicyEntity(payload.(SLAPolicyV1))
			if buildErr != nil {
				t.Fatal(buildErr)
			}
			event, err = buildEntityVectorEvent(entity, owner, at)
		case "routing-rules":
			entity, buildErr := BuildRoutingRulesEntity(payload.(RoutingRulesV1))
			if buildErr != nil {
				t.Fatal(buildErr)
			}
			event, err = buildEntityVectorEvent(entity, owner, at)
		}
		if err != nil {
			t.Fatal(err)
		}
		return *event
	}

	customerEvent := build("customer", customer)
	linkedEvent := build("customer", linked)
	originsEvent := build("conversation-origins", origins)
	slaEvent := build("sla-policy", sla)
	routingEvent := build("routing-rules", routing)

	badTier := customerEvent
	mutateEntityData(t, &badTier, func(data map[string]any) { data["tier"] = "Not Canonical" })
	badOrigin := originsEvent
	mutateEntityData(t, &badOrigin, func(data map[string]any) { data["origins"] = []any{"http://mail.example.com"} })
	foreignSigner := originsEvent
	var stranger gonostr.SecretKey
	stranger[31] = 9
	foreignSigner.PubKey = stranger.Public()
	badTarget := slaEvent
	mutateEntityData(t, &badTarget, func(data map[string]any) {
		tiers := data["tiers"].([]any)
		tiers[0].(map[string]any)["resolution_seconds"] = float64(1)
	})
	duplicateRule := routingEvent
	mutateEntityData(t, &duplicateRule, func(data map[string]any) {
		rules := data["rules"].([]any)
		rules[2].(map[string]any)["id"] = rules[0].(map[string]any)["id"]
	})
	twoOwners := routingEvent
	mutateEntityData(t, &twoOwners, func(data map[string]any) {
		rules := data["rules"].([]any)
		rules[0].(map[string]any)["route"].(map[string]any)["principal"] = strings.Repeat("d", 64)
	})

	return []webEntityVector{
		{Name: "customer-create", About: "a canonical customer directory root revision", Event: customerEvent},
		{Name: "customer-link-request", About: "a link revision owning an intake request link", Event: linkedEvent},
		{Name: "conversation-origins", About: "the owner-signed canonical HTTPS origin allowlist", Event: originsEvent},
		{Name: "sla-policy", About: "the per-tier calendar-seconds SLA table", Event: slaEvent},
		{Name: "routing-rules", About: "an ordered routing table with team and principal owners and a disabled rule", Event: routingEvent},
		{Name: "customer-tier-refused", About: "a tier that is not a canonical identifier", Event: badTier},
		{Name: "origins-http-refused", About: "a non-HTTPS origin entry", Event: badOrigin},
		{Name: "origins-signer-refused", About: "origins signed by a key that is not the repository owner", Event: foreignSigner},
		{Name: "sla-target-refused", About: "a resolution window shorter than its response window", Event: badTarget},
		{Name: "routing-duplicate-id-refused", About: "two rules sharing one id", Event: duplicateRule},
		{Name: "routing-two-owners-refused", About: "a team route that also names a principal", Event: twoOwners},
	}
}

func buildCustomerVectorEvent(payload CustomerV1, at time.Time) (*gonostr.Event, error) {
	entity, err := BuildCustomerEntity(payload)
	if err != nil {
		return nil, err
	}
	return buildEntityVectorEvent(entity, "", at)
}

// buildEntityVectorEvent mirrors the internal/nostr entity event construction
// (which cannot be imported here without a cycle); the shape is proven right
// because every accepted vector passes ValidateCollaborationEntityEvent.
func buildEntityVectorEvent(entity CollaborationEntity, author string, at time.Time) (*gonostr.Event, error) {
	content, err := json.Marshal(entity)
	if err != nil {
		return nil, err
	}
	d, err := EntityDValue(entity.Type, entity.Scope, entity.ID)
	if err != nil {
		return nil, err
	}
	event := &gonostr.Event{
		Kind:      gonostr.Kind(KindCollaborationEntity),
		CreatedAt: gonostr.Timestamp(at.UTC().Unix()),
		Tags: gonostr.Tags{
			{TagSchema, entity.Schema},
			{TagD, d},
			{TagTopic, entity.Type.Topic()},
			{TagAddress, entity.Scope},
		},
		Content: string(content),
	}
	if author != "" {
		key, err := gonostr.PubKeyFromHex(author)
		if err != nil {
			return nil, err
		}
		event.PubKey = key
	}
	return event, nil
}

func canonicalEntityData(entity *CollaborationEntity) (string, error) {
	switch entity.Type {
	case EntityCustomer:
		payload, err := DecodeCustomer(*entity)
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(payload)
		return string(encoded), err
	case EntityConversationOrigins:
		payload, err := DecodeConversationOrigins(*entity)
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(payload)
		return string(encoded), err
	case EntitySLAPolicy:
		payload, err := DecodeSLAPolicy(*entity)
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(payload)
		return string(encoded), err
	case EntityRoutingRules:
		payload, err := DecodeRoutingRules(*entity)
		if err != nil {
			return "", err
		}
		encoded, err := json.Marshal(payload)
		return string(encoded), err
	}
	return "", nil
}

func customerSLARuleVocabulary() []webRuleVocabularyRow {
	rules := []NotificationRuleV1{
		NotificationRuleCustomerSLAResponseBreach, NotificationRuleCustomerSLAResolutionBreach,
		NotificationRuleCustomerSLAResponseApproaching, NotificationRuleCustomerSLAResolutionApproaching,
	}
	out := make([]webRuleVocabularyRow, 0, len(rules))
	for _, rule := range rules {
		revision, _ := NotificationRuleEvaluatorRevision(rule)
		subject, _ := NotificationRuleSubjectType(rule)
		sources := NotificationRuleSourceTypes(rule)
		row := webRuleVocabularyRow{Rule: string(rule), EvaluatorRevision: revision, SubjectType: string(subject)}
		for _, source := range sources {
			row.SourceTypes = append(row.SourceTypes, string(source))
		}
		out = append(out, row)
	}
	return out
}

func TestWebCustomerEntityGoldenVectors(t *testing.T) {
	corpus := webCustomerCorpus{Schema: "manifest.web-customer-entities.v1", Vectors: webCustomerVectors(t), Rules: customerSLARuleVocabulary()}
	for index := range corpus.Vectors {
		vector := &corpus.Vectors[index]
		entity, err := ValidateCollaborationEntityEvent(&vector.Event)
		vector.Accepted = err == nil
		if err != nil {
			vector.Error = err.Error()
			continue
		}
		vector.Type = string(entity.Type)
		canonical, err := canonicalEntityData(entity)
		if err != nil {
			t.Fatalf("%s decoded but did not re-encode: %v", vector.Name, err)
		}
		vector.Canonical = canonical
	}
	want, err := json.MarshalIndent(corpus, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *updateWebCustomerVectors {
		if err := os.MkdirAll(filepath.Dir(webCustomerVectorPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(webCustomerVectorPath, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(webCustomerVectorPath)
	if err != nil {
		t.Fatalf("read web customer vectors: %v; run with -update-web-customer-vectors", err)
	}
	if string(got) != string(want) {
		t.Fatalf("web customer entity corpus drifted:\n%s", want)
	}
	accepted := 0
	for _, vector := range corpus.Vectors {
		if vector.Accepted {
			accepted++
		}
	}
	if accepted != 5 {
		t.Fatalf("expected 5 accepted vectors, got %d", accepted)
	}
}
