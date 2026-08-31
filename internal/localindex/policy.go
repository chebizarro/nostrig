package localindex

import (
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
)

// NewPolicyAuthorizer composes the landed verified policy loader and indexer
// adapter. Missing or partial policy evidence remains fail-closed.
func NewPolicyAuthorizer(relays []string) indexer.Authorizer {
	loader := coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{Relays: append([]string(nil), relays...)})
	return coordination.NewIndexerAuthorizer(loader)
}
