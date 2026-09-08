package graphql

import (
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// The notification read surface answers about one PERSON, not about the
// repository -- and that is exactly why it requires repository-wide authority
// (nostrig-rvzz, evaluated under nostrig-clmi).
//
// `inbox` and `notificationPreferences` are the only two read fields that set
// RequireRepositoryWide unconditionally. Every other repository-wide field
// turns the requirement off when the caller names a team, because for those a
// team-narrowed answer is a complete answer to a narrower question. A
// notification stream has no such narrower question that is answerable
// faithfully, and these tests pin the four structural facts that make that so.
// The reasoning is recorded in docs/designs/notification-scope-boundary.md;
// anything here failing means that document needs revisiting before the
// behaviour is changed.

// A notification field must ask for repository-wide authority, and the flag
// must remain a real distinction rather than something set everywhere.
func TestNotificationReadsRequireRepositoryWideAuthority(t *testing.T) {
	for field, document := range map[string]string{
		"inbox":                   `{ inbox(repository:$repo) { owner } }`,
		"notificationPreferences": `{ notificationPreferences(repository:$repo) { owner } }`,
	} {
		t.Run(field, func(t *testing.T) {
			f := newFixture(t, false)
			document = strings.ReplaceAll(document, "$repo", strconv.Quote(f.repository))
			// The answer is irrelevant: authorization happens before any
			// deployment dependency is consulted, so the recorded question is
			// asked whether or not this fixture can answer it.
			f.exec(t, document, nil)
			request := lastRequest(t, f.authorizer)
			if request.Method != QueryFieldMethods()[field] {
				t.Fatalf("%s authorized method %q", field, request.Method)
			}
			if !request.RequireRepositoryWide {
				t.Fatalf("%s did not require repository-wide authority; a grant narrowed to one team "+
					"would receive a filtered stream it could not tell was filtered", field)
			}
		})
	}

	// The contrast: a field that IS narrowable drops the requirement when the
	// caller names a team. Without this the assertion above would also pass on
	// a build that required repository-wide authority for everything, which
	// would prove nothing about the notification surface in particular.
	f := newFixture(t, false)
	f.exec(t, `{ projects(repository:`+strconv.Quote(f.repository)+`, team:"30910:`+strings.Repeat("b", 64)+`:team") { projects { id } } }`, nil)
	if lastRequest(t, f.authorizer).RequireRepositoryWide {
		t.Fatal("a team-named project list demanded repository-wide authority, so the flag marks nothing in particular")
	}
}

var narrowingArgument = regexp.MustCompile(`\b(team|project|projects|scope)\s*:`)

// No caller may ASK for a narrowed notification stream either.
//
// Making the requirement conditional on an argument -- the pattern every
// narrowable field uses -- is the obvious way to "fix" the refusal, and it is
// the one this decision rejects. The schema is where that would first appear,
// so it is pinned here: an argument added to either field fails this test
// before any resolver change can make the narrowing real.
func TestNotificationReadFieldsOfferNoScopeNarrowingArgument(t *testing.T) {
	sdl, err := os.ReadFile("schema.graphql")
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"inbox", "notificationPreferences"} {
		definition := ""
		for _, line := range strings.Split(string(sdl), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), field+"(") {
				definition = line
				break
			}
		}
		if definition == "" {
			t.Fatalf("the schema declares no %s root field", field)
		}
		arguments := definition[strings.Index(definition, "(")+1 : strings.LastIndex(definition, ")")]
		if match := narrowingArgument.FindString(arguments); match != "" {
			t.Errorf("%s now offers a %q argument. A notification stream is one person's whole stream; "+
				"see docs/designs/notification-scope-boundary.md before making the requirement conditional on it.",
				field, strings.TrimSuffix(match, ":"))
		}
	}
}

// The projected inbox cannot be narrowed at the query, only after it.
//
// Every narrowable list in this API applies its ceiling in the projection query,
// before rows, pagination and counts -- see narrowProjectScope in
// internal/taskfabric. NotificationItemQuery has no team or project dimension,
// so a scoped inbox could only be produced by discarding rows after the ordered
// scan that produced the page cursor. Adding a dimension here is precisely the
// change that would make a scoped inbox implementable, so it fails this test
// and sends the author to the decision first.
func TestNotificationItemQueryHasNoScopeDimensionToNarrowOn(t *testing.T) {
	query := reflect.TypeOf(indexstore.NotificationItemQuery{})
	for index := 0; index < query.NumField(); index++ {
		switch name := query.Field(index).Name; name {
		case "Team", "Project", "Projects", "Scope":
			t.Errorf("NotificationItemQuery gained a %q dimension. A scoped inbox is now representable at the "+
				"query rather than only after it; see docs/designs/notification-scope-boundary.md.", name)
		}
	}
}

// A delivery carries no scope that could faithfully classify every item.
//
// `Team` is optional and pinned at derivation time, and there is no project
// field at all. Both facts are load-bearing for the decision: an item with no
// team cannot be classified either way, and a project-narrowed grant has
// nothing to classify against at all. If either changes, the honesty argument
// changes with it.
func TestNotificationDeliveryCarriesNoCompleteScopeClassification(t *testing.T) {
	delivery := reflect.TypeOf(protocol.NotificationDeliveryV1{})
	team, ok := delivery.FieldByName("Team")
	if !ok {
		t.Fatal("a delivery no longer carries a team at all")
	}
	if !strings.Contains(team.Tag.Get("json"), "omitempty") {
		t.Error("delivery.Team is now mandatory. Every item could be classified by team, which removes the " +
			"'unclassifiable item' half of the refusal in docs/designs/notification-scope-boundary.md.")
	}
	if _, hasProject := delivery.FieldByName("Project"); hasProject {
		t.Error("a delivery now names a project. A project-narrowed inbox is newly classifiable; " +
			"see docs/designs/notification-scope-boundary.md.")
	}
}
