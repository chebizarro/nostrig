package taskfabric

import (
	"context"
	"strings"
	"testing"
)

// Three template methods are registered because three handlers exist, and no
// more.
//
// The registry discipline (nostrig-xuf) is that a registered name must have a
// command and a handler behind it: the org, team, and grant families once
// shipped registered, unreachable, and green. This workstream had two obvious
// opportunities to repeat that, and declines both.
//
// There is no `template/instantiate`: instantiation resolves into ordinary
// `task/create` parameters and travels the ordinary create path, so a method
// name for it would name no distinct handler.
//
// There is no `recurrence/run` and no `recurrence-worker` role: every
// occurrence is an ordinary create, authorized by the caller's ordinary create
// authority. A method would gate nothing, and a role would be a grant scope
// that confers no capability its holder did not already have -- surface with
// nothing behind it, which is precisely what the rule forbids.
func TestTemplateSurfaceRegistersOnlyWhatItImplements(t *testing.T) {
	registered := map[string]bool{}
	for _, descriptor := range MethodDescriptors() {
		registered[descriptor.Name] = true
	}
	for _, name := range []string{"template/publish", "template/get", "template/list"} {
		if !registered[name] {
			t.Fatalf("method %q is not registered, so the surface it serves is unreachable", name)
		}
	}
	for name := range registered {
		if strings.HasPrefix(name, "recurrence/") {
			t.Fatalf("method %q is registered but recurrence has no handler and no distinct authority: every occurrence is an ordinary task/create", name)
		}
		if name == "template/instantiate" || name == "template/create" || name == "template/update" {
			t.Fatalf("method %q is registered but nothing serves it; create and update are both template/publish", name)
		}
	}
}

// A registered read method must answer, not fall through to a generic error.
// Reads are dispatched by name inside their handler, so a name the handler does
// not know is as unreachable as a missing handler.
func TestEveryTemplateReadMethodIsAnsweredByItsHandler(t *testing.T) {
	handler := &Handler{Audit: discardAudit{}, Templates: &stubTemplateState{}}
	for _, descriptor := range MethodDescriptors() {
		if descriptor.Handler != handleTemplateQuery {
			continue
		}
		_, err := handler.dispatchTemplateQuery(context.Background(), descriptor, map[string]any{
			"repo_addr": "30617:" + strings.Repeat("a", 64) + ":repo", "template_id": "weekly-report",
		})
		if err != nil && strings.Contains(err.Error(), "unsupported template query") {
			t.Fatalf("method %q reaches its handler and is then not answered by it", descriptor.Name)
		}
	}
}

// Publication is refused without durable execution rather than served on a
// weaker path. A caller-signed entity has a CAS basis that only exists at
// submission time, so there is no correct way to serve it directly.
func TestTemplatePublicationRequiresDurableExecution(t *testing.T) {
	descriptor, ok := methodDescriptor("template/publish")
	if !ok {
		t.Fatal("template/publish is not registered")
	}
	if descriptor.Mutation != MutationTemplate {
		t.Fatalf("template/publish mutation kind = %q", descriptor.Mutation)
	}
	if descriptor.OfflineQueue != OfflineQueueNever {
		// The CAS basis is the projected current revision, which does not exist
		// on a client. A queued publication would be a compare-and-swap against
		// a value nobody had read.
		t.Fatalf("template publication must never be offline-queueable, got %q", descriptor.OfflineQueue)
	}
	if err := QueueEligibilityForCLIOperation(descriptor.CLIOperation, map[string]any{}); err == nil {
		t.Fatal("template publication was accepted for offline queueing")
	}
}
