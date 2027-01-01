package protocol

import (
	"reflect"
	"sort"
	"strings"
	"testing"
)

func (f savedViewFixture) preferences() NotificationPreferencesV1 {
	return NotificationPreferencesV1{
		Schema:        SchemaNotificationPreferencesV1,
		Repository:    f.repository,
		Owner:         f.owner,
		Action:        NotificationPreferenceActionSet,
		Policy:        f.policy,
		PolicyEventID: f.policyEvent,
		Enabled:       true,
		Routes: []NotificationRouteV1{{
			Channel:  NotificationChannelInbox,
			Enabled:  true,
			Schedule: NotificationScheduleV1{Mode: NotificationScheduleImmediate},
		}},
	}
}

// Preferences are owner-keyed and repository-anchored, and the principal is
// carried exactly once -- by the coordinate's author. A `d` value that repeated
// the owner would give one document two addresses.
func TestNotificationPreferencesIdentityIsNonredundant(t *testing.T) {
	f := newSavedViewFixture(t)
	payload := f.preferences()
	if err := ValidateNotificationPreferences(payload); err != nil {
		t.Fatalf("valid preferences were rejected: %v", err)
	}

	d, err := NotificationPreferencesDValue(f.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d, "notification-prefs:") || !strings.HasSuffix(d, ":current") {
		t.Fatalf("d value = %q", d)
	}
	parsed, err := ParseDValue(d)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Scope != f.repository || parsed.ID != NotificationPreferencesEntityID {
		// The owner is carried once, by the coordinate's author. An id that
		// repeated it -- as a literal reading of notify-pref:<principal> would
		// -- would give one document two addresses.
		t.Fatalf("d value decomposes to scope %q id %q", parsed.Scope, parsed.ID)
	}
	if strings.Contains(d, "notify-pref:") {
		t.Fatalf("d value %q uses the singular alias", d)
	}

	coordinate, err := NotificationPreferencesCoordinate(f.owner, f.repository)
	if err != nil {
		t.Fatal(err)
	}
	owner, repository, err := ParseNotificationPreferencesCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	if owner != f.owner || repository != f.repository {
		t.Fatalf("round trip = %s / %s", owner, repository)
	}

	entity, err := BuildNotificationPreferencesEntity(payload)
	if err != nil {
		t.Fatal(err)
	}
	if entity.Scope != f.repository || entity.ID != NotificationPreferencesEntityID {
		t.Fatalf("entity identity = %s / %s", entity.Scope, entity.ID)
	}
	decoded, err := DecodeNotificationPreferences(entity)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, payload) {
		t.Fatal("decoding preferences did not return what was built")
	}
}

func TestNotificationPreferencesV1KeepFrozenExplicitRuleVocabulary(t *testing.T) {
	f := newSavedViewFixture(t)
	payload := f.preferences()
	payload.Routes[0].Rules = []NotificationRuleV1{NotificationRuleIntakeSLAResponseBreach}
	if err := ValidateNotificationPreferences(payload); err == nil {
		t.Fatal("preferences v1 explicitly selected a v2 rule")
	}
	payload.Routes[0].Rules = nil
	if !payload.Routes[0].AppliesTo(NotificationRuleIntakeSLAResponseBreach) {
		t.Fatal("an empty v1 rule filter did not preserve its all-future-rules meaning")
	}
}

// The virtual default is a real document, so "derived under the default" is a
// digest a rule revision can commit to rather than an absent field.
func TestDefaultPreferencesAreEnabledInboxImmediate(t *testing.T) {
	f := newSavedViewFixture(t)
	defaults, err := DefaultNotificationPreferencesV1(f.repository, f.owner, f.policy, f.policyEvent)
	if err != nil {
		t.Fatal(err)
	}
	if !defaults.Enabled || len(defaults.Routes) != 1 {
		t.Fatalf("defaults = %+v", defaults)
	}
	route := defaults.Routes[0]
	if route.Channel != NotificationChannelInbox || !route.Enabled ||
		route.Schedule.Mode != NotificationScheduleImmediate {
		t.Fatalf("default route = %+v", route)
	}
	if len(defaults.Mutes) != 0 || len(defaults.TaskSubscriptions) != 0 || len(defaults.ProjectFollows) != 0 {
		t.Fatal("the default subscribes to nothing and mutes nothing")
	}

	digest, err := NotificationPreferencesDigest(defaults)
	if err != nil {
		t.Fatal(err)
	}
	if len(digest) != 64 {
		t.Fatalf("default digest = %q", digest)
	}
	// A different owner is a different document: the digest cannot be a
	// constant somebody could reuse across principals.
	other, err := DefaultNotificationPreferencesV1(f.repository, f.other, f.policy, f.policyEvent)
	if err != nil {
		t.Fatal(err)
	}
	otherDigest, err := NotificationPreferencesDigest(other)
	if err != nil {
		t.Fatal(err)
	}
	if otherDigest == digest {
		t.Fatal("two principals share one default preference digest")
	}
}

// Collections are canonicalized, so two clients that mean the same thing
// produce the same bytes and the same digest.
func TestNotificationPreferencesCanonicalizeTheirCollections(t *testing.T) {
	f := newSavedViewFixture(t)
	payload := f.preferences()
	payload.TaskSubscriptions = []string{"task-9", "task-1"}
	payload.ProjectFollows = []string{f.cycleProject(t), f.project}
	payload.Mutes = []NotificationMuteV1{
		{SubjectType: NotificationMuteTask, Subject: "task-9",
			Rules: []NotificationRuleV1{NotificationRuleTaskCommentCreated, NotificationRuleTaskAssigned}},
		{SubjectType: NotificationMuteAll},
	}
	payload.Routes = []NotificationRouteV1{
		{Channel: NotificationChannelWebhook, TargetRef: "ops/secondary", Enabled: true,
			Schedule: NotificationScheduleV1{Mode: NotificationScheduleImmediate}},
		{Channel: NotificationChannelInbox, Enabled: true,
			Schedule: NotificationScheduleV1{Mode: NotificationScheduleImmediate}},
		{Channel: NotificationChannelWebhook, TargetRef: "ops/primary", Enabled: true,
			Schedule: NotificationScheduleV1{Mode: NotificationScheduleImmediate}},
	}

	canonical, err := CanonicalNotificationPreferencesV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	if !sort.StringsAreSorted(canonical.TaskSubscriptions) || !sort.StringsAreSorted(canonical.ProjectFollows) {
		t.Fatal("collections are not sorted")
	}
	if canonical.Mutes[0].SubjectType != NotificationMuteAll {
		t.Fatalf("mutes are not sorted: %+v", canonical.Mutes)
	}
	if !sort.SliceIsSorted(canonical.Mutes[1].Rules, func(i, j int) bool {
		return canonical.Mutes[1].Rules[i] < canonical.Mutes[1].Rules[j]
	}) {
		t.Fatal("a mute's rule filter is not sorted")
	}
	if canonical.Routes[0].Channel != NotificationChannelInbox ||
		canonical.Routes[1].TargetRef != "ops/primary" || canonical.Routes[2].TargetRef != "ops/secondary" {
		t.Fatalf("routes are not sorted: %+v", canonical.Routes)
	}
	// The noncanonical original is rejected by the strict validator even though
	// it canonicalizes: signed bytes are checked as written, not as intended.
	if err := ValidateNotificationPreferences(payload); err == nil {
		t.Fatal("noncanonical preferences passed strict validation")
	}
}

// A signed preference is public to everyone who can read the entity, so a route
// target is an opaque reference and can never be a URL or a credential.
func TestNotificationRouteTargetsCannotCarrySecrets(t *testing.T) {
	f := newSavedViewFixture(t)
	for _, channel := range []NotificationChannelV1{NotificationChannelWebhook, NotificationChannelSlack} {
		t.Run(string(channel), func(t *testing.T) {
			for _, target := range []string{
				"https://hooks.example.com/t/abc",
				"user@example.com",
				"ops primary",
				"Ops/Primary",
				strings.Repeat("a", MaxNotificationTargetRefBytes+1),
				"",
			} {
				payload := f.preferences()
				payload.Routes = []NotificationRouteV1{{
					Channel: channel, TargetRef: target, Enabled: true,
					Schedule: NotificationScheduleV1{Mode: NotificationScheduleImmediate},
				}}
				if _, err := CanonicalNotificationPreferencesV1(payload); err == nil {
					t.Fatalf("route target %q was accepted", target)
				}
			}
		})
	}
}

// The schedule vocabulary is frozen now so a preference written today keeps its
// meaning when a digest scheduler lands. The batched modes are declarative and
// fully validated; only immediate executes.
func TestNotificationScheduleVocabularyIsFrozenAndValidated(t *testing.T) {
	f := newSavedViewFixture(t)
	minute := int32(540)
	late := int32(MaxNotificationScheduleMinute + 1)

	valid := map[string]NotificationScheduleV1{
		"immediate": {Mode: NotificationScheduleImmediate},
		"paused":    {Mode: NotificationSchedulePaused},
		"daily":     {Mode: NotificationScheduleDaily, TimeZone: "America/Vancouver", Minute: &minute},
		"weekly": {Mode: NotificationScheduleWeekly, TimeZone: "America/Vancouver",
			Minute: &minute, Weekday: NotificationMonday},
	}
	for name, schedule := range valid {
		payload := f.preferences()
		payload.Routes[0].Schedule = schedule
		if _, err := CanonicalNotificationPreferencesV1(payload); err != nil {
			t.Fatalf("%s schedule was rejected: %v", name, err)
		}
	}
	if NotificationScheduleDaily.Executable() || NotificationSchedulePaused.Executable() {
		t.Fatal("only the immediate schedule executes in this workstream")
	}

	invalid := map[string]NotificationScheduleV1{
		"unknown mode":            {Mode: "hourly"},
		"immediate with a zone":   {Mode: NotificationScheduleImmediate, TimeZone: "America/Vancouver"},
		"paused with a minute":    {Mode: NotificationSchedulePaused, Minute: &minute},
		"daily with no zone":      {Mode: NotificationScheduleDaily, Minute: &minute},
		"daily with local zone":   {Mode: NotificationScheduleDaily, TimeZone: "Local", Minute: &minute},
		"daily with no minute":    {Mode: NotificationScheduleDaily, TimeZone: "America/Vancouver"},
		"daily past midnight":     {Mode: NotificationScheduleDaily, TimeZone: "America/Vancouver", Minute: &late},
		"daily with a weekday":    {Mode: NotificationScheduleDaily, TimeZone: "America/Vancouver", Minute: &minute, Weekday: NotificationMonday},
		"weekly with no weekday":  {Mode: NotificationScheduleWeekly, TimeZone: "America/Vancouver", Minute: &minute},
		"weekly with a bad day":   {Mode: NotificationScheduleWeekly, TimeZone: "America/Vancouver", Minute: &minute, Weekday: "monday"},
		"unknown zone":            {Mode: NotificationScheduleDaily, TimeZone: "Mars/Olympus", Minute: &minute},
		"noncanonical zone alias": {Mode: NotificationScheduleDaily, TimeZone: "US/Pacific ", Minute: &minute},
	}
	for name, schedule := range invalid {
		payload := f.preferences()
		payload.Routes[0].Schedule = schedule
		if _, err := CanonicalNotificationPreferencesV1(payload); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
}

// Malformed preference documents are refused rather than repaired.
func TestNotificationPreferencesRejectMalformedDocuments(t *testing.T) {
	f := newSavedViewFixture(t)
	foreignProject, err := ProjectCoordinate(EntityProject, f.owner, f.otherRepo, "apollo")
	if err != nil {
		t.Fatal(err)
	}
	overflow := func(count int) []string {
		out := make([]string, 0, count)
		for index := 0; index < count; index++ {
			out = append(out, "task-"+strings.Repeat("0", 6)+string(rune('a'+index%26))+strings.Repeat("z", index/26))
		}
		return out
	}

	cases := map[string]func(*NotificationPreferencesV1){
		"unknown schema":  func(p *NotificationPreferencesV1) { p.Schema = "manifest.notification-preferences.v2" },
		"unknown action":  func(p *NotificationPreferencesV1) { p.Action = "merge" },
		"owner not a key": func(p *NotificationPreferencesV1) { p.Owner = "alice" },
		"policy for another repository": func(p *NotificationPreferencesV1) {
			p.Policy = "30910:" + f.owner + ":policy:x:current"
		},
		"enabled with no route": func(p *NotificationPreferencesV1) { p.Routes = nil },
		"unknown channel": func(p *NotificationPreferencesV1) {
			p.Routes[0].Channel = "sms"
		},
		"inbox route with a target": func(p *NotificationPreferencesV1) {
			p.Routes[0].TargetRef = "ops/primary"
		},
		"duplicate route": func(p *NotificationPreferencesV1) {
			p.Routes = append(p.Routes, p.Routes[0])
		},
		"too many routes": func(p *NotificationPreferencesV1) {
			for index := 0; index <= MaxNotificationRoutes; index++ {
				p.Routes = append(p.Routes, NotificationRouteV1{
					Channel: NotificationChannelWebhook, TargetRef: "ops/" + strings.Repeat("a", index+1),
					Enabled: true, Schedule: NotificationScheduleV1{Mode: NotificationScheduleImmediate},
				})
			}
		},
		"rule filter names an unknown rule": func(p *NotificationPreferencesV1) {
			p.Routes[0].Rules = []NotificationRuleV1{"task-mentioned"}
		},
		"rule filter repeats a rule": func(p *NotificationPreferencesV1) {
			p.Routes[0].Rules = []NotificationRuleV1{NotificationRuleTaskAssigned, NotificationRuleTaskAssigned}
		},
		"all mute names a subject": func(p *NotificationPreferencesV1) {
			p.Mutes = []NotificationMuteV1{{SubjectType: NotificationMuteAll, Subject: "task-1"}}
		},
		"task mute names no subject": func(p *NotificationPreferencesV1) {
			p.Mutes = []NotificationMuteV1{{SubjectType: NotificationMuteTask}}
		},
		"actor mute names a name": func(p *NotificationPreferencesV1) {
			p.Mutes = []NotificationMuteV1{{SubjectType: NotificationMuteActor, Subject: "alice"}}
		},
		"unknown mute subject type": func(p *NotificationPreferencesV1) {
			p.Mutes = []NotificationMuteV1{{SubjectType: "label", Subject: "urgent"}}
		},
		"duplicate mute": func(p *NotificationPreferencesV1) {
			p.Mutes = []NotificationMuteV1{{SubjectType: NotificationMuteAll}, {SubjectType: NotificationMuteAll}}
		},
		"follow in another repository": func(p *NotificationPreferencesV1) {
			p.ProjectFollows = []string{foreignProject}
		},
		"follow is not a project": func(p *NotificationPreferencesV1) {
			p.ProjectFollows = []string{f.repository}
		},
		"duplicate subscription": func(p *NotificationPreferencesV1) {
			p.TaskSubscriptions = []string{"task-1", "task-1"}
		},
		"empty subscription": func(p *NotificationPreferencesV1) {
			p.TaskSubscriptions = []string{""}
		},
		"too many subscriptions": func(p *NotificationPreferencesV1) {
			p.TaskSubscriptions = overflow(MaxNotificationTaskSubscriptions + 1)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			payload := f.preferences()
			mutate(&payload)
			if _, err := CanonicalNotificationPreferencesV1(payload); err == nil {
				t.Fatal("a malformed preference document was accepted")
			}
		})
	}
}

// A successor names what it replaces and never changes whose document it is.
func TestNotificationPreferencesSuccession(t *testing.T) {
	f := newSavedViewFixture(t)
	previous := f.preferences()
	next := f.preferences()
	next.PreviousEventID = strings.Repeat("d", 64)
	if err := ValidateNotificationPreferencesSuccession(previous, next); err != nil {
		t.Fatalf("a valid successor was rejected: %v", err)
	}

	rootless := f.preferences()
	if err := ValidateNotificationPreferencesSuccession(previous, rootless); err == nil {
		t.Fatal("a successor that names no predecessor was accepted")
	}
	stolen := next
	stolen.Owner = f.other
	if err := ValidateNotificationPreferencesSuccession(previous, stolen); err == nil {
		t.Fatal("a successor changing its owner was accepted")
	}
	moved := next
	moved.Repository = f.otherRepo
	if err := ValidateNotificationPreferencesSuccession(previous, moved); err == nil {
		t.Fatal("a successor changing its repository was accepted")
	}
}

// Mute and route matching is a decision table with one entry per subject kind.
func TestMuteAndRouteMatching(t *testing.T) {
	f := newSavedViewFixture(t)
	rule := NotificationRuleTaskAssigned
	cases := map[string]struct {
		mute NotificationMuteV1
		want bool
	}{
		"all":               {NotificationMuteV1{SubjectType: NotificationMuteAll}, true},
		"this task":         {NotificationMuteV1{SubjectType: NotificationMuteTask, Subject: "task-1"}, true},
		"another task":      {NotificationMuteV1{SubjectType: NotificationMuteTask, Subject: "task-2"}, false},
		"this team":         {NotificationMuteV1{SubjectType: NotificationMuteTeam, Subject: f.team}, true},
		"this actor":        {NotificationMuteV1{SubjectType: NotificationMuteActor, Subject: f.other}, true},
		"another project":   {NotificationMuteV1{SubjectType: NotificationMuteProject, Subject: f.project}, false},
		"another rule only": {NotificationMuteV1{SubjectType: NotificationMuteAll, Rules: []NotificationRuleV1{NotificationRuleGrantChanged}}, false},
		"this rule named":   {NotificationMuteV1{SubjectType: NotificationMuteAll, Rules: []NotificationRuleV1{rule}}, true},
	}
	for name, testCase := range cases {
		if got := testCase.mute.MuteMatches(rule, "task-1", "", "", f.team, f.other); got != testCase.want {
			t.Errorf("mute %q matched = %v, want %v", name, got, testCase.want)
		}
	}

	// A route's filter and its switch are separate answers: "off" and "never
	// about that rule" are different explanations for the same silence.
	route := NotificationRouteV1{Channel: NotificationChannelInbox, Enabled: false}
	if !route.AppliesTo(rule) {
		t.Fatal("an empty rule filter must cover every rule")
	}
	if route.RouteMatches(rule) {
		t.Fatal("a disabled route must not match")
	}
	route.Enabled = true
	route.Rules = []NotificationRuleV1{NotificationRuleGrantChanged}
	if route.AppliesTo(rule) || route.RouteMatches(rule) {
		t.Fatal("a route filtered to another rule must not match")
	}
}

// TestNotificationPreferencesSealedIsOptInPerDocument confirms every kind-30910
// notification-preferences consumer path decides sealed vs plaintext based on
// the document's own schema field (Sealed), not on kind number.
//
// nostrig-j9a2: kind-30910 is the shared entity kind — cejx sealing choice for
// one d-tag prefix must not force sealing on other kind-30910 consumers.
func TestNotificationPreferencesSealedIsOptInPerDocument(t *testing.T) {
	f := newSavedViewFixture(t)

	// Consumer path 1 — CanonicalNotificationPreferencesV1
	// This is the protocol canonicaliser: every ingress path and every
	// re-validation path passes through it. It checks Sealed != nil on the
	// document, never on kind number.
	t.Run("canonical-sealed-accepted", func(t *testing.T) {
		payload := f.preferences()
		payload.Sealed = &NotificationPreferencesSealedV1{
			Schema:        SchemaNotificationPreferencesSealedV1,
			Recipient:     f.other,
			PolicyEventID: f.policyEvent,
			Ciphertext:    structurallyValidNotificationCiphertext(1),
		}
		canonical, err := CanonicalNotificationPreferencesV1(payload)
		if err != nil {
			t.Fatalf("a sealed notification preference document must be accepted: %v", err)
		}
		if canonical.Sealed == nil {
			t.Fatal("canonical form dropped the sealed frame")
		}
		if len(canonical.Mutes) != 0 || len(canonical.TaskSubscriptions) != 0 || len(canonical.ProjectFollows) != 0 {
			t.Fatal("canonical form retained plaintext fields alongside sealed frame")
		}
	})

	t.Run("canonical-plaintext-accepted", func(t *testing.T) {
		payload := f.preferences()
		payload.Mutes = []NotificationMuteV1{{SubjectType: NotificationMuteAll}}
		canonical, err := CanonicalNotificationPreferencesV1(payload)
		if err != nil {
			t.Fatalf("a plaintext notification preference document must be accepted: %v", err)
		}
		if canonical.Sealed != nil {
			t.Fatal("plaintext document grew a sealed frame")
		}
		if len(canonical.Mutes) == 0 {
			t.Fatal("plaintext document lost its mutes")
		}
	})

	// Consumer path 2 — ValidateNotificationPreferences
	// This is what DecodeNotificationPreferences calls, and what every
	// strict decoder on the read path uses. It validates via the same
	// canonicaliser, so the decision is still per-document.
	t.Run("validate-sealed-accepted", func(t *testing.T) {
		payload := f.preferences()
		payload.Sealed = &NotificationPreferencesSealedV1{
			Schema:        SchemaNotificationPreferencesSealedV1,
			Recipient:     f.other,
			PolicyEventID: f.policyEvent,
			Ciphertext:    structurallyValidNotificationCiphertext(1),
		}
		if err := ValidateNotificationPreferences(payload); err != nil {
			t.Fatalf("a valid sealed document must pass validation: %v", err)
		}
	})

	t.Run("validate-plaintext-accepted", func(t *testing.T) {
		payload := f.preferences()
		payload.TaskSubscriptions = []string{"task-1"}
		if err := ValidateNotificationPreferences(payload); err != nil {
			t.Fatalf("a valid plaintext document must pass validation: %v", err)
		}
	})

	// Consumer path 3 — NotificationPreferencesDigest
	// The digest is what rule revisions commit to. Two documents that differ
	// only in whether interests are sealed produce different digests, so a
	// reader cannot conflate them by kind.
	t.Run("digest-sealed-differs-from-plaintext", func(t *testing.T) {
		plainPayload := f.preferences()
		plainPayload.TaskSubscriptions = []string{"task-1"}
		sealedPayload := f.preferences()
		sealedPayload.Sealed = &NotificationPreferencesSealedV1{
			Schema:        SchemaNotificationPreferencesSealedV1,
			Recipient:     f.other,
			PolicyEventID: f.policyEvent,
			Ciphertext:    structurallyValidNotificationCiphertext(1),
		}
		plainDigest, err := NotificationPreferencesDigest(plainPayload)
		if err != nil {
			t.Fatal(err)
		}
		sealedDigest, err := NotificationPreferencesDigest(sealedPayload)
		if err != nil {
			t.Fatal(err)
		}
		if plainDigest == sealedDigest {
			t.Fatal("a sealed-interest digest MUST differ from a plaintext digest: conflating them by kind would let a reader validate the wrong commitment")
		}
	})

	// Consumer path 4 — BuildNotificationPreferencesEntity / DecodeNotificationPreferences
	// The entity round-trip is what the indexer uses to persist and
	// re-validate. The Type on the entity wrapper is always
	// EntityNotificationPreferences regardless of sealed vs plaintext, so the
	// kind never appears and the decision is per-document.
	t.Run("entity-roundtrip-preserves-sealed-choice", func(t *testing.T) {
		payload := f.preferences()
		payload.Sealed = &NotificationPreferencesSealedV1{
			Schema:        SchemaNotificationPreferencesSealedV1,
			Recipient:     f.other,
			PolicyEventID: f.policyEvent,
			Ciphertext:    structurallyValidNotificationCiphertext(1),
		}
		entity, err := BuildNotificationPreferencesEntity(payload)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := DecodeNotificationPreferences(entity)
		if err != nil {
			t.Fatal(err)
		}
		if decoded.Sealed == nil {
			t.Fatal("entity round-trip dropped the sealed frame")
		}
		if decoded.Sealed.Ciphertext != payload.Sealed.Ciphertext {
			t.Fatal("entity round-trip changed the sealed ciphertext")
		}
	})

	t.Run("entity-roundtrip-preserves-plaintext-choice", func(t *testing.T) {
		payload := f.preferences()
		payload.TaskSubscriptions = []string{"task-1"}
		entity, err := BuildNotificationPreferencesEntity(payload)
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := DecodeNotificationPreferences(entity)
		if err != nil {
			t.Fatal(err)
		}
		if decoded.Sealed != nil {
			t.Fatal("entity round-trip grew a sealed frame on a plaintext document")
		}
		if len(decoded.TaskSubscriptions) != 1 || decoded.TaskSubscriptions[0] != "task-1" {
			t.Fatal("entity round-trip lost plaintext data")
		}
	})

	// Consumer path 5 — ParseNotificationPreferencesCoordinate
	// The coordinate parser retrieves the owner and repository from the
	// document address. It does not read the content at all, so it cannot
	// possibly make a sealed decision based on kind.
	t.Run("coordinate-parser-is-content-agnostic", func(t *testing.T) {
		coordinate, err := NotificationPreferencesCoordinate(f.owner, f.repository)
		if err != nil {
			t.Fatal(err)
		}
		owner, repository, err := ParseNotificationPreferencesCoordinate(coordinate)
		if err != nil {
			t.Fatal(err)
		}
		if owner != f.owner || repository != f.repository {
			t.Fatalf("coordinate round-trip changed: (%s, %s)", owner, repository)
		}
	})
}

// cycleProject is a second project coordinate in the fixture repository.
func (f savedViewFixture) cycleProject(t *testing.T) string {
	t.Helper()
	coordinate, err := ProjectCoordinate(EntityProject, f.owner, f.repository, "borealis")
	if err != nil {
		t.Fatal(err)
	}
	return coordinate
}
