package developmentautomation

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/integrationsdk"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

type NIP34Fetcher interface {
	FetchManyPaginated(context.Context, []string, []gonostr.Filter, nip34.PaginationOptions) ([]*gonostr.Event, error)
}

type NIP34Source struct {
	Name    string
	Binding RepositoryBinding
	Relays  []string
	Client  NIP34Fetcher
}

var _ integrationsdk.ObservationSource = (*NIP34Source)(nil)

func (s *NIP34Source) cursorGeneration() string {
	if s == nil {
		return integrationsdk.CursorGeneration("nip34")
	}
	origins := append([]string(nil), s.Relays...)
	clones := append([]string(nil), s.Binding.CloneURLs...)
	sort.Strings(origins)
	sort.Strings(clones)
	return integrationsdk.CursorGeneration("nip34", s.Name, s.Binding.Name, s.Binding.NIP34Coordinate, s.Binding.DefaultBranch, strings.Join(clones, "\x00"), strings.Join(origins, "\x00"))
}

// Poll implements the integrationsdk ObservationSource contract. Observe is
// retained below as the compatibility surface used by existing callers.
func (s *NIP34Source) Poll(ctx context.Context, cursor integrationsdk.Cursor) (integrationsdk.ObservationBatch, error) {
	observations, next, err := s.Observe(ctx, string(cursor))
	if err != nil {
		return integrationsdk.ObservationBatch{Cursor: cursor}, err
	}
	return integrationsdk.ObservationBatch{Observations: observations, Cursor: integrationsdk.Cursor(next), Unchanged: next == string(cursor)}, nil
}

const NIP34CIContext = "nip34/root-status"

type nip34Cursor struct {
	CreatedAt int64  `json:"created_at"`
	EventID   string `json:"event_id"`
}

func (s *NIP34Source) Observe(ctx context.Context, cursor string) ([]Observation, string, error) {
	if s == nil || s.Client == nil {
		return nil, cursor, errors.New("NIP-34 observation source is not initialized")
	}
	var max nip34Cursor
	if strings.TrimSpace(cursor) != "" {
		if err := integrationsdk.DecodeCursor(integrationsdk.Cursor(cursor), s.cursorGeneration(), &max); err != nil {
			if errors.Is(err, integrationsdk.ErrStaleGeneration) {
				return nil, cursor, err
			}
			return nil, cursor, errors.New("invalid NIP-34 source cursor")
		}
	}
	coordinate, err := nip34.ParseRepositoryAddress(s.Binding.NIP34Coordinate)
	if err != nil {
		return nil, cursor, err
	}
	owner, _ := gonostr.PubKeyFromHex(coordinate.Owner)
	filters := []gonostr.Filter{
		{Kinds: []gonostr.Kind{gonostr.Kind(nip34.KindRepositoryAnnouncement), gonostr.Kind(nip34.KindRepositoryState)}, Authors: []gonostr.PubKey{owner}, Tags: gonostr.TagMap{"d": []string{coordinate.RepoID}}},
		{Kinds: []gonostr.Kind{gonostr.Kind(nip34.KindPatch), gonostr.Kind(nip34.KindPullRequest)}, Tags: gonostr.TagMap{"a": []string{s.Binding.NIP34Coordinate}}},
	}
	events, err := s.Client.FetchManyPaginated(ctx, s.Relays, filters, nip34.PaginationOptions{})
	if err != nil {
		return nil, cursor, err
	}
	var latestAnnouncement *nip34.RepoAnnouncement
	var latestState *nip34.RepoState
	roots := map[string]*nip34.RootItem{}
	for _, event := range events {
		if err := validateSignedEvent(event); err != nil {
			return nil, cursor, err
		}
		updateNIPCursor(&max, event)
		switch int(event.Kind) {
		case nip34.KindRepositoryAnnouncement:
			if _, err := nip34.VerifyRepositoryOwnerEvent(event, s.Binding.NIP34Coordinate); err != nil {
				return nil, cursor, err
			}
			value, err := nip34.ParseRepoAnnouncement(event)
			if err != nil {
				return nil, cursor, err
			}
			if latestAnnouncement == nil || newerOrigin(value.CreatedAt.Unix(), value.EventID, latestAnnouncement.CreatedAt.Unix(), latestAnnouncement.EventID) {
				latestAnnouncement = value
			}
		case nip34.KindRepositoryState:
			if _, err := nip34.VerifyRepositoryOwnerEvent(event, s.Binding.NIP34Coordinate); err != nil {
				return nil, cursor, err
			}
			value, err := nip34.ParseRepoState(event)
			if err != nil {
				return nil, cursor, err
			}
			if latestState == nil || newerOrigin(value.CreatedAt.Unix(), value.EventID, latestState.CreatedAt.Unix(), latestState.EventID) {
				latestState = value
			}
		case nip34.KindPatch, nip34.KindPullRequest:
			value, err := nip34.ParseRootItem(event)
			if err != nil {
				return nil, cursor, err
			}
			if value.RepoAddr != s.Binding.NIP34Coordinate {
				return nil, cursor, errors.New("NIP-34 root repository binding mismatch")
			}
			roots[value.EventID] = value
		}
	}
	if latestAnnouncement == nil {
		return nil, cursor, errors.New("NIP-34 repository announcement is unavailable")
	}
	if !cloneSetsIntersect(latestAnnouncement.Clone, s.Binding.CloneURLs) {
		return nil, cursor, errors.New("NIP-34 repository clone URLs do not match configured forge binding")
	}
	rootIDs := make([]string, 0, len(roots))
	for id := range roots {
		rootIDs = append(rootIDs, id)
	}
	statuses := map[string]*nip34.StatusEvent{}
	if len(rootIDs) > 0 {
		statusEvents, err := s.Client.FetchManyPaginated(ctx, s.Relays, []gonostr.Filter{{Kinds: []gonostr.Kind{gonostr.Kind(nip34.KindStatusOpen), gonostr.Kind(nip34.KindStatusApplied), gonostr.Kind(nip34.KindStatusClosed), gonostr.Kind(nip34.KindStatusDraft)}, Tags: gonostr.TagMap{"e": rootIDs}}}, nip34.PaginationOptions{})
		if err != nil {
			return nil, cursor, err
		}
		for _, event := range statusEvents {
			if err := validateSignedEvent(event); err != nil {
				return nil, cursor, err
			}
			updateNIPCursor(&max, event)
			value, err := nip34.ParseStatusEvent(event)
			if err != nil {
				return nil, cursor, err
			}
			if !nip34.IsTrustedMaintainer(latestAnnouncement, value.PubKey) {
				continue
			}
			if _, ok := roots[value.RootEventID]; !ok {
				continue
			}
			old := statuses[value.RootEventID]
			if old == nil || newerOrigin(value.CreatedAt.Unix(), value.EventID, old.CreatedAt.Unix(), old.EventID) {
				statuses[value.RootEventID] = value
			}
		}
	}
	landings := map[string]*LandingObservation{}
	times := map[string]time.Time{}
	origins := map[string][]ObservationOrigin{}
	stateCommit := ""
	if latestState != nil {
		ref := "refs/heads/" + s.Binding.DefaultBranch
		stateCommit = strings.ToLower(strings.TrimSpace(latestState.Refs[ref]))
		if latestState.HEAD != "" && latestState.HEAD != "ref: "+ref {
			return nil, cursor, errors.New("NIP-34 default branch does not match repository HEAD")
		}
		if stateCommit != "" {
			if err := validateLogicalCommit(s.Binding.Name, stateCommit); err != nil {
				return nil, cursor, err
			}
			landings[stateCommit] = &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "nip34", CommitSHA: stateCommit, DefaultBranch: s.Binding.DefaultBranch, DefaultBranchLanded: true, NIP34: &NIP34Landing{StateEventID: latestState.EventID}}
			times[stateCommit] = latestState.CreatedAt
			origins[stateCommit] = append(origins[stateCommit], ObservationOrigin{Source: s.Name, ExternalID: latestState.EventID, Revision: latestState.EventID})
		}
	}
	for rootID, root := range roots {
		sha := ""
		status := statuses[rootID]
		switch root.Kind {
		case nip34.KindPullRequest:
			sha = strings.ToLower(strings.TrimSpace(root.Commit))
		case nip34.KindPatch:
			sha = strings.ToLower(strings.TrimSpace(root.CommitID))
			if sha != stateCommit {
				continue
			}
		}
		if sha == "" {
			continue
		}
		if err := validateLogicalCommit(s.Binding.Name, sha); err != nil {
			return nil, cursor, err
		}
		if status == nil {
			continue
		}
		landing := landings[sha]
		if landing == nil {
			landing = &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "nip34", CommitSHA: sha, DefaultBranch: s.Binding.DefaultBranch}
			landings[sha] = landing
		}
		if landing.NIP34 == nil {
			landing.NIP34 = &NIP34Landing{}
		}
		landing.DefaultBranchLanded = landing.DefaultBranchLanded || sha == stateCommit || root.Kind == nip34.KindPullRequest && status != nil && status.Kind == nip34.KindStatusApplied
		candidateAt, candidateID := root.CreatedAt, root.EventID
		statusID := ""
		if status != nil {
			statusID = status.EventID
			if status.CreatedAt.After(candidateAt) {
				candidateAt, candidateID = status.CreatedAt, status.EventID
			}
		}
		currentID := landing.NIP34.StatusEventID
		if currentID == "" {
			currentID = landing.NIP34.RootEventID
		}
		trustedAssociation := status != nil
		if trustedAssociation && landing.NIP34.AssociationTrusted && (landing.NIP34.Body != root.Content || landing.NIP34.BranchName != root.BranchName) {
			landing.NIP34.AssociationCollision = true
		}
		if landing.NIP34.RootEventID == "" || newerOrigin(candidateAt.Unix(), candidateID, landing.NIP34.ObservedAt.Unix(), currentID) {
			landing.NIP34.RootEventID, landing.NIP34.StatusEventID, landing.NIP34.ObservedAt = rootID, statusID, candidateAt
			landing.NIP34.PullRequest = root.Kind == nip34.KindPullRequest
			landing.NIP34.Merged = landing.NIP34.PullRequest && status != nil && status.Kind == nip34.KindStatusApplied
			if trustedAssociation {
				landing.NIP34.Body = root.Content
				landing.NIP34.BranchName = root.BranchName
				landing.NIP34.AssociationTrusted = true
			}
		}
		if candidateAt.After(times[sha]) {
			times[sha] = candidateAt
		}
		origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: rootID, Revision: rootID})
		if status != nil {
			origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: status.EventID, Revision: status.EventID})
			state, ok := nip34CIState(status.Kind)
			if !ok {
				return nil, cursor, fmt.Errorf("unsupported NIP-34 status kind %d", status.Kind)
			}
			landing.CI = append(landing.CI, CIObservation{Repository: s.Binding.NIP34Coordinate, CommitSHA: sha, Context: NIP34CIContext, Provider: "nip34", ProviderRevision: status.EventID, RevisionTimestamp: status.CreatedAt.UnixNano(), State: state, EvidenceID: status.EventID})
		}
	}
	shas := make([]string, 0, len(landings))
	for sha := range landings {
		shas = append(shas, sha)
	}
	sort.Strings(shas)
	out := make([]Observation, 0, len(shas))
	for _, sha := range shas {
		sortCIObservations(landings[sha].CI)
		if landings[sha].NIP34 != nil {
			landings[sha].NIP34.ObservedAt = times[sha].UTC()
		}
		revision, payload, err := observationRevision(landings[sha])
		if err != nil {
			return nil, cursor, err
		}
		out = append(out, Observation{LogicalKey: LogicalCommitKey(s.Binding.Name, sha), Reference: SourceReference{Binding: s.Binding.Name, ExternalID: string(LogicalCommitKey(s.Binding.Name, sha)), Revision: revision, Digest: revision}, Origins: dedupeOrigins(origins[sha]), ObservedAt: times[sha].UTC(), Payload: payload})
	}
	nextCursor, err := integrationsdk.EncodeCursor(s.cursorGeneration(), max)
	if err != nil {
		return nil, cursor, err
	}
	return out, string(nextCursor), nil
}

func nip34CIState(kind int) (CIState, bool) {
	switch kind {
	case nip34.KindStatusApplied:
		return CISuccess, true
	case nip34.KindStatusOpen:
		return CIRunning, true
	case nip34.KindStatusDraft:
		return CIQueued, true
	case nip34.KindStatusClosed:
		return CICancelled, true
	default:
		return "", false
	}
}

func validateSignedEvent(event *gonostr.Event) error {
	if event == nil || !event.CheckID() || !event.VerifySignature() {
		return errors.New("NIP-34 event ID or signature is invalid")
	}
	return nil
}
func updateNIPCursor(cursor *nip34Cursor, event *gonostr.Event) {
	created := int64(event.CreatedAt)
	id := event.ID.Hex()
	if created > cursor.CreatedAt || (created == cursor.CreatedAt && id > cursor.EventID) {
		cursor.CreatedAt = created
		cursor.EventID = id
	}
}
func cloneSetsIntersect(left, right []string) bool {
	set := map[string]bool{}
	for _, v := range left {
		set[strings.TrimSpace(v)] = true
	}
	for _, v := range right {
		if set[strings.TrimSpace(v)] {
			return true
		}
	}
	return false
}

// ObserveSubscription is the only live-subscription addition required by the
// source. Events still pass the same signed validation before delivery.
func ObserveSubscription(ctx context.Context, client interface {
	SubscribeEach(context.Context, []string, gonostr.Filter, func(*gonostr.Event) error) error
}, relays []string, filter gonostr.Filter, callback func(*gonostr.Event) error) error {
	return client.SubscribeEach(ctx, relays, filter, func(event *gonostr.Event) error {
		if err := validateSignedEvent(event); err != nil {
			return fmt.Errorf("reject malformed NIP-34 subscription event: %w", err)
		}
		return callback(event)
	})
}
