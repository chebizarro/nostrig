package graphql

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The schema and the resolver are one contract. A field the schema publishes
// and the resolver cannot answer is a promise this service breaks at runtime,
// so it is a startup failure instead.
func TestSchemaCompilesAgainstTheResolver(t *testing.T) {
	server, err := NewServer(Dependencies{}, Config{})
	if err != nil {
		t.Fatalf("the published schema does not compile against its resolver: %v", err)
	}
	if server.Schema() == nil {
		t.Fatal("expected a compiled schema")
	}
}

// Every root query field must be reachable. Reflecting over the resolver would
// prove only that the resolver has methods; executing every field against a
// server with no store proves each one is wired, and that an unconfigured
// deployment refuses rather than answering.
func TestEveryRootQueryFieldIsReachableAndFailsClosedWhenUnconfigured(t *testing.T) {
	server, err := NewServer(Dependencies{}, Config{})
	if err != nil {
		t.Fatal(err)
	}
	documents := map[string]string{
		"task":          `{ task(repository:"r", task:"t") { found } }`,
		"tasks":         `{ tasks(repository:"r") { nextCursor } }`,
		"comments":      `{ comments(repository:"r", task:"t") { comments { id } } }`,
		"search":        `{ search(repository:"r", text:"x") { nextCursor } }`,
		"taskHistory":   `{ taskHistory(repository:"r", task:"t") { nextCursor } }`,
		"taskConflicts": `{ taskConflicts(repository:"r", task:"t") { conflicts { field } } }`,
		"taskGraph":     `{ taskGraph(repository:"r", task:"t") { nextCursor } }`,
		"project":       `{ project(repository:"r", project:"p") { found } }`,
		"projects":      `{ projects(repository:"r") { projects { id } } }`,
		"cycle":         `{ cycle(repository:"r", cycle:"c") { found } }`,
		"cycles":        `{ cycles(repository:"r") { cycles { id } } }`,
		"view":          `{ view(repository:"r", view:"v") { found } }`,
		"views":         `{ views(repository:"r") { views { id } } }`,
		"viewRun":       `{ viewRun(repository:"r", view:"v") { resultDigest } }`,
		"intake":        `{ intake(repository:"r", intake:"i") { found } }`,
		"intakes":       `{ intakes(repository:"r") { intakes { intakeId } } }`,
	}
	for field, document := range documents {
		t.Run(field, func(t *testing.T) {
			ctx := WithRequestState(context.Background(), DenyAllAuthorizer{}, DefaultCostBudget, time.Now())
			response := server.Exec(ctx, Request{Query: document})
			if len(response.Errors) == 0 {
				t.Fatalf("%s answered without an authorizer or a store", field)
			}
			code, _ := response.Errors[0].Extensions["code"].(string)
			if code != CodeUnauthenticated {
				t.Fatalf("%s refused with %q, want %q (message %q)", field, code, CodeUnauthenticated, response.Errors[0].Message)
			}
		})
	}
	// The catalogs are the API's own contract rather than a repository read, so
	// they are checked separately: they must still refuse without a request
	// identity, because an unauthenticated caller learns nothing here either.
	for _, document := range []string{`{ mutationCatalog { version } }`, `{ readCatalog { version } }`} {
		if response := server.Exec(context.Background(), Request{Query: document}); len(response.Errors) == 0 {
			t.Fatalf("%s answered a request with no verified identity", document)
		}
	}
}

// A resolver reached without request state is a read nobody authenticated.
func TestResolversRefuseARequestWithNoInstalledState(t *testing.T) {
	if _, err := requestFrom(context.Background()); err == nil {
		t.Fatal("a context with no request state must not resolve")
	}
}

// The schema document is the published contract, so its shape is asserted
// rather than left to whatever the file happens to contain.
func TestSchemaDocumentPublishesTheV1Contract(t *testing.T) {
	source := SchemaSource()
	for _, required := range []string{
		"scalar JSON", "scalar Long", "type IndexEvidenceV1", "type Query",
		"mutationCatalog: MutationCatalogV1!", "readCatalog: ReadCatalogV1!",
	} {
		if !strings.Contains(source, required) {
			t.Errorf("the published schema does not declare %q", required)
		}
	}
	// Mutations and subscriptions land in later revisions of this API. A schema
	// that declared them before the resolvers existed would advertise a
	// capability the service does not have.
	for _, absent := range []string{"type Mutation {", "type Subscription {"} {
		if strings.Contains(source, absent) {
			t.Errorf("the v1 schema must not declare %q yet", absent)
		}
	}
}
