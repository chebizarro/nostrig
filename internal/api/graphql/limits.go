package graphql

import (
	"fmt"
	"sync"
)

// Request bounds. They are defaults on Config rather than constants so an
// operator may narrow them; nothing may widen them past the documented ceiling,
// because these are the bounds the contract states.
const (
	// DefaultMaxBodyBytes bounds the HTTP request body, variables included.
	DefaultMaxBodyBytes int64 = 256 << 10
	// DefaultMaxDocumentBytes bounds the GraphQL document itself.
	DefaultMaxDocumentBytes = 64 << 10
	// DefaultMaxDepth bounds selection-set nesting.
	DefaultMaxDepth = 12
	// DefaultMaxParallelism bounds concurrent resolver execution.
	DefaultMaxParallelism = 8
	// DefaultCostBudget bounds the declared work of one request. Every root
	// field charges before it reads, so exhausting the budget refuses the whole
	// response rather than returning a truncated one.
	DefaultCostBudget = 10_000
)

// Page bounds per family. The cursor-paged families are wider than the bounded
// lists because a caller can page through them; a bounded list has to fit in one
// answer or be refused.
const (
	DefaultTaskPageSize    = 100
	MaxTaskPageSize        = 500
	DefaultSearchPageSize  = 100
	MaxSearchPageSize      = 500
	DefaultHistoryPageSize = 50
	MaxHistoryPageSize     = 200
	DefaultGraphPageSize   = 100
	MaxGraphPageSize       = 500
	DefaultBoundedListSize = 100
	MaxBoundedListSize     = 200
	MaxCommentPageSize     = 200
	// MaxViewRunResults bounds one saved-view run. The runner's own candidate
	// refusal is unchanged and still governs how much of the repository a run
	// may scan.
	MaxViewRunResults = 500
	// MaxGraphDepth is the traversal ceiling this API will request.
	MaxGraphDepth = 16
)

// Fixed per-field cost. A root field charges this plus the work it asks for, so
// a document that fans out across many root fields is bounded by the same
// budget as one that asks a single field for a large page.
const (
	costRootField      = 10
	costPerPageItem    = 1
	costPerGraphNode   = 2
	costCatalog        = 5
	costViewRunPerItem = 2
	// costRollupPerItem prices one project's rollup: a rollup walks the
	// project's whole membership subtree, so a roadmap that asks for one per
	// entry costs what it actually costs rather than what a bare listing costs.
	costRollupPerItem = 4
)

// Config is the validated request-bound configuration of one API server.
type Config struct {
	MaxBodyBytes     int64
	MaxDocumentBytes int
	MaxDepth         int
	MaxParallelism   int
	CostBudget       int
	// DisableIntrospection removes the schema from the response surface. A
	// public deployment may want it; the contract is published as a schema file
	// and generated catalogs either way.
	DisableIntrospection bool
}

func (c Config) withDefaults() Config {
	if c.MaxBodyBytes <= 0 {
		c.MaxBodyBytes = DefaultMaxBodyBytes
	}
	if c.MaxDocumentBytes <= 0 {
		c.MaxDocumentBytes = DefaultMaxDocumentBytes
	}
	if c.MaxDepth <= 0 {
		c.MaxDepth = DefaultMaxDepth
	}
	if c.MaxParallelism <= 0 {
		c.MaxParallelism = DefaultMaxParallelism
	}
	if c.CostBudget <= 0 {
		c.CostBudget = DefaultCostBudget
	}
	return c
}

func (c Config) validate() error {
	switch {
	case c.MaxBodyBytes > DefaultMaxBodyBytes:
		return fmt.Errorf("max body bytes %d exceeds the contract maximum %d", c.MaxBodyBytes, DefaultMaxBodyBytes)
	case c.MaxDocumentBytes > DefaultMaxDocumentBytes:
		return fmt.Errorf("max document bytes %d exceeds the contract maximum %d", c.MaxDocumentBytes, DefaultMaxDocumentBytes)
	case c.MaxDepth > DefaultMaxDepth:
		return fmt.Errorf("max depth %d exceeds the contract maximum %d", c.MaxDepth, DefaultMaxDepth)
	case c.CostBudget > DefaultCostBudget:
		return fmt.Errorf("cost budget %d exceeds the contract maximum %d", c.CostBudget, DefaultCostBudget)
	case int64(c.MaxDocumentBytes) > c.MaxBodyBytes:
		return fmt.Errorf("max document bytes %d cannot exceed max body bytes %d", c.MaxDocumentBytes, c.MaxBodyBytes)
	}
	return nil
}

// costBudget is the per-request work allowance.
//
// It is charged by the resolver that incurs the work rather than estimated from
// the document, because the honest cost of a facade field is the page it asks
// its landed service for. It is mutex-guarded because resolvers execute in
// parallel.
type costBudget struct {
	mu        sync.Mutex
	remaining int
	budget    int
}

func newCostBudget(budget int) *costBudget {
	return &costBudget{remaining: budget, budget: budget}
}

func (b *costBudget) charge(units int) error {
	if b == nil {
		return nil
	}
	if units < 0 {
		units = 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if units > b.remaining {
		return apiError(CodeQueryCostExceeded, fmt.Sprintf(
			"this request declares more work than the %d-unit budget allows; request smaller pages or fewer root fields", b.budget))
	}
	b.remaining -= units
	return nil
}

// pageSize resolves a requested page size against a family's bounds.
//
// A request above the maximum is refused rather than clamped. A silently
// clamped page is a caller believing it received everything it asked for, which
// is the failure mode every bound in this file exists to make visible.
func pageSize(requested int32, maximum int, argument string) (int, error) {
	value := int(requested)
	if value <= 0 {
		return 0, badInput("%s must be a positive integer", argument)
	}
	if value > maximum {
		return 0, badInput("%s must not exceed %d", argument, maximum)
	}
	return value, nil
}
