package developmentautomation

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/gitea"
	"github.com/chebizarro/nostrig/internal/integrationsdk"
)

const defaultForgeMaxPages = 20

type GiteaReader interface {
	ListMergedPullRequests(context.Context, gitea.RepositoryKey, gitea.PageOptions) (gitea.PullRequestPage, error)
	ListDefaultBranchCommits(context.Context, gitea.RepositoryKey, string, gitea.PageOptions) (gitea.CommitPage, error)
	ListCommitStatuses(context.Context, gitea.RepositoryKey, string, gitea.PageOptions) (gitea.CommitStatusPage, error)
}

type LandingObservation struct {
	RepositoryBinding   string              `json:"repository_binding"`
	Repository          string              `json:"repository"`
	Provider            string              `json:"provider"`
	CommitSHA           string              `json:"commit_sha"`
	DefaultBranch       string              `json:"default_branch"`
	DefaultBranchLanded bool                `json:"default_branch_landed"`
	CommitMessage       string              `json:"commit_message,omitempty"`
	PullRequest         *ForgePullRequest   `json:"pull_request,omitempty"`
	Statuses            []ForgeCommitStatus `json:"statuses,omitempty"`
	CI                  []CIObservation     `json:"ci,omitempty"`
	NIP34               *NIP34Landing       `json:"nip34,omitempty"`
}
type ForgePullRequest struct {
	Number     int64     `json:"number"`
	Provider   string    `json:"provider,omitempty"`
	Deleted    bool      `json:"deleted,omitempty"`
	Title      string    `json:"title"`
	Body       string    `json:"body,omitempty"`
	BaseBranch string    `json:"base_branch,omitempty"`
	HeadBranch string    `json:"head_branch,omitempty"`
	Merged     bool      `json:"merged"`
	URL        string    `json:"url"`
	MergedAt   time.Time `json:"merged_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}
type ForgeCommitStatus struct {
	ID          int64     `json:"id"`
	State       string    `json:"state"`
	Context     string    `json:"context"`
	Description string    `json:"description"`
	TargetURL   string    `json:"target_url"`
	UpdatedAt   time.Time `json:"updated_at"`
}
type NIP34Landing struct {
	RootEventID          string    `json:"root_event_id,omitempty"`
	StatusEventID        string    `json:"status_event_id,omitempty"`
	StateEventID         string    `json:"state_event_id,omitempty"`
	ObservedAt           time.Time `json:"observed_at,omitempty"`
	Body                 string    `json:"body,omitempty"`
	Merged               bool      `json:"merged"`
	PullRequest          bool      `json:"pull_request"`
	BranchName           string    `json:"branch_name,omitempty"`
	AssociationTrusted   bool      `json:"association_trusted,omitempty"`
	AssociationCollision bool      `json:"association_collision,omitempty"`
}

type giteaCursor struct {
	ETags   map[string]string `json:"etags,omitempty"`
	Commits []string          `json:"commits,omitempty"`
}

type GiteaSource struct {
	Name     string
	Binding  RepositoryBinding
	Client   GiteaReader
	MaxPages int
}

var _ integrationsdk.ObservationSource = (*GiteaSource)(nil)

func (s *GiteaSource) cursorGeneration() string {
	if s == nil {
		return integrationsdk.CursorGeneration("gitea")
	}
	return integrationsdk.CursorGeneration("gitea", s.Name, s.Binding.Name, s.Binding.ForgeOrigin, s.Binding.ForgeOwner, s.Binding.ForgeRepository, s.Binding.NIP34Coordinate, s.Binding.DefaultBranch)
}

// Poll implements the integrationsdk ObservationSource contract. Observe is
// retained below as the compatibility surface used by existing callers.
func (s *GiteaSource) Poll(ctx context.Context, cursor integrationsdk.Cursor) (integrationsdk.ObservationBatch, error) {
	observations, next, err := s.Observe(ctx, string(cursor))
	if err != nil {
		return integrationsdk.ObservationBatch{Cursor: cursor}, err
	}
	return integrationsdk.ObservationBatch{Observations: observations, Cursor: integrationsdk.Cursor(next), Unchanged: next == string(cursor)}, nil
}

func forgeStatusTieKey(status ForgeCommitStatus) string {
	return framedDigest(status.State, status.Context, status.Description, status.TargetURL, status.UpdatedAt.UTC().Format(time.RFC3339Nano))
}

func (s *GiteaSource) Observe(ctx context.Context, cursor string) ([]Observation, string, error) {
	if s == nil || s.Client == nil {
		return nil, cursor, errors.New("Gitea observation source is not initialized")
	}
	if strings.TrimSpace(s.Name) == "" || strings.TrimSpace(s.Binding.Name) == "" {
		return nil, cursor, errors.New("Gitea source binding is required")
	}
	state := giteaCursor{ETags: map[string]string{}}
	if strings.TrimSpace(cursor) != "" {
		if err := integrationsdk.DecodeCursor(integrationsdk.Cursor(cursor), s.cursorGeneration(), &state); err != nil {
			if errors.Is(err, integrationsdk.ErrStaleGeneration) {
				return nil, cursor, err
			}
			return nil, cursor, errors.New("invalid Gitea source cursor")
		}
		if state.ETags == nil {
			state.ETags = map[string]string{}
		}
	}
	next := giteaCursor{ETags: map[string]string{}}
	for k, v := range state.ETags {
		next.ETags[k] = v
	}
	maxPages := s.MaxPages
	if maxPages <= 0 {
		maxPages = defaultForgeMaxPages
	}
	key := gitea.RepositoryKey{Owner: s.Binding.ForgeOwner, Repo: s.Binding.ForgeRepository}
	landings := map[string]*LandingObservation{}
	for _, sha := range state.Commits {
		if validateLogicalCommit(s.Binding.Name, sha) == nil {
			landings[sha] = &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "gitea", CommitSHA: sha, DefaultBranch: s.Binding.DefaultBranch}
		}
	}
	observed := map[string]time.Time{}
	origins := map[string][]ObservationOrigin{}
	ciByCommit := map[string][]CIObservation{}

	for page, count := 1, 0; page > 0; count++ {
		if count >= maxPages {
			return nil, cursor, errors.New("Gitea merged pull request pagination limit exceeded")
		}
		tag := "pulls:" + strconv.Itoa(page)
		result, err := s.Client.ListMergedPullRequests(ctx, key, gitea.PageOptions{Page: page, Limit: gitea.MaximumPageLimit, ETag: state.ETags[tag]})
		if err != nil {
			return nil, cursor, err
		}
		if result.ETag != "" {
			next.ETags[tag] = result.ETag
		}
		if result.NotModified {
			break
		}
		for _, pr := range result.PullRequests {
			sha := strings.ToLower(strings.TrimSpace(pr.MergeCommitSHA))
			if err := validateLogicalCommit(s.Binding.Name, sha); err != nil {
				return nil, cursor, fmt.Errorf("invalid Gitea merged PR %d: %w", pr.Number, err)
			}
			landing := landings[sha]
			if landing == nil {
				landing = &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "gitea", CommitSHA: sha, DefaultBranch: s.Binding.DefaultBranch}
				landings[sha] = landing
			}
			candidate := ForgePullRequest{Number: pr.Number, Provider: "gitea", Title: pr.Title, Body: pr.Body, BaseBranch: pr.Base.Ref, HeadBranch: pr.Head.Ref, Merged: pr.Merged, URL: pr.HTMLURL, UpdatedAt: pr.UpdatedAt}
			if pr.MergedAt != nil {
				candidate.MergedAt = pr.MergedAt.UTC()
			}
			if landing.PullRequest == nil || candidate.UpdatedAt.After(landing.PullRequest.UpdatedAt) {
				landing.PullRequest = &candidate
			}
			if pr.UpdatedAt.After(observed[sha]) {
				observed[sha] = pr.UpdatedAt.UTC()
			}
			originRevision, _, err := observationRevision(pr)
			if err != nil {
				return nil, cursor, err
			}
			origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: string(LogicalMergeKey(s.Binding.Name, pr.Number, sha)), Revision: originRevision})
		}
		page = result.NextPage
	}

	for page, count := 1, 0; page > 0; count++ {
		if count >= maxPages {
			return nil, cursor, errors.New("Gitea commit pagination limit exceeded")
		}
		tag := "commits:" + strconv.Itoa(page)
		result, err := s.Client.ListDefaultBranchCommits(ctx, key, s.Binding.DefaultBranch, gitea.PageOptions{Page: page, Limit: gitea.MaximumPageLimit, ETag: state.ETags[tag]})
		if err != nil {
			return nil, cursor, err
		}
		if result.ETag != "" {
			next.ETags[tag] = result.ETag
		}
		if result.NotModified {
			break
		}
		for _, commit := range result.Commits {
			sha := strings.ToLower(strings.TrimSpace(commit.SHA))
			if err := validateLogicalCommit(s.Binding.Name, sha); err != nil {
				return nil, cursor, err
			}
			if landings[sha] == nil {
				landings[sha] = &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "gitea", CommitSHA: sha, DefaultBranch: s.Binding.DefaultBranch}
			}
			landings[sha].DefaultBranchLanded = true
			landings[sha].CommitMessage = commit.Commit.Message
			at := commit.CreatedAt
			if at.IsZero() {
				at = commit.Commit.Committer.Date
			}
			if at.IsZero() {
				at = commit.Commit.Author.Date
			}
			if at.After(observed[sha]) {
				observed[sha] = at.UTC()
			}
			originRevision, _, err := observationRevision(commit)
			if err != nil {
				return nil, cursor, err
			}
			origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: "commit:" + sha, Revision: originRevision})
		}
		page = result.NextPage
	}

	for sha, landing := range landings {
		statusMap := map[string]ForgeCommitStatus{}
		for page, count := 1, 0; page > 0; count++ {
			if count >= maxPages {
				return nil, cursor, errors.New("Gitea status pagination limit exceeded")
			}
			tag := "statuses:" + sha + ":" + strconv.Itoa(page)
			result, err := s.Client.ListCommitStatuses(ctx, key, sha, gitea.PageOptions{Page: page, Limit: gitea.MaximumPageLimit, ETag: state.ETags[tag]})
			if err != nil {
				return nil, cursor, err
			}
			if result.ETag != "" {
				next.ETags[tag] = result.ETag
			}
			if result.NotModified {
				break
			}
			for _, status := range result.Statuses {
				if integrationsdk.IsManifestStatusEcho(status.Context, status.Description) {
					continue
				}
				updatedAt := status.UpdatedAt
				if updatedAt.IsZero() {
					updatedAt = status.CreatedAt
				}
				candidate := ForgeCommitStatus{ID: status.ID, State: status.State, Context: status.Context, Description: status.Description, TargetURL: status.TargetURL, UpdatedAt: updatedAt.UTC()}
				state, ok := normalizeCIState(status.State)
				if !ok {
					state = CIQueued
				}
				ciByCommit[sha] = append(ciByCommit[sha], CIObservation{Repository: s.Binding.NIP34Coordinate, CommitSHA: sha, Context: status.Context, Provider: "gitea", ProviderRevision: strconv.FormatInt(status.ID, 10), RevisionTimestamp: updatedAt.UnixNano(), State: state, EvidenceID: strconv.FormatInt(status.ID, 10)})
				statusKey := status.Context + "\x00" + strconv.FormatInt(status.ID, 10)
				if old, ok := statusMap[statusKey]; !ok || candidate.UpdatedAt.After(old.UpdatedAt) || candidate.UpdatedAt.Equal(old.UpdatedAt) && forgeStatusTieKey(candidate) > forgeStatusTieKey(old) {
					statusMap[statusKey] = candidate
				}
				originRevision, _, err := observationRevision(status)
				if err != nil {
					return nil, cursor, err
				}
				origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: "status:" + sha + ":" + strconv.FormatInt(status.ID, 10), Revision: originRevision})
				if updatedAt.After(observed[sha]) {
					observed[sha] = updatedAt.UTC()
				}
			}
			page = result.NextPage
		}
		statuses := make([]ForgeCommitStatus, 0, len(statusMap))
		for _, status := range statusMap {
			statuses = append(statuses, status)
		}
		sort.Slice(statuses, func(i, j int) bool {
			if statuses[i].Context != statuses[j].Context {
				return statuses[i].Context < statuses[j].Context
			}
			return statuses[i].ID < statuses[j].ID
		})
		landing.Statuses = statuses
		ciByKey := make(map[string]CIObservation, len(ciByCommit[sha]))
		for _, observation := range ciByCommit[sha] {
			ciByKey[ciObservationCanonicalKey(observation)] = observation
		}
		for _, observation := range ciByKey {
			landing.CI = append(landing.CI, observation)
		}
	}

	shas := make([]string, 0, len(landings))
	for sha := range landings {
		shas = append(shas, sha)
	}
	sort.Strings(shas)
	next.Commits = append([]string(nil), shas...)
	out := make([]Observation, 0, len(shas))
	for _, sha := range shas {
		sortCIObservations(landings[sha].CI)
		revision, payload, err := observationRevision(landings[sha])
		if err != nil {
			return nil, cursor, err
		}
		at := observed[sha]
		if at.IsZero() {
			at = time.Unix(0, 0).UTC()
		}
		out = append(out, Observation{LogicalKey: LogicalCommitKey(s.Binding.Name, sha), Reference: SourceReference{Binding: s.Binding.Name, ExternalID: string(LogicalCommitKey(s.Binding.Name, sha)), Revision: revision, Digest: revision}, Origins: dedupeOrigins(origins[sha]), ObservedAt: at, Payload: payload})
	}
	nextCursor, err := integrationsdk.EncodeCursor(s.cursorGeneration(), next)
	if err != nil {
		return nil, cursor, err
	}
	return out, string(nextCursor), nil
}

func dedupeOrigins(values []ObservationOrigin) []ObservationOrigin {
	seen := map[string]bool{}
	out := values[:0]
	for _, v := range values {
		k := v.Source + "\x00" + v.ExternalID + "\x00" + v.Revision
		if !seen[k] {
			seen[k] = true
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Source != out[j].Source {
			return out[i].Source < out[j].Source
		}
		if out[i].ExternalID != out[j].ExternalID {
			return out[i].ExternalID < out[j].ExternalID
		}
		return out[i].Revision < out[j].Revision
	})
	return out
}
