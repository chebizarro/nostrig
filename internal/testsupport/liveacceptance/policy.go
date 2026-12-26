package liveacceptance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"

	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// DefaultLeaseSeconds and MaxLeaseSeconds are the lease bounds a live policy
// declares when the caller states none. They are long enough that a scenario
// never loses a claim to its own runtime and short enough to stay a lease.
const (
	DefaultLeaseSeconds = 300
	MaxLeaseSeconds     = 3600
)

// CoordinationPolicySpec is the owner-signed repository policy a live run
// publishes before its coordinator starts.
//
// A coordinator refuses to run for a repository whose policy does not name
// exactly one epoch authority, and it resolves that policy from the relays
// rather than from its own configuration. A live suite therefore has to publish
// real policy evidence: without it, coordinated claiming cannot be exercised at
// all, which is how the three-agent suite came to have no live proof of it
// (nostrig-uh7).
type CoordinationPolicySpec struct {
	// Writers and CheckpointPublishers are the identities the policy admits.
	Writers              []string
	CheckpointPublishers []string
	// Authorities is the coordination epoch. Exactly one entry is valid; the
	// owner is used when none is given, which is the single-coordinator shape
	// every live suite here runs.
	Authorities         []string
	DefaultLeaseSeconds int64
	MaxLeaseSeconds     int64
}

// PolicyEvidence is the immutable reference a caller cites for a published
// policy: the addressable coordinate and the exact event.
type PolicyEvidence struct {
	Coordinate string
	EventID    string
}

// PublishCoordinationPolicy publishes the owner-signed repository policy for
// one repository and returns the evidence that names it.
//
// The owner must be the repository coordinate's owner: policy evidence is
// resolved by author, so a policy signed by anyone else is not policy for this
// repository at all.
func PublishCoordinationPolicy(ctx context.Context, relays []string, owner Actor, repository string, spec CoordinationPolicySpec) (PolicyEvidence, error) {
	if owner.Signer == nil {
		return PolicyEvidence{}, errors.New("a signing owner is required to publish policy")
	}
	return PublishCoordinationPolicyAs(ctx, relays, owner.Signer, owner.PubKey, repository, spec)
}

// PublishCoordinationPolicyAs is PublishCoordinationPolicy for any owner signer,
// including Signet/NIP-46, whose key never leaves the bunker.
func PublishCoordinationPolicyAs(ctx context.Context, relays []string, signer manifestnostr.Signer, ownerPubKey, repository string, spec CoordinationPolicySpec) (PolicyEvidence, error) {
	if ctx == nil {
		return PolicyEvidence{}, errors.New("context is required")
	}
	if len(cleanPolicyList(relays)) == 0 {
		return PolicyEvidence{}, errors.New("at least one relay is required to publish policy")
	}
	if signer == nil {
		return PolicyEvidence{}, errors.New("a signing owner is required to publish policy")
	}
	owner := struct{ PubKey string }{ownerPubKey}
	repository = strings.TrimSpace(repository)
	coordinate, err := manifestnostr.ParseRepositoryAddress(repository)
	if err != nil {
		return PolicyEvidence{}, fmt.Errorf("repository %q: %w", repository, err)
	}
	if !strings.EqualFold(coordinate.Owner, owner.PubKey) {
		return PolicyEvidence{}, fmt.Errorf(
			"policy for %s must be signed by its owner %s, not %s", repository, coordinate.Owner, owner.PubKey)
	}

	authorities := canonicalPolicyList(spec.Authorities)
	if len(authorities) == 0 {
		authorities = []string{strings.ToLower(owner.PubKey)}
	}
	defaultLease, maxLease := spec.DefaultLeaseSeconds, spec.MaxLeaseSeconds
	if defaultLease <= 0 {
		defaultLease = DefaultLeaseSeconds
	}
	if maxLease <= 0 {
		maxLease = MaxLeaseSeconds
	}
	policy := protocol.RepositoryPolicy{
		Schema:               protocol.SchemaRepositoryPolicyV1,
		Writers:              canonicalPolicyList(spec.Writers),
		CheckpointPublishers: canonicalPolicyList(spec.CheckpointPublishers),
		Coordination: protocol.RepositoryCoordinationPolicy{
			Mode:                protocol.CoordinationCoordinated,
			Authorities:         authorities,
			DefaultLeaseSeconds: defaultLease,
			MaxLeaseSeconds:     maxLease,
		},
	}
	if policy.Writers == nil {
		policy.Writers = []string{}
	}
	if policy.CheckpointPublishers == nil {
		policy.CheckpointPublishers = []string{}
	}
	// Validate before publishing: an invalid policy on a relay is durable
	// evidence that a later resolver will reject, and the failure would be
	// reported far from the line that authored it.
	if err := protocol.ValidateRepositoryPolicy(policy); err != nil {
		return PolicyEvidence{}, fmt.Errorf("policy for %s: %w", repository, err)
	}

	data, err := json.Marshal(policy)
	if err != nil {
		return PolicyEvidence{}, err
	}
	entity := protocol.CollaborationEntity{
		Schema: protocol.SchemaCollaborationEntityV1, Type: protocol.EntityPolicy,
		Scope: repository, ID: "current", Data: data,
	}
	content, err := json.Marshal(entity)
	if err != nil {
		return PolicyEvidence{}, err
	}
	d, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		return PolicyEvidence{}, err
	}
	event := &gonostr.Event{
		Kind:      gonostr.Kind(protocol.KindCollaborationEntity),
		CreatedAt: gonostr.Timestamp(time.Now().Unix()),
		Content:   string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaCollaborationEntityV1},
			{protocol.TagD, d},
			{protocol.TagAddress, repository},
			{protocol.TagTopic, protocol.EntityPolicy.Topic()},
		},
	}
	publishCtx, cancel := withDefaultTimeout(ctx, DefaultRelayTimeout)
	defer cancel()
	if err := signer.SignEvent(publishCtx, event); err != nil {
		return PolicyEvidence{}, fmt.Errorf("sign policy for %s: %w", repository, err)
	}
	if _, err := manifestnostr.NewPublisher().Publish(publishCtx, relays, signer, []*gonostr.Event{event}); err != nil {
		return PolicyEvidence{}, fmt.Errorf("publish policy for %s: %w", repository, err)
	}
	return PolicyEvidence{
		Coordinate: fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, strings.ToLower(owner.PubKey), d),
		EventID:    event.ID.Hex(),
	}, nil
}

// canonicalPolicyList renders a public-key list the way a policy must carry
// it: lowercase, sorted, and unique. A caller that passed them in another
// order would author a policy every resolver refuses.
func canonicalPolicyList(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		if value == "" {
			continue
		}
		if _, duplicate := seen[value]; duplicate {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func cleanPolicyList(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}
