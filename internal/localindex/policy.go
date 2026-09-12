package localindex

import (
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/teampolicy"
	"github.com/chebizarro/nostrig/internal/workflow"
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
	return NewIndexedPolicyAuthorizerWithFetcher(nil, relays, store)
}

// NewIndexedPolicyAuthorizerWithFetcher is the same composition over a
// caller-supplied policy source.
//
// It exists for reconstruction. A restore from a backup archive carries the
// signed policy revisions its history was authorized under, and resolving them
// through the archive rather than a relay is what makes reconstruction possible
// with no network and no hosted service at all. The fetcher is a source of
// candidate events, not an authority: the loader still verifies owner
// authorship, coordinate, and signature on whatever it is handed, so an archive
// can transport policy but never assert it.
func NewIndexedPolicyAuthorizerWithFetcher(fetcher coordination.PolicyEventFetcher, relays []string, store indexstore.Store) indexer.Authorizer {
	options := coordination.PolicyLoaderOptions{
		Fetcher: fetcher, Relays: append([]string(nil), relays...),
	}
	if store != nil {
		// The durable revision floor lives in the same index the authorizer
		// writes to, so a relay set that withholds the newest revision cannot
		// move current policy backwards after a cache expiry.
		options.Floor = coordination.IndexstorePolicyFloor{Store: store}
	}
	loader := coordination.NewPolicyLoader(options)
	authorizer := coordination.NewIndexerAuthorizer(loader)
	if store == nil {
		return authorizer
	}
	// Identity authorization may read only the owner-signed authority config.
	// Binding projections are intentionally never wired into authorization.
	authorizer = authorizer.WithIdentityAuthorityResolver(coordination.IndexstoreIdentityAuthorityResolver{Store: store})
	if resolver, err := project.NewResolver(store); err == nil {
		authorizer = authorizer.WithProjectStateResolver(resolver)
	}
	// A cycle is authorized against signed grants alone -- there is no cycle
	// state a decision reads -- so what it needs attached is the effective
	// permission resolver over this same index. Without it every cycle signed by
	// anyone but the repository owner stays permanently unresolved, which is
	// fail-closed but never becomes fail-open on its own.
	// A workflow-pinned task operation names a configuration revision this index
	// can read. Without the revision resolver attached, verifyWorkflowEvidence
	// has nothing to check the pin against and leaves the operation permanently
	// unresolved -- so a repository that has turned workflow enforcement on
	// produces operations no read-side deployment can ever fold.
	if resolver, err := workflow.NewResolver(store); err == nil {
		authorizer = authorizer.WithWorkflowRevisionResolver(resolver)
	}
	if resolver, err := teampolicy.NewEffectivePermissionResolver(store, teampolicy.ResolverOptions{}); err == nil {
		authorizer = authorizer.WithCyclePermissionResolver(resolver)
		// Workflow configuration, templates, projects, conversation links, and
		// delegated device keys all authorize non-owner authors through this
		// same resolver. Each was constructed here and never attached, which
		// left every one of those families permanently unresolved unless the
		// repository owner signed it personally -- fail-closed, and never
		// fail-open on its own, but a team that configured a workflow could not
		// use a local index at all.
		authorizer = authorizer.WithWorkflowPermissionResolver(resolver)
		authorizer = authorizer.WithTemplatePermissionResolver(resolver)
		authorizer = authorizer.WithProjectPermissionResolver(resolver)
		authorizer = authorizer.WithDelegationResolver(resolver)
		// A saved view needs the same resolver for two different questions: a
		// shared view is authorized by an administrative grant, and a personal
		// view signed by a delegated device key is authorized by the delegation
		// that certifies it acts for its owner. Without it, an owner signing
		// directly still works and everything else stays unresolved.
		authorizer = authorizer.WithViewPermissionResolver(resolver)
		// Triage decisions need the same resolver for the triager role. Without
		// it, a repository owner can still triage their own inbox and everybody
		// else stays unresolved -- fail-closed, and never fail-open on its own.
		authorizer = authorizer.WithIntakePermissionResolver(resolver)
		// The notification worker resolver was constructed here and never
		// attached, which left every non-owner delivery permanently unresolved.
		authorizer = authorizer.WithNotificationPermissionResolver(resolver)
	}
	return authorizer
}
