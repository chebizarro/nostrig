package localindex

import (
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// NewPolicyAuthorizer composes the landed verified policy loader and indexer
// adapter. Missing or partial policy evidence remains fail-closed.
func NewPolicyAuthorizer(relays []string) indexer.Authorizer {
	loader := coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{Relays: append([]string(nil), relays...)})
	return coordination.NewIndexerAuthorizer(loader)
}

// NewIndexedPolicyAuthorizer additionally attaches the project reader an
// authorization decision needs.
//
// A project successor is judged against the project it replaces, and a health
// update against the exact revision it pins. Both live in the index this
// authorizer is about to write to, so a read-side deployment that does not
// attach the reader can only ever leave those events unresolved. Attaching it
// is what makes the fail-closed path a genuine "not yet" rather than a
// permanent one.
func NewIndexedPolicyAuthorizer(relays []string, store indexstore.Store) indexer.Authorizer {
	loader := coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{Relays: append([]string(nil), relays...)})
	authorizer := coordination.NewIndexerAuthorizer(loader)
	if store == nil {
		return authorizer
	}
	if resolver, err := project.NewResolver(store); err == nil {
		authorizer = authorizer.WithProjectStateResolver(resolver)
	}
	// A cycle is authorized against signed grants alone -- there is no cycle
	// state a decision reads -- so what it needs attached is the effective
	// permission resolver over this same index. Without it every cycle signed by
	// anyone but the repository owner stays permanently unresolved, which is
	// fail-closed but never becomes fail-open on its own.
	if resolver, err := teampolicy.NewEffectivePermissionResolver(store, teampolicy.ResolverOptions{}); err == nil {
		authorizer = authorizer.WithCyclePermissionResolver(resolver)
	}
	return authorizer
}
