package protocol

import (
	"strings"
	"testing"
)

func TestSLAPolicyAcceptedAndRefusedVectors(t *testing.T) {
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	policyD, _ := EntityDValue(EntityPolicy, repository, "current")
	payload := SLAPolicyV1{
		Schema: SchemaSLAPolicyV1, Repository: repository,
		Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("b", 64),
		Tiers: []SLATierTargetV1{
			{Tier: "standard", ResponseSeconds: 3600, ResolutionSeconds: 86400},
			{Tier: "strategic", ResponseSeconds: 600, ResolutionSeconds: 7200},
		},
	}
	entity, err := BuildSLAPolicyEntity(payload)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeSLAPolicy(entity)
	if err != nil || len(decoded.Tiers) != 2 {
		t.Fatalf("decode = %+v err=%v", decoded, err)
	}
	if target, ok := SLAPolicyTierTarget(decoded, "strategic"); !ok || target.ResponseSeconds != 600 {
		t.Fatalf("tier lookup = %+v ok=%v", target, ok)
	}
	if _, ok := SLAPolicyTierTarget(decoded, "absent"); ok {
		t.Fatal("absent tier produced a target")
	}
	refused := []func(p SLAPolicyV1) SLAPolicyV1{
		func(p SLAPolicyV1) SLAPolicyV1 { p.Tiers[0].Tier = "Standard"; return p },
		func(p SLAPolicyV1) SLAPolicyV1 { p.Tiers[0].ResponseSeconds = 0; return p },
		func(p SLAPolicyV1) SLAPolicyV1 {
			p.Tiers[0].ResolutionSeconds = p.Tiers[0].ResponseSeconds - 1
			return p
		},
		func(p SLAPolicyV1) SLAPolicyV1 { p.Tiers[0].ResponseSeconds = MaxSLATargetSeconds + 1; return p },
		func(p SLAPolicyV1) SLAPolicyV1 { p.Tiers = append(p.Tiers, p.Tiers[0]); return p },
		func(p SLAPolicyV1) SLAPolicyV1 { p.Schema = "manifest.sla-policy.v2"; return p },
	}
	for index, mutate := range refused {
		candidate := mutate(SLAPolicyV1{
			Schema: payload.Schema, Repository: payload.Repository, Policy: payload.Policy,
			PolicyEventID: payload.PolicyEventID, Tiers: append([]SLATierTargetV1(nil), payload.Tiers...),
		})
		if _, err := CanonicalSLAPolicyV1(candidate); err == nil {
			t.Fatalf("vector %d was accepted: %+v", index, candidate)
		}
	}
}

func TestCustomerSLATimerSourceV2IdentityAndFrozenV1(t *testing.T) {
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	intakeD, _ := EntityDValue(EntityIntake, repository, strings.Repeat("d", 64))
	intake := "30910:" + owner + ":" + intakeD
	customer, _ := CustomerCoordinate(owner, repository, "acme")
	v2 := NotificationTimerSourceV1{
		Schema: SchemaNotificationTimerSourceV2, Repository: repository, Intake: intake,
		IntakeEventID: strings.Repeat("c", 64), IntakeCreatedAt: 100,
		SLAPolicyEventID: strings.Repeat("e", 64), Customer: customer,
		CustomerEventID: strings.Repeat("f", 64), Tier: "strategic",
		Deadline: NotificationTimerResponse, Threshold: NotificationTimerThresholdBreach, DeadlineAt: 1100,
	}
	canonical, err := CanonicalNotificationTimerSourceV1(v2)
	if err != nil || canonical.TimerID == "" {
		t.Fatalf("v2 canonical = %+v err=%v", canonical, err)
	}
	// Tier, threshold, policy revision, and customer revision are all identity:
	// changing any one changes the timer ID, which is what lets reconciliation
	// cancel a superseded clock by key.
	for index, mutate := range []func(s NotificationTimerSourceV1) NotificationTimerSourceV1{
		func(s NotificationTimerSourceV1) NotificationTimerSourceV1 { s.Tier = "standard"; return s },
		func(s NotificationTimerSourceV1) NotificationTimerSourceV1 {
			s.Threshold = NotificationTimerThresholdApproaching
			s.DeadlineAt = 900
			return s
		},
		func(s NotificationTimerSourceV1) NotificationTimerSourceV1 {
			s.SLAPolicyEventID = strings.Repeat("9", 64)
			return s
		},
		func(s NotificationTimerSourceV1) NotificationTimerSourceV1 {
			s.CustomerEventID = strings.Repeat("8", 64)
			return s
		},
	} {
		variant := mutate(v2)
		variant.TimerID = ""
		other, err := CanonicalNotificationTimerSourceV1(variant)
		if err != nil {
			t.Fatalf("variant %d: %v", index, err)
		}
		if other.TimerID == canonical.TimerID {
			t.Fatalf("variant %d did not change the timer identity", index)
		}
	}
	// A v2 source must not carry v1 configuration evidence and vice versa.
	invalid := v2
	invalid.TimerID = ""
	invalid.ConfigurationEventID = strings.Repeat("d", 64)
	if _, err := CanonicalNotificationTimerSourceV1(invalid); err == nil {
		t.Fatal("v2 source accepted intake configuration evidence")
	}
	v1 := NotificationTimerSourceV1{
		Schema: SchemaNotificationTimerSourceV1, Repository: repository, Intake: intake,
		IntakeEventID: strings.Repeat("c", 64), IntakeCreatedAt: 100,
		ConfigurationEventID: strings.Repeat("d", 64), PolicyID: "standard",
		Deadline: NotificationTimerResponse, DeadlineAt: 1100,
	}
	if _, err := CanonicalNotificationTimerSourceV1(v1); err != nil {
		t.Fatalf("v1 canonical: %v", err)
	}
	frozen := v1
	frozen.Tier = "strategic"
	if _, err := CanonicalNotificationTimerSourceV1(frozen); err == nil {
		t.Fatal("v1 source accepted customer-tier evidence")
	}
}

func TestCustomerSLATimerDeadlinesAndRuleMapping(t *testing.T) {
	if at, err := CustomerSLATimerDeadlineAt(100, 1000, NotificationTimerThresholdBreach); err != nil || at != 1100 {
		t.Fatalf("breach deadline = %d err=%v", at, err)
	}
	if at, err := CustomerSLATimerDeadlineAt(100, 1000, NotificationTimerThresholdApproaching); err != nil || at != 900 {
		t.Fatalf("approaching deadline = %d err=%v", at, err)
	}
	// A one-second window still leaves the approaching mark strictly after the
	// intake instant.
	if at, err := CustomerSLATimerDeadlineAt(100, 1, NotificationTimerThresholdApproaching); err != nil || at != 101 {
		t.Fatalf("minimum approaching deadline = %d err=%v", at, err)
	}
	expectations := map[[2]string]NotificationRuleV1{
		{"response", "breach"}:        NotificationRuleCustomerSLAResponseBreach,
		{"resolution", "breach"}:      NotificationRuleCustomerSLAResolutionBreach,
		{"response", "approaching"}:   NotificationRuleCustomerSLAResponseApproaching,
		{"resolution", "approaching"}: NotificationRuleCustomerSLAResolutionApproaching,
	}
	for input, want := range expectations {
		rule, ok := CustomerSLATimerRule(NotificationTimerDeadlineV1(input[0]), NotificationTimerThresholdV1(input[1]))
		if !ok || rule != want {
			t.Fatalf("rule for %v = %s ok=%v", input, rule, ok)
		}
		if revision, ok := NotificationRuleEvaluatorRevision(rule); !ok || revision != NotificationEvaluatorRevisionV3 {
			t.Fatalf("rule %s evaluator = %s ok=%v", rule, revision, ok)
		}
	}
}

func TestCustomerSLAPinsGating(t *testing.T) {
	owner := strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	intakeD, _ := EntityDValue(EntityIntake, repository, strings.Repeat("d", 64))
	intake := "30910:" + owner + ":" + intakeD
	pins := NotificationRulePinsV1{
		EvaluatorRevision: NotificationEvaluatorRevisionV3,
		Rule:              NotificationRuleCustomerSLAResponseBreach,
		SubjectType:       NotificationSubjectIntake, Subject: intake,
		ActorRoot: owner, PolicyEventID: strings.Repeat("b", 64), PreferenceDigest: strings.Repeat("c", 64),
		SLAPolicyEventID: strings.Repeat("e", 64), CustomerEventID: strings.Repeat("f", 64),
		Tier: "strategic", Threshold: NotificationTimerThresholdBreach,
	}
	base, err := NotificationRuleRevisionV1(pins)
	if err != nil {
		t.Fatal(err)
	}
	// The rule revision digests policy revision, tier, and threshold: any of
	// them changing produces a different revision and therefore a different
	// frozen four-field idempotency key.
	for index, mutate := range []func(p NotificationRulePinsV1) NotificationRulePinsV1{
		func(p NotificationRulePinsV1) NotificationRulePinsV1 {
			p.SLAPolicyEventID = strings.Repeat("9", 64)
			return p
		},
		func(p NotificationRulePinsV1) NotificationRulePinsV1 { p.Tier = "standard"; return p },
		func(p NotificationRulePinsV1) NotificationRulePinsV1 {
			p.Rule = NotificationRuleCustomerSLAResponseApproaching
			p.Threshold = NotificationTimerThresholdApproaching
			return p
		},
	} {
		revision, err := NotificationRuleRevisionV1(mutate(pins))
		if err != nil {
			t.Fatalf("variant %d: %v", index, err)
		}
		if revision == base {
			t.Fatalf("variant %d did not change the rule revision", index)
		}
		baseKey, _ := NotificationIdempotencyKeyV1(owner, strings.Repeat("c", 64), base, NotificationChannelInbox)
		variantKey, _ := NotificationIdempotencyKeyV1(owner, strings.Repeat("c", 64), revision, NotificationChannelInbox)
		if baseKey == variantKey {
			t.Fatalf("variant %d did not change the idempotency key", index)
		}
	}
	missing := pins
	missing.Tier = ""
	if _, err := NotificationRuleRevisionV1(missing); err == nil {
		t.Fatal("V3 pins accepted without tier")
	}
	smuggled := NotificationRulePinsV1{
		EvaluatorRevision: NotificationEvaluatorRevisionV1,
		Rule:              NotificationRuleTaskAssigned,
		SubjectType:       NotificationSubjectTask, Subject: "task-1",
		ActorRoot: owner, PolicyEventID: strings.Repeat("b", 64), PreferenceDigest: strings.Repeat("c", 64),
		Tier: "strategic",
	}
	if _, err := NotificationRuleRevisionV1(smuggled); err == nil {
		t.Fatal("a V1 rule accepted customer sla evidence")
	}
}
