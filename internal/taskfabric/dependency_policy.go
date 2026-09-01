package taskfabric

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/dependency"
)

// fixedDependencyPolicies resolves the strict dependency policy of each served
// repository from documents the operator configured.
//
// A repository with no configured policy resolves to an error rather than to a
// permissive default: an edge admitted under an invented policy would be an
// edge no reviewed rule allowed, and the acyclic guarantee the coordinator
// exists to enforce would be silently optional.
type fixedDependencyPolicies struct {
	policies map[string]dependency.Policy
}

func (p fixedDependencyPolicies) ResolveDependencyPolicy(_ context.Context, repository string) (dependency.Policy, error) {
	policy, ok := p.policies[strings.TrimSpace(repository)]
	if !ok {
		configured := make([]string, 0, len(p.policies))
		for name := range p.policies {
			configured = append(configured, name)
		}
		sort.Strings(configured)
		return dependency.Policy{}, fmt.Errorf("no dependency policy is configured for repository %s (configured: %s)",
			repository, strings.Join(configured, ", "))
	}
	return policy, nil
}

// loadDependencyPolicies decodes one strict policy document per path and binds
// each to the repository it names.
//
// Every document must name a served repository, and no two may name the same
// one: a coordinator that loaded a policy for a repository it does not serve,
// or two policies for one repository, could not say which rules it was
// enforcing.
func loadDependencyPolicies(paths []string, repositories []string) (dependency.PolicyProvider, error) {
	served := make(map[string]struct{}, len(repositories))
	for _, repository := range cleanStrings(repositories) {
		served[repository] = struct{}{}
	}
	policies := map[string]dependency.Policy{}
	for _, path := range cleanStrings(paths) {
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read dependency policy %s: %w", path, err)
		}
		policy, err := dependency.DecodePolicy(body)
		if err != nil {
			return nil, fmt.Errorf("load dependency policy %s: %w", path, err)
		}
		repository := strings.TrimSpace(policy.Repository)
		if len(served) != 0 {
			if _, ok := served[repository]; !ok {
				return nil, fmt.Errorf("dependency policy %s names repository %s, which this coordinator does not serve", path, repository)
			}
		}
		if _, duplicate := policies[repository]; duplicate {
			return nil, fmt.Errorf("dependency policy %s duplicates repository %s", path, repository)
		}
		policies[repository] = policy
	}
	if len(policies) == 0 {
		return nil, fmt.Errorf("no dependency policy document was loaded")
	}
	return fixedDependencyPolicies{policies: policies}, nil
}
