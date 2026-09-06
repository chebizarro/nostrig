package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// ArchiveRelay is the pseudo-relay identity a restore's policy loader is
// configured with. It is deliberately not a URL: nothing may mistake it for a
// relay the team selected, and the loader's "every configured relay answered"
// rule then holds over a source that always answers.
const ArchiveRelay = "archive"

type capturedAuthority struct {
	records []AuthorityRecord
	summary AuthoritySummary
}

// captureAuthority resolves the repository policy revisions a restore will need
// and records failures instead of dropping them.
//
// The pinned revisions come from the operations themselves: an operation names
// the exact policy it was authorized under, and resolving anything else at
// replay time would let a later policy re-decide an already-signed operation.
// The current revision is captured as well because collaboration entities
// authorize against current policy rather than a pin.
func captureAuthority(ctx context.Context, resolver coordination.RepositoryPolicyResolver, repository string, pinned []string) (capturedAuthority, []DeclaredGap) {
	summary := AuthoritySummary{PinnedPolicyEventIDs: pinned, ResolverConfigured: resolver != nil}
	if resolver == nil {
		if len(pinned) == 0 {
			return capturedAuthority{summary: summary}, nil
		}
		summary.UnresolvedPolicyEventIDs = pinned
		return capturedAuthority{summary: summary}, []DeclaredGap{{
			Kind: GapAuthorityUnresolved, Reason: indexstore.ReasonAuthorizationUnresolved,
			Detail: "no policy resolver was configured, so the archive carries no repository policy and a restore must reach the team's relays to authorize replay",
		}}
	}

	captured := make([]AuthorityRecord, 0, len(pinned)+1)
	seen := map[string]struct{}{}
	var gaps []DeclaredGap
	var unresolved []string

	if current, err := resolver.ResolveCurrent(ctx, repository); err == nil {
		if record, encodeErr := authorityRecord(current, AuthorityUsageCurrent); encodeErr == nil {
			captured = append(captured, record)
			seen[record.PolicyEventID] = struct{}{}
			summary.CurrentPolicyEventID = record.PolicyEventID
		}
	} else {
		gaps = append(gaps, DeclaredGap{
			Kind: GapAuthorityUnresolved, Reason: indexstore.ReasonAuthorizationUnresolved,
			Detail: "current repository policy could not be resolved: " + err.Error(),
		})
	}

	for _, eventID := range pinned {
		if _, duplicate := seen[eventID]; duplicate {
			continue
		}
		revision, err := resolver.ResolveRevision(ctx, repository, eventID)
		if err != nil {
			unresolved = append(unresolved, eventID)
			continue
		}
		record, encodeErr := authorityRecord(revision, AuthorityUsagePinned)
		if encodeErr != nil {
			unresolved = append(unresolved, eventID)
			continue
		}
		captured = append(captured, record)
		seen[record.PolicyEventID] = struct{}{}
	}
	if len(unresolved) != 0 {
		summary.UnresolvedPolicyEventIDs = unresolved
		gaps = append(gaps, DeclaredGap{
			Kind: GapAuthorityUnresolved, Reason: indexstore.ReasonAuthorizationUnresolved,
			Detail: fmt.Sprintf("%d pinned policy revision(s) could not be resolved, so a restore cannot authorize the operations pinned to them offline", len(unresolved)),
		})
	}
	summary.PolicyEventCount = len(captured)
	return capturedAuthority{records: captured, summary: summary}, gaps
}

func authorityRecord(resolved coordination.ResolvedPolicy, usage string) (AuthorityRecord, error) {
	raw, err := json.Marshal(resolved.Event)
	if err != nil {
		return AuthorityRecord{}, err
	}
	return AuthorityRecord{
		PolicyEventID: resolved.EventID, PolicyCoordinate: resolved.PolicyCoordinate,
		Usage: usage, Raw: raw,
	}, nil
}

// ArchivePolicyFetcher answers repository-policy queries from an archive's
// authority section, with an optional relay fallback.
//
// It is a fetcher rather than a resolver so the ordinary PolicyLoader keeps
// doing the verification: the archived bytes are re-checked for owner
// authorship, coordinate, and signature exactly as relay bytes are. An archive
// is a transport, never a trusted authority.
//
// Archive matches win over the fallback, including for current policy, and that
// is deliberate. A restore reproduces the decisions the archive recorded, which
// is what makes the reconstructed projections comparable to the ones the lost
// index held; resolving a newer current policy mid-replay would re-decide
// collaboration entities against a revision the source never saw and produce a
// workspace that matches neither. Catching up to a newer policy is a subsequent
// `manifest sync`'s job, and a restored workspace should be refreshed against
// the team's relays before it is treated as current.
type ArchivePolicyFetcher struct {
	events         []*gonostr.Event
	fallback       coordination.PolicyEventFetcher
	fallbackRelays []string
}

// NewArchivePolicyFetcher parses the archived policy events. Fallback may be nil
// for a fully offline restore.
func NewArchivePolicyFetcher(records []AuthorityRecord, fallback coordination.PolicyEventFetcher, fallbackRelays []string) (*ArchivePolicyFetcher, error) {
	fetcher := &ArchivePolicyFetcher{fallback: fallback, fallbackRelays: sortedUnique(fallbackRelays)}
	for _, record := range records {
		var event gonostr.Event
		if err := json.Unmarshal(record.Raw, &event); err != nil {
			return nil, fmt.Errorf("decode archived policy %s: %w", record.PolicyEventID, err)
		}
		copied := event
		fetcher.events = append(fetcher.events, &copied)
	}
	return fetcher, nil
}

// Fetch returns archived matches, falling back to relays only when the archive
// holds nothing for the filter.
func (f *ArchivePolicyFetcher) Fetch(ctx context.Context, relays []string, filter gonostr.Filter) ([]*gonostr.Event, error) {
	matches := make([]*gonostr.Event, 0, len(f.events))
	for _, event := range f.events {
		if matchesPolicyFilter(event, filter) {
			matches = append(matches, event)
		}
	}
	if len(matches) != 0 {
		return matches, nil
	}
	if f.fallback == nil {
		return nil, nil
	}
	target := f.fallbackRelays
	if len(target) == 0 {
		target = relays
	}
	if len(target) == 0 || (len(target) == 1 && target[0] == ArchiveRelay) {
		return nil, nil
	}
	return f.fallback.Fetch(ctx, target, filter)
}

// matchesPolicyFilter applies only the filter dimensions a policy lookup uses.
// It is intentionally narrow: this is not a relay, and a partial filter
// implementation that silently ignored a constraint could hand the loader a
// policy for the wrong repository.
func matchesPolicyFilter(event *gonostr.Event, filter gonostr.Filter) bool {
	if event == nil {
		return false
	}
	if len(filter.Kinds) != 0 && !containsKind(filter.Kinds, event.Kind) {
		return false
	}
	if len(filter.Authors) != 0 && !containsPubKey(filter.Authors, event.PubKey) {
		return false
	}
	if len(filter.IDs) != 0 && !containsID(filter.IDs, event.ID) {
		return false
	}
	for name, values := range filter.Tags {
		if len(values) == 0 {
			continue
		}
		if !hasTagValue(event, name, values) {
			return false
		}
	}
	return true
}

func containsKind(values []gonostr.Kind, candidate gonostr.Kind) bool {
	for _, value := range values {
		if value == candidate {
			return true
		}
	}
	return false
}

func containsPubKey(values []gonostr.PubKey, candidate gonostr.PubKey) bool {
	for _, value := range values {
		if value == candidate {
			return true
		}
	}
	return false
}

func containsID(values []gonostr.ID, candidate gonostr.ID) bool {
	for _, value := range values {
		if value == candidate {
			return true
		}
	}
	return false
}

func hasTagValue(event *gonostr.Event, name string, values []string) bool {
	for _, tag := range event.Tags {
		if len(tag) < 2 || tag[0] != strings.TrimPrefix(name, "#") {
			continue
		}
		for _, value := range values {
			if tag[1] == value {
				return true
			}
		}
	}
	return false
}
