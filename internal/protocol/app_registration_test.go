package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func appRegistrationFixture(t *testing.T) (owner string, payload AppRegistrationV1) {
	t.Helper()
	owner = strings.Repeat("a", 64)
	repository := "30617:" + owner + ":manifest"
	policyD, err := EntityDValue(EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	coordinate, err := AppRegistrationCoordinate(owner, repository, "helpdesk")
	if err != nil {
		t.Fatal(err)
	}
	return owner, AppRegistrationV1{
		Schema: SchemaAppRegistrationV1, ID: "helpdesk", AppCoordinate: coordinate,
		Repository: repository, Policy: "30910:" + owner + ":" + policyD,
		PolicyEventID: strings.Repeat("b", 64), OriginsEventID: strings.Repeat("c", 64),
		Action: AppRegistrationRegister, Name: "Helpdesk Bridge",
		HomepageURL:         "https://apps.example.com/helpdesk",
		RedirectURIPatterns: []string{"https://apps.example.com/oauth/callback", "https://apps.example.com/oauth/dev/*"},
		ContactPubKey:       strings.Repeat("d", 64),
		ScopeProfiles:       []AppScopeProfile{AppScopeCommentWrite, AppScopeTaskRead},
	}
}

func TestAppRegistrationAcceptedAndRefusedVectors(t *testing.T) {
	_, payload := appRegistrationFixture(t)
	entity, err := BuildAppRegistrationEntity(payload)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeAppRegistration(entity)
	if err != nil {
		t.Fatal(err)
	}
	// Canonical order is a property of the record, not of how it was authored.
	if decoded.ScopeProfiles[0] != AppScopeCommentWrite || decoded.ScopeProfiles[1] != AppScopeTaskRead {
		t.Fatalf("scope profiles were not canonically ordered: %+v", decoded.ScopeProfiles)
	}
	if decoded.RedirectURIPatterns[0] != "https://apps.example.com/oauth/callback" {
		t.Fatalf("redirect patterns were not canonically ordered: %+v", decoded.RedirectURIPatterns)
	}
	if decoded.Revoked() {
		t.Fatal("a register revision reported itself revoked")
	}

	refused := map[string]func(p AppRegistrationV1) AppRegistrationV1{
		"unknown schema":         func(p AppRegistrationV1) AppRegistrationV1 { p.Schema = "manifest.app-registration.v2"; return p },
		"unknown scope profile":  func(p AppRegistrationV1) AppRegistrationV1 { p.ScopeProfiles = []AppScopeProfile{"task:admin"}; return p },
		"empty scope profiles":   func(p AppRegistrationV1) AppRegistrationV1 { p.ScopeProfiles = nil; return p },
		"duplicate profile":      func(p AppRegistrationV1) AppRegistrationV1 { p.ScopeProfiles = []AppScopeProfile{AppScopeTaskRead, AppScopeTaskRead}; return p },
		"http homepage":          func(p AppRegistrationV1) AppRegistrationV1 { p.HomepageURL = "http://apps.example.com/x"; return p },
		"homepage credentials":   func(p AppRegistrationV1) AppRegistrationV1 { p.HomepageURL = "https://u:p@apps.example.com/x"; return p },
		"homepage fragment":      func(p AppRegistrationV1) AppRegistrationV1 { p.HomepageURL = "https://apps.example.com/x#f"; return p },
		"http redirect":          func(p AppRegistrationV1) AppRegistrationV1 { p.RedirectURIPatterns = []string{"http://apps.example.com/cb"}; return p },
		"wildcard host":          func(p AppRegistrationV1) AppRegistrationV1 { p.RedirectURIPatterns = []string{"https://*.example.com/cb"}; return p },
		"interior wildcard":      func(p AppRegistrationV1) AppRegistrationV1 { p.RedirectURIPatterns = []string{"https://apps.example.com/*/cb"}; return p },
		"redirect query":         func(p AppRegistrationV1) AppRegistrationV1 { p.RedirectURIPatterns = []string{"https://apps.example.com/cb?a=1"}; return p },
		"redirect relative path": func(p AppRegistrationV1) AppRegistrationV1 { p.RedirectURIPatterns = []string{"https://apps.example.com/../cb"}; return p },
		"no redirect at all":     func(p AppRegistrationV1) AppRegistrationV1 { p.RedirectURIPatterns = nil; return p },
		"contact not a key":      func(p AppRegistrationV1) AppRegistrationV1 { p.ContactPubKey = "alice"; return p },
		"missing origins pin":    func(p AppRegistrationV1) AppRegistrationV1 { p.OriginsEventID = ""; return p },
		"root with a parent":     func(p AppRegistrationV1) AppRegistrationV1 { p.PreviousEventID = strings.Repeat("e", 64); return p },
		"coordinate mismatch": func(p AppRegistrationV1) AppRegistrationV1 {
			p.ID = "other"
			return p
		},
		"revoked_at without revoke": func(p AppRegistrationV1) AppRegistrationV1 {
			at := int64(1700000000)
			p.RevokedAt = &at
			return p
		},
	}
	for name, mutate := range refused {
		_, fresh := appRegistrationFixture(t)
		if _, err := CanonicalAppRegistrationV1(mutate(fresh)); err == nil {
			t.Errorf("vector %q was accepted", name)
		}
	}
}

// A client secret has no field to live in, and a document that invents one is
// refused rather than published with an ignored key. This is the whole reason
// the family decodes strictly.
func TestAppRegistrationRefusesAnyClientSecretField(t *testing.T) {
	_, payload := appRegistrationFixture(t)
	entity, err := BuildAppRegistrationEntity(payload)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(entity.Data, &body); err != nil {
		t.Fatal(err)
	}
	for key := range body {
		if strings.Contains(key, "secret") || strings.Contains(key, "token") || strings.Contains(key, "password") {
			t.Fatalf("signed app registration carries field %q", key)
		}
	}
	body["client_secret"] = json.RawMessage(`"hunter2"`)
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	smuggled := entity
	smuggled.Data = raw
	if _, err := DecodeAppRegistration(smuggled); err == nil {
		t.Fatal("an app registration carrying client_secret decoded")
	}
}

func TestAppRegistrationSuccessionAndTombstone(t *testing.T) {
	owner, root := appRegistrationFixture(t)
	root, err := CanonicalAppRegistrationV1(root)
	if err != nil {
		t.Fatal(err)
	}
	next := root
	next.Action = AppRegistrationUpdate
	next.PreviousEventID = strings.Repeat("f", 64)
	next.Name = "Helpdesk Bridge (EU)"
	next, err = CanonicalAppRegistrationV1(next)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateAppRegistrationSuccession(root, next); err != nil {
		t.Fatalf("an ordinary update was refused: %v", err)
	}

	at := int64(1700000000)
	tombstone := next
	tombstone.Action = AppRegistrationRevoke
	tombstone.PreviousEventID = strings.Repeat("1", 64)
	tombstone.RevokedAt = &at
	tombstone, err = CanonicalAppRegistrationV1(tombstone)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateAppRegistrationSuccession(next, tombstone); err != nil {
		t.Fatalf("revoke was refused: %v", err)
	}
	// A tombstone states one fact. Widening the scope profiles on the way out
	// would let revocation publish an unreviewed registration.
	widened := tombstone
	widened.ScopeProfiles = append(append([]AppScopeProfile(nil), tombstone.ScopeProfiles...), AppScopeTaskWrite)
	widened, err = CanonicalAppRegistrationV1(widened)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateAppRegistrationSuccession(next, widened); err == nil {
		t.Fatal("a revoke that widened scope profiles was accepted")
	}
	// Revocation is terminal: the identity is spent, never reopened.
	after := tombstone
	after.Action = AppRegistrationUpdate
	after.RevokedAt = nil
	after, err = CanonicalAppRegistrationV1(after)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateAppRegistrationSuccession(tombstone, after); err == nil {
		t.Fatal("a revoked app accepted a further revision")
	}
	if err := ValidateAppRegistrationSigner(root, owner); err != nil {
		t.Fatalf("owner signature was refused: %v", err)
	}
	if err := ValidateAppRegistrationSigner(root, strings.Repeat("9", 64)); err == nil {
		t.Fatal("a non-owner signature was accepted")
	}
}

func TestAppScopeProfileVocabularyIsClosedAndNamesItself(t *testing.T) {
	want := []string{"comment:write", "notification:read", "project:read", "project:write", "task:read", "task:write"}
	got := AppScopeProfileNames()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("v1 scope profile vocabulary drifted: %v", got)
	}
	for _, profile := range AppScopeProfiles() {
		methods, ok := AppScopeProfileMethods(profile)
		if !ok || len(methods) == 0 {
			t.Fatalf("profile %q admits nothing", profile)
		}
		for index := 1; index < len(methods); index++ {
			if methods[index] <= methods[index-1] {
				t.Fatalf("profile %q methods are not sorted and unique: %v", profile, methods)
			}
		}
		// The returned set is a copy: a caller that mutated it would change
		// what every future installation means.
		methods[0] = "task/purge"
		again, _ := AppScopeProfileMethods(profile)
		if again[0] == "task/purge" {
			t.Fatalf("profile %q leaked its method table", profile)
		}
	}
	if _, err := AppScopeProfileSetMethods([]AppScopeProfile{AppScopeTaskRead, "task:admin"}); err == nil {
		t.Fatal("an unknown profile was silently dropped from a set union")
	} else if !strings.Contains(err.Error(), "task:read") {
		t.Fatalf("the refusal did not list the accepted names: %v", err)
	}
	union, err := AppScopeProfileSetMethods([]AppScopeProfile{AppScopeCommentWrite, AppScopeTaskRead})
	if err != nil {
		t.Fatal(err)
	}
	if len(union) != 7 || union[0] != "task/comment-add" {
		t.Fatalf("profile union is wrong: %v", union)
	}
	// Deliberate exclusions: destruction is not writing, and moderation is not
	// speech.
	write, _ := AppScopeProfileMethods(AppScopeTaskWrite)
	for _, forbidden := range []string{"task/delete", "task/purge", "task/restore"} {
		for _, method := range write {
			if method == forbidden {
				t.Fatalf("task:write admits %s", forbidden)
			}
		}
	}
	comment, _ := AppScopeProfileMethods(AppScopeCommentWrite)
	for _, forbidden := range []string{"task/comment-edit", "task/comment-delete"} {
		for _, method := range comment {
			if method == forbidden {
				t.Fatalf("comment:write admits %s", forbidden)
			}
		}
	}
}

func TestAppRedirectPatternMatching(t *testing.T) {
	patterns := []string{"https://apps.example.com/oauth/callback", "https://apps.example.com/oauth/dev/*"}
	allowed := []string{
		"https://apps.example.com/oauth/callback",
		"https://apps.example.com/oauth/callback?state=abc",
		"https://apps.example.com/oauth/dev/alice",
		"https://apps.example.com/oauth/dev/alice/deep",
	}
	for _, candidate := range allowed {
		if !AppRedirectURIAllowed(patterns, candidate) {
			t.Errorf("%s was refused", candidate)
		}
	}
	denied := []string{
		"http://apps.example.com/oauth/callback",
		"https://apps.example.com/oauth/callbackx",
		"https://evil.example.com/oauth/callback",
		"https://apps.example.com/oauth/dev",
		"https://apps.example.com.evil.test/oauth/dev/x",
		"not a url",
	}
	for _, candidate := range denied {
		if AppRedirectURIAllowed(patterns, candidate) {
			t.Errorf("%s was admitted", candidate)
		}
	}
}

func TestAppRegistrationOriginsAreAllowlisted(t *testing.T) {
	owner, payload := appRegistrationFixture(t)
	payload, err := CanonicalAppRegistrationV1(payload)
	if err != nil {
		t.Fatal(err)
	}
	origins, err := AppRegistrationOrigins(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(origins) != 1 || origins[0] != "https://apps.example.com" {
		t.Fatalf("origins = %v", origins)
	}
	policyD, _ := EntityDValue(EntityPolicy, payload.Repository, "current")
	allowlist := ConversationOriginsV1{
		Schema: SchemaConversationOriginsV1, Repository: payload.Repository,
		Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("b", 64),
		Origins: []string{"https://apps.example.com"},
	}
	if origin, ok := AppRegistrationOriginsAllowed(allowlist, payload); !ok {
		t.Fatalf("an allowlisted registration was refused at %s", origin)
	}
	elsewhere := payload
	elsewhere.RedirectURIPatterns = append(append([]string(nil), payload.RedirectURIPatterns...), "https://evil.example.com/cb")
	elsewhere, err = CanonicalAppRegistrationV1(elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	origin, ok := AppRegistrationOriginsAllowed(allowlist, elsewhere)
	if ok || origin != "https://evil.example.com" {
		t.Fatalf("an off-allowlist redirect origin was admitted: origin=%q ok=%v", origin, ok)
	}
}
