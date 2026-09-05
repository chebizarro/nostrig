package developmentautomation

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	githubapi "github.com/chebizarro/nostrig/internal/github"
	"github.com/chebizarro/nostrig/internal/integrationsdk"
)

type GitHubReader interface {
	ListMergedPullRequests(context.Context, githubapi.RepositoryKey, githubapi.PageOptions) (githubapi.PullRequestPage, error)
	ListDefaultBranchCommits(context.Context, githubapi.RepositoryKey, string, githubapi.PageOptions) (githubapi.CommitPage, error)
	ListCheckRuns(context.Context, githubapi.RepositoryKey, string, githubapi.PageOptions) (githubapi.CheckRunPage, error)
	ListCommitStatuses(context.Context, githubapi.RepositoryKey, string, githubapi.PageOptions) (githubapi.CommitStatusPage, error)
}

type githubCursor struct {
	ETags        map[string]string           `json:"etags,omitempty"`
	Commits      []string                    `json:"commits,omitempty"`
	PullRequests map[string]ForgePullRequest `json:"pull_requests,omitempty"`
}

type GitHubSource struct {
	Name     string
	Binding  RepositoryBinding
	Client   GitHubReader
	MaxPages int
}

var _ integrationsdk.ObservationSource = (*GitHubSource)(nil)

func (s *GitHubSource) cursorGeneration() string {
	if s == nil {
		return integrationsdk.CursorGeneration("github")
	}
	return integrationsdk.CursorGeneration("github", s.Name, s.Binding.Name, s.Binding.ForgeOrigin, s.Binding.ForgeOwner, s.Binding.ForgeRepository, s.Binding.NIP34Coordinate, s.Binding.DefaultBranch)
}

func (s *GitHubSource) Poll(ctx context.Context, cursor integrationsdk.Cursor) (integrationsdk.ObservationBatch, error) {
	observations, next, err := s.Observe(ctx, string(cursor))
	if err != nil {
		return integrationsdk.ObservationBatch{Cursor: cursor}, err
	}
	return integrationsdk.ObservationBatch{Observations: observations, Cursor: integrationsdk.Cursor(next), Unchanged: next == string(cursor)}, nil
}

// Observe is retained for parity with the existing internal source adapters.
func (s *GitHubSource) Observe(ctx context.Context, cursor string) ([]Observation, string, error) {
	if s == nil || s.Client == nil {
		return nil, cursor, errors.New("GitHub observation source is not initialized")
	}
	if strings.TrimSpace(s.Name) == "" || strings.TrimSpace(s.Binding.Name) == "" {
		return nil, cursor, errors.New("GitHub source binding is required")
	}
	state := githubCursor{ETags: map[string]string{}}
	if strings.TrimSpace(cursor) != "" {
		if err := integrationsdk.DecodeCursor(integrationsdk.Cursor(cursor), s.cursorGeneration(), &state); err != nil {
			if errors.Is(err, integrationsdk.ErrStaleGeneration) {
				return nil, cursor, err
			}
			return nil, cursor, errors.New("invalid GitHub source cursor")
		}
		if state.ETags == nil {
			state.ETags = map[string]string{}
		}
		if state.PullRequests == nil {
			state.PullRequests = map[string]ForgePullRequest{}
		}
	}
	next := githubCursor{ETags: map[string]string{}, PullRequests: map[string]ForgePullRequest{}}
	for key, value := range state.ETags {
		next.ETags[key] = value
	}
	maxPages := s.MaxPages
	if maxPages <= 0 {
		maxPages = defaultForgeMaxPages
	}
	key := githubapi.RepositoryKey{Owner: s.Binding.ForgeOwner, Repo: s.Binding.ForgeRepository}
	landings := map[string]*LandingObservation{}
	for _, sha := range state.Commits {
		if validateLogicalCommit(s.Binding.Name, sha) == nil {
			landing := &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "github", CommitSHA: sha, DefaultBranch: s.Binding.DefaultBranch}
			if prior, ok := state.PullRequests[sha]; ok {
				copy := prior
				landing.PullRequest = &copy
			}
			landings[sha] = landing
		}
	}
	observed := map[string]time.Time{}
	origins := map[string][]ObservationOrigin{}
	ciByCommit := map[string][]CIObservation{}
	seenPullRequests := map[string]bool{}
	pullsChanged := true

	for page, count := 1, 0; page > 0; count++ {
		if count >= maxPages {
			return nil, cursor, errors.New("GitHub merged pull request pagination limit exceeded")
		}
		tag := "pulls:" + strconv.Itoa(page)
		result, err := s.Client.ListMergedPullRequests(ctx, key, githubapi.PageOptions{Page: page, Limit: githubapi.MaximumPageLimit, ETag: state.ETags[tag]})
		if err != nil {
			return nil, cursor, err
		}
		if result.ETag != "" {
			next.ETags[tag] = result.ETag
		}
		if result.NotModified {
			pullsChanged = false
			for sha, prior := range state.PullRequests {
				next.PullRequests[sha] = prior
			}
			break
		}
		for _, pr := range result.PullRequests {
			sha := strings.ToLower(strings.TrimSpace(pr.MergeCommitSHA))
			if err := validateLogicalCommit(s.Binding.Name, sha); err != nil {
				return nil, cursor, fmt.Errorf("invalid GitHub merged PR %d: %w", pr.Number, err)
			}
			landing := landings[sha]
			if landing == nil {
				landing = &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "github", CommitSHA: sha, DefaultBranch: s.Binding.DefaultBranch}
				landings[sha] = landing
			}
			candidate := ForgePullRequest{Number: pr.Number, Provider: "github", Title: pr.Title, Body: pr.Body, BaseBranch: pr.Base.Ref, HeadBranch: pr.Head.Ref, Merged: pr.MergedAt != nil, URL: pr.HTMLURL, UpdatedAt: pr.UpdatedAt.UTC()}
			if pr.MergedAt != nil {
				candidate.MergedAt = pr.MergedAt.UTC()
			}
			if landing.PullRequest == nil || landing.PullRequest.Deleted || candidate.UpdatedAt.After(landing.PullRequest.UpdatedAt) {
				landing.PullRequest = &candidate
			}
			seenPullRequests[sha] = true
			next.PullRequests[sha] = candidate
			if pr.UpdatedAt.After(observed[sha]) {
				observed[sha] = pr.UpdatedAt.UTC()
			}
			revision, _, err := observationRevision(pr)
			if err != nil {
				return nil, cursor, err
			}
			origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: string(LogicalMergeKey(s.Binding.Name, pr.Number, sha)), Revision: revision})
		}
		page = result.NextPage
	}
	if pullsChanged {
		for sha, prior := range state.PullRequests {
			if seenPullRequests[sha] {
				continue
			}
			landing := landings[sha]
			if landing == nil {
				landing = &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "github", CommitSHA: sha, DefaultBranch: s.Binding.DefaultBranch}
				landings[sha] = landing
			}
			tombstone := prior
			tombstone.Deleted = true
			tombstone.Merged = false
			landing.PullRequest = &tombstone
			revision, _, err := observationRevision(tombstone)
			if err != nil {
				return nil, cursor, err
			}
			origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: string(LogicalMergeKey(s.Binding.Name, prior.Number, sha)), Revision: revision})
		}
	}

	for page, count := 1, 0; page > 0; count++ {
		if count >= maxPages {
			return nil, cursor, errors.New("GitHub commit pagination limit exceeded")
		}
		tag := "commits:" + strconv.Itoa(page)
		result, err := s.Client.ListDefaultBranchCommits(ctx, key, s.Binding.DefaultBranch, githubapi.PageOptions{Page: page, Limit: githubapi.MaximumPageLimit, ETag: state.ETags[tag]})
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
				landings[sha] = &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "github", CommitSHA: sha, DefaultBranch: s.Binding.DefaultBranch}
			}
			landing := landings[sha]
			landing.DefaultBranchLanded = true
			landing.CommitMessage = commit.Commit.Message
			at := commit.Commit.Committer.Date
			if at.IsZero() {
				at = commit.Commit.Author.Date
			}
			if at.After(observed[sha]) {
				observed[sha] = at.UTC()
			}
			revision, _, err := observationRevision(commit)
			if err != nil {
				return nil, cursor, err
			}
			origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: "commit:" + sha, Revision: revision})
		}
		page = result.NextPage
	}

	for sha, landing := range landings {
		statusMap := map[string]ForgeCommitStatus{}
		if err := s.readGitHubChecks(ctx, key, sha, state, &next, observed, origins, ciByCommit, statusMap); err != nil {
			return nil, cursor, err
		}
		if err := s.readGitHubStatuses(ctx, key, sha, state, &next, observed, origins, ciByCommit, statusMap); err != nil {
			return nil, cursor, err
		}
		landing.Statuses = make([]ForgeCommitStatus, 0, len(statusMap))
		for _, status := range statusMap {
			landing.Statuses = append(landing.Statuses, status)
		}
		sort.Slice(landing.Statuses, func(i, j int) bool {
			if landing.Statuses[i].Context != landing.Statuses[j].Context {
				return landing.Statuses[i].Context < landing.Statuses[j].Context
			}
			return landing.Statuses[i].ID < landing.Statuses[j].ID
		})
		ciByKey := make(map[string]CIObservation, len(ciByCommit[sha]))
		for _, value := range ciByCommit[sha] {
			ciByKey[ciObservationCanonicalKey(value)] = value
		}
		for _, value := range ciByKey {
			landing.CI = append(landing.CI, value)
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

func (s *GitHubSource) readGitHubChecks(ctx context.Context, key githubapi.RepositoryKey, sha string, state githubCursor, next *githubCursor, observed map[string]time.Time, origins map[string][]ObservationOrigin, ci map[string][]CIObservation, statuses map[string]ForgeCommitStatus) error {
	maxPages := s.MaxPages
	if maxPages <= 0 {
		maxPages = defaultForgeMaxPages
	}
	for page, count := 1, 0; page > 0; count++ {
		if count >= maxPages {
			return errors.New("GitHub check-run pagination limit exceeded")
		}
		tag := "checks:" + sha + ":" + strconv.Itoa(page)
		result, err := s.Client.ListCheckRuns(ctx, key, sha, githubapi.PageOptions{Page: page, Limit: githubapi.MaximumPageLimit, ETag: state.ETags[tag]})
		if err != nil {
			return err
		}
		if result.ETag != "" {
			next.ETags[tag] = result.ETag
		}
		if result.NotModified {
			break
		}
		for _, check := range result.CheckRuns {
			if head := strings.ToLower(strings.TrimSpace(check.HeadSHA)); head != "" && head != sha {
				return errors.New("GitHub check-run commit identity mismatch")
			}
			state, include := normalizeGitHubCheckRun(check.Status, check.Conclusion)
			at := checkTime(check)
			if include {
				id := strconv.FormatInt(check.ID, 10)
				ci[sha] = append(ci[sha], CIObservation{Repository: s.Binding.NIP34Coordinate, CommitSHA: sha, Context: check.Name, Provider: "github", ProviderRevision: "check-run:" + id, RevisionTimestamp: at.UnixNano(), State: state, EvidenceID: id, TargetURL: check.DetailsURL})
				statuses["check\x00"+check.Name+"\x00"+id] = ForgeCommitStatus{ID: check.ID, State: string(state), Context: check.Name, TargetURL: check.DetailsURL, UpdatedAt: at}
			}
			revision, _, err := observationRevision(check)
			if err != nil {
				return err
			}
			origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: "check-run:" + sha + ":" + strconv.FormatInt(check.ID, 10), Revision: revision})
			if at.After(observed[sha]) {
				observed[sha] = at
			}
		}
		page = result.NextPage
	}
	return nil
}

func (s *GitHubSource) readGitHubStatuses(ctx context.Context, key githubapi.RepositoryKey, sha string, state githubCursor, next *githubCursor, observed map[string]time.Time, origins map[string][]ObservationOrigin, ci map[string][]CIObservation, statuses map[string]ForgeCommitStatus) error {
	maxPages := s.MaxPages
	if maxPages <= 0 {
		maxPages = defaultForgeMaxPages
	}
	for page, count := 1, 0; page > 0; count++ {
		if count >= maxPages {
			return errors.New("GitHub commit-status pagination limit exceeded")
		}
		tag := "statuses:" + sha + ":" + strconv.Itoa(page)
		result, err := s.Client.ListCommitStatuses(ctx, key, sha, githubapi.PageOptions{Page: page, Limit: githubapi.MaximumPageLimit, ETag: state.ETags[tag]})
		if err != nil {
			return err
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
			at := status.UpdatedAt
			if at.IsZero() {
				at = status.CreatedAt
			}
			state, ok := normalizeCIState(status.State)
			if !ok {
				state = CIQueued
			}
			id := strconv.FormatInt(status.ID, 10)
			ci[sha] = append(ci[sha], CIObservation{Repository: s.Binding.NIP34Coordinate, CommitSHA: sha, Context: status.Context, Provider: "github", ProviderRevision: "status:" + id, RevisionTimestamp: at.UnixNano(), State: state, EvidenceID: id, Description: status.Description, TargetURL: status.TargetURL})
			statuses["status\x00"+status.Context+"\x00"+id] = ForgeCommitStatus{ID: status.ID, State: status.State, Context: status.Context, Description: status.Description, TargetURL: status.TargetURL, UpdatedAt: at.UTC()}
			revision, _, err := observationRevision(status)
			if err != nil {
				return err
			}
			origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: "status:" + sha + ":" + id, Revision: revision})
			if at.After(observed[sha]) {
				observed[sha] = at.UTC()
			}
		}
		page = result.NextPage
	}
	return nil
}

func checkTime(check githubapi.CheckRun) time.Time {
	if check.CompletedAt != nil {
		return check.CompletedAt.UTC()
	}
	if check.StartedAt != nil {
		return check.StartedAt.UTC()
	}
	return time.Unix(0, 0).UTC()
}

// normalizeGitHubCheckRun maps GitHub's check-run state into the closed CI
// vocabulary. Neutral and skipped completed checks are deliberately excluded;
// if explicitly configured as required, their absence keeps the aggregate
// incomplete rather than treating them as success.
func normalizeGitHubCheckRun(status, conclusion string) (CIState, bool) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "queued", "requested", "waiting", "pending":
		return CIQueued, true
	case "in_progress":
		return CIRunning, true
	case "completed":
		switch strings.ToLower(strings.TrimSpace(conclusion)) {
		case "success":
			return CISuccess, true
		case "failure", "timed_out", "action_required", "startup_failure":
			return CIFailure, true
		case "cancelled", "canceled":
			return CICancelled, true
		case "neutral", "skipped":
			return "", false
		default:
			return CIQueued, true
		}
	default:
		return CIQueued, true
	}
}
