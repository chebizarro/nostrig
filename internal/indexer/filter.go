package indexer

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// QueryBounds are included in a filter identity. Nostr resumption remains inclusive.
type QueryBounds struct {
	Since *int64 `json:"since,omitempty"`
	Until *int64 `json:"until,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// FilterSet is one durable stream query and its stable canonical digest.
type FilterSet struct {
	Stream  indexstore.RelayStream `json:"stream"`
	Filters []gonostr.Filter       `json:"filters"`
	Digest  string                 `json:"digest"`
}

var taskOperations = []protocol.OperationName{
	protocol.OpFieldSet,
	protocol.OpFieldClear,
	protocol.OpSetAdd,
	protocol.OpSetRemove,
	protocol.OpDependencyAdd,
	protocol.OpDependencyRemove,
	protocol.OpCheckpointAppend,
	protocol.OpLifecycleTransition,
	protocol.OpClaimRequest,
	protocol.OpClaimGrant,
	protocol.OpClaimRelease,
	protocol.OpReviewRequest,
	protocol.OpReviewApprove,
	protocol.OpReviewReject,
	protocol.OpEvidenceAttach,
	protocol.OpExecutionStart,
	protocol.OpExecutionUpdate,
	protocol.OpExecutionEnd,
	protocol.OpSessionStart,
	protocol.OpSessionUpdate,
	protocol.OpSessionEnd,
	protocol.OpQualityRequire,
	protocol.OpQualityRespond,
	protocol.OpDeleteSoft,
	protocol.OpDeleteRestore,
	protocol.OpDeletePurgeMarker,
}

// MaterializedOperationSelectors returns the closed task/comment/gate vocabulary
// consumed by the per-task materializer, sorted lexically.
func MaterializedOperationSelectors() []protocol.OperationName {
	selectors := append([]protocol.OperationName(nil), taskOperations...)
	selectors = append(selectors, protocol.OpCommentAppend, protocol.OpGateRespond)
	sort.Slice(selectors, func(i, j int) bool { return selectors[i] < selectors[j] })
	return selectors
}

// OperationFilters builds exact kind/topic/operation/repository filters. Separate
// domain filters avoid accepting invalid topic/operation cross-products.
func OperationFilters(repository string, bounds QueryBounds) (FilterSet, error) {
	if repository == "" {
		return FilterSet{}, fmt.Errorf("repository coordinate is required")
	}
	taskSelectors := append([]protocol.OperationName(nil), taskOperations...)
	sort.Slice(taskSelectors, func(i, j int) bool { return taskSelectors[i] < taskSelectors[j] })
	filters := []gonostr.Filter{
		operationFilter(repository, protocol.DomainTask, taskSelectors, bounds),
		operationFilter(repository, protocol.DomainComment, []protocol.OperationName{protocol.OpCommentAppend}, bounds),
		operationFilter(repository, protocol.DomainGate, []protocol.OperationName{protocol.OpGateRespond}, bounds),
		operationFilter(repository, protocol.DomainMemory, []protocol.OperationName{protocol.OpMemoryAppend}, bounds),
		operationFilter(repository, protocol.DomainSecurity, securityOperations(), bounds),
	}
	return NewFilterSet(indexstore.RelayStreamOperations, filters)
}

// securityOperations is the publishable security vocabulary. Key distribution
// is excluded on purpose: it exists only inside NIP-59 delivery, so asking a
// relay for it would only ever surface a contract violation.
func securityOperations() []protocol.OperationName {
	all := protocol.DomainOperations(protocol.DomainSecurity)
	selectors := make([]protocol.OperationName, 0, len(all))
	for _, name := range all {
		if name == protocol.OpSecurityKeyDistribute {
			continue
		}
		selectors = append(selectors, name)
	}
	return selectors
}

// TeamPolicyEntityFilters is the exact organization, team, and grant entity query.
func TeamPolicyEntityFilters(repository string, bounds QueryBounds) (FilterSet, error) {
	return CollaborationEntityFilters(repository, []protocol.EntityType{
		protocol.EntityOrganization, protocol.EntityTeam, protocol.EntityRoleGrantSnapshot,
	}, bounds)
}

// WorkflowConfigurationEntityFilters is the exact workflow-configuration entity
// query for a repository and the team scopes a caller wants covered.
//
// A workflow entity's single `a` tag is its own scope, which is the repository
// for a repository-wide configuration and the team coordinate for a team one.
// Querying only the repository would therefore silently miss every team
// configuration, so the team scopes are named explicitly rather than assumed.
func WorkflowConfigurationEntityFilters(repository string, teamScopes []string, bounds QueryBounds) (FilterSet, error) {
	if repository == "" {
		return FilterSet{}, fmt.Errorf("repository coordinate is required")
	}
	scopes := []string{repository}
	for _, scope := range teamScopes {
		if strings.TrimSpace(scope) == "" {
			continue
		}
		if _, err := protocol.TeamAnchorRepository(scope); err != nil {
			return FilterSet{}, fmt.Errorf("workflow team scope: %w", err)
		}
		scopes = append(scopes, scope)
	}
	filter := gonostr.Filter{
		Kinds: []gonostr.Kind{gonostr.Kind(protocol.KindCollaborationEntity)},
		Tags: gonostr.TagMap{
			protocol.TagAddress: indexstore.SortedUniqueStrings(scopes),
			protocol.TagTopic:   {protocol.EntityWorkflowConfiguration.Topic()},
		},
	}
	applyBounds(&filter, bounds)
	return NewFilterSet(indexstore.RelayStreamEntities, []gonostr.Filter{filter})
}

// CollaborationEntityFilters builds an exact kind-30910 query for a closed
// set of typed entity topic tags.
func CollaborationEntityFilters(repository string, entityTypes []protocol.EntityType, bounds QueryBounds) (FilterSet, error) {
	if repository == "" {
		return FilterSet{}, fmt.Errorf("repository coordinate is required")
	}
	topics := make([]string, 0, len(entityTypes))
	for _, entityType := range entityTypes {
		if !entityType.Valid() {
			return FilterSet{}, fmt.Errorf("unknown collaboration entity type %q", entityType)
		}
		topics = append(topics, entityType.Topic())
	}
	topics = indexstore.SortedUniqueStrings(topics)
	if len(topics) == 0 {
		return FilterSet{}, fmt.Errorf("at least one collaboration entity type is required")
	}
	filter := gonostr.Filter{
		Kinds: []gonostr.Kind{gonostr.Kind(protocol.KindCollaborationEntity)},
		Tags: gonostr.TagMap{
			protocol.TagAddress: {repository},
			protocol.TagTopic:   topics,
		},
	}
	applyBounds(&filter, bounds)
	return NewFilterSet(indexstore.RelayStreamEntities, []gonostr.Filter{filter})
}

// MemoryEntityFilters retains the stable memory-only public query.
func MemoryEntityFilters(repository string, bounds QueryBounds) (FilterSet, error) {
	return CollaborationEntityFilters(repository, []protocol.EntityType{protocol.EntityMemorySnapshot}, bounds)
}

// CheckpointFilters builds the exact durable kind-30911 bootstrap query.
func CheckpointFilters(repository string, bounds QueryBounds) (FilterSet, error) {
	if repository == "" {
		return FilterSet{}, fmt.Errorf("repository coordinate is required")
	}
	filter := gonostr.Filter{
		Kinds: []gonostr.Kind{gonostr.Kind(protocol.KindTaskCheckpoint)},
		Tags: gonostr.TagMap{
			protocol.TagAddress: {repository},
			protocol.TagTopic:   {"manifest:task-checkpoint"},
		},
	}
	applyBounds(&filter, bounds)
	return NewFilterSet(indexstore.RelayStreamCheckpoints, []gonostr.Filter{filter})
}

func operationFilter(repository string, domain protocol.OperationDomain, selectors []protocol.OperationName, bounds QueryBounds) gonostr.Filter {
	operations := make([]string, len(selectors))
	for i, selector := range selectors {
		operations[i] = string(selector)
	}
	sort.Strings(operations)
	filter := gonostr.Filter{
		Kinds: []gonostr.Kind{gonostr.Kind(protocol.KindOperation)},
		Tags: gonostr.TagMap{
			protocol.TagAddress: {repository},
			protocol.TagTopic:   {domain.Topic()},
			protocol.TagOp:      operations,
		},
	}
	applyBounds(&filter, bounds)
	return filter
}

func applyBounds(filter *gonostr.Filter, bounds QueryBounds) {
	if bounds.Since != nil {
		filter.Since = gonostr.Timestamp(*bounds.Since)
	}
	if bounds.Until != nil {
		filter.Until = gonostr.Timestamp(*bounds.Until)
	}
	if bounds.Limit > 0 {
		filter.Limit = bounds.Limit
	}
}

// NewFilterSet defensively copies filters and computes a permutation-stable digest.
func NewFilterSet(stream indexstore.RelayStream, filters []gonostr.Filter) (FilterSet, error) {
	if stream != indexstore.RelayStreamOperations && stream != indexstore.RelayStreamCheckpoints && stream != indexstore.RelayStreamEntities {
		return FilterSet{}, fmt.Errorf("unsupported relay stream %q", stream)
	}
	copies := make([]gonostr.Filter, len(filters))
	for i := range filters {
		copies[i] = filters[i].Clone()
	}
	canonical, err := canonicalFilterSetJSON(stream, copies)
	if err != nil {
		return FilterSet{}, err
	}
	return FilterSet{Stream: stream, Filters: copies, Digest: indexstore.DigestBytes(canonical)}, nil
}

type canonicalFilter struct {
	IDs       []string       `json:"ids"`
	Kinds     []int          `json:"kinds"`
	Authors   []string       `json:"authors"`
	Tags      []canonicalTag `json:"tags"`
	Since     int64          `json:"since,omitempty"`
	Until     int64          `json:"until,omitempty"`
	Limit     int            `json:"limit,omitempty"`
	LimitZero bool           `json:"limit_zero,omitempty"`
	Search    string         `json:"search,omitempty"`
}

type canonicalTag struct {
	Name   string   `json:"name"`
	Values []string `json:"values"`
}

func canonicalFilterSetJSON(stream indexstore.RelayStream, filters []gonostr.Filter) ([]byte, error) {
	encoded := make([][]byte, len(filters))
	for i, filter := range filters {
		canonical := canonicalFilter{
			IDs:     indexstore.SortedUniqueStrings(hexIDs(filter.IDs)),
			Kinds:   sortedKinds(filter.Kinds),
			Authors: indexstore.SortedUniqueStrings(hexPubKeys(filter.Authors)),
			Since:   int64(filter.Since), Until: int64(filter.Until),
			Limit: filter.Limit, LimitZero: filter.LimitZero, Search: filter.Search,
		}
		tagNames := make([]string, 0, len(filter.Tags))
		for name := range filter.Tags {
			tagNames = append(tagNames, name)
		}
		sort.Strings(tagNames)
		canonical.Tags = make([]canonicalTag, 0, len(tagNames))
		for _, name := range tagNames {
			canonical.Tags = append(canonical.Tags, canonicalTag{Name: name, Values: indexstore.SortedUniqueStrings(filter.Tags[name])})
		}
		var err error
		encoded[i], err = json.Marshal(canonical)
		if err != nil {
			return nil, fmt.Errorf("marshal filter %d: %w", i, err)
		}
	}
	sort.Slice(encoded, func(i, j int) bool { return bytes.Compare(encoded[i], encoded[j]) < 0 })
	body := struct {
		Stream  indexstore.RelayStream `json:"stream"`
		Filters []json.RawMessage      `json:"filters"`
	}{Stream: stream, Filters: make([]json.RawMessage, len(encoded))}
	for i := range encoded {
		body.Filters[i] = encoded[i]
	}
	return json.Marshal(body)
}

func hexIDs(ids []gonostr.ID) []string {
	output := make([]string, len(ids))
	for i := range ids {
		output[i] = ids[i].Hex()
	}
	return output
}

func hexPubKeys(keys []gonostr.PubKey) []string {
	output := make([]string, len(keys))
	for i := range keys {
		output[i] = keys[i].Hex()
	}
	return output
}

func sortedKinds(kinds []gonostr.Kind) []int {
	output := make([]int, len(kinds))
	for i := range kinds {
		output[i] = int(kinds[i])
	}
	sort.Ints(output)
	if output == nil {
		return []int{}
	}
	return output
}
