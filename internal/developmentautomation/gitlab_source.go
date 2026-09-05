package developmentautomation

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	gitlabapi "github.com/chebizarro/nostrig/internal/gitlab"
	"github.com/chebizarro/nostrig/internal/integrationsdk"
)

type GitLabReader interface {
	ListMergedMergeRequests(context.Context, gitlabapi.RepositoryKey, gitlabapi.PageOptions) (gitlabapi.MergeRequestPage, error)
	ListDefaultBranchCommits(context.Context, gitlabapi.RepositoryKey, string, gitlabapi.PageOptions) (gitlabapi.CommitPage, error)
	ListPipelines(context.Context, gitlabapi.RepositoryKey, string, gitlabapi.PageOptions) (gitlabapi.PipelinePage, error)
	ListPipelineJobs(context.Context, gitlabapi.RepositoryKey, int64, gitlabapi.PageOptions) (gitlabapi.JobPage, error)
}

type gitlabCursor struct {
	ETags         map[string]string           `json:"etags,omitempty"`
	Commits       []string                    `json:"commits,omitempty"`
	MergeRequests map[string]ForgePullRequest `json:"merge_requests,omitempty"`
}

type GitLabSource struct {
	Name     string
	Binding  RepositoryBinding
	Client   GitLabReader
	MaxPages int
}

var _ integrationsdk.ObservationSource = (*GitLabSource)(nil)

func (s *GitLabSource) cursorGeneration() string {
	if s == nil {
		return integrationsdk.CursorGeneration("gitlab")
	}
	return integrationsdk.CursorGeneration("gitlab", s.Name, s.Binding.Name, s.Binding.ForgeOrigin, s.Binding.ForgeOwner, s.Binding.ForgeRepository, s.Binding.NIP34Coordinate, s.Binding.DefaultBranch)
}
func (s *GitLabSource) Poll(ctx context.Context, cursor integrationsdk.Cursor) (integrationsdk.ObservationBatch, error) {
	observations, next, err := s.Observe(ctx, string(cursor))
	if err != nil {
		return integrationsdk.ObservationBatch{Cursor: cursor}, err
	}
	return integrationsdk.ObservationBatch{Observations: observations, Cursor: integrationsdk.Cursor(next), Unchanged: next == string(cursor)}, nil
}

func (s *GitLabSource) Observe(ctx context.Context, cursor string) ([]Observation, string, error) {
	if s == nil || s.Client == nil {
		return nil, cursor, errors.New("GitLab observation source is not initialized")
	}
	if strings.TrimSpace(s.Name) == "" || strings.TrimSpace(s.Binding.Name) == "" {
		return nil, cursor, errors.New("GitLab source binding is required")
	}
	state := gitlabCursor{ETags: map[string]string{}, MergeRequests: map[string]ForgePullRequest{}}
	if strings.TrimSpace(cursor) != "" {
		if err := integrationsdk.DecodeCursor(integrationsdk.Cursor(cursor), s.cursorGeneration(), &state); err != nil {
			if errors.Is(err, integrationsdk.ErrStaleGeneration) {
				return nil, cursor, err
			}
			return nil, cursor, errors.New("invalid GitLab source cursor")
		}
		if state.ETags == nil {
			state.ETags = map[string]string{}
		}
		if state.MergeRequests == nil {
			state.MergeRequests = map[string]ForgePullRequest{}
		}
	}
	next := gitlabCursor{ETags: map[string]string{}, MergeRequests: map[string]ForgePullRequest{}}
	for k, v := range state.ETags {
		next.ETags[k] = v
	}
	maxPages := s.MaxPages
	if maxPages <= 0 {
		maxPages = defaultForgeMaxPages
	}
	key := gitlabapi.RepositoryKey{Project: strings.Trim(strings.TrimSpace(s.Binding.ForgeOwner)+"/"+strings.TrimSpace(s.Binding.ForgeRepository), "/")}
	landings := map[string]*LandingObservation{}
	for _, sha := range state.Commits {
		if validateLogicalCommit(s.Binding.Name, sha) == nil {
			landing := &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "gitlab", CommitSHA: sha, DefaultBranch: s.Binding.DefaultBranch}
			if prior, ok := state.MergeRequests[sha]; ok {
				copy := prior
				landing.PullRequest = &copy
			}
			landings[sha] = landing
		}
	}
	observed := map[string]time.Time{}
	origins := map[string][]ObservationOrigin{}
	ciByCommit := map[string][]CIObservation{}
	seenMRs := map[string]bool{}
	mrsChanged := true
	cursorToken := ""
	for count := 0; ; count++ {
		if count >= maxPages {
			return nil, cursor, errors.New("GitLab merged merge request pagination limit exceeded")
		}
		tag := gitlabPageTag("mrs", cursorToken)
		result, err := s.Client.ListMergedMergeRequests(ctx, key, gitlabapi.PageOptions{Cursor: cursorToken, Limit: gitlabapi.MaximumPageLimit, ETag: state.ETags[tag]})
		if err != nil {
			return nil, cursor, err
		}
		if result.ETag != "" {
			next.ETags[tag] = result.ETag
		}
		if result.NotModified {
			mrsChanged = false
			for sha, prior := range state.MergeRequests {
				next.MergeRequests[sha] = prior
			}
			break
		}
		for _, mr := range result.MergeRequests {
			sha := strings.ToLower(strings.TrimSpace(mr.MergeCommitSHA))
			if err := validateLogicalCommit(s.Binding.Name, sha); err != nil {
				return nil, cursor, fmt.Errorf("invalid GitLab merged MR %d: %w", mr.IID, err)
			}
			landing := landings[sha]
			if landing == nil {
				landing = &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "gitlab", CommitSHA: sha, DefaultBranch: s.Binding.DefaultBranch}
				landings[sha] = landing
			}
			candidate := ForgePullRequest{Number: mr.IID, Provider: "gitlab", Title: mr.Title, Body: mr.Description, BaseBranch: mr.TargetBranch, HeadBranch: mr.SourceBranch, Merged: mr.MergedAt != nil, URL: mr.WebURL, UpdatedAt: mr.UpdatedAt.UTC()}
			if mr.MergedAt != nil {
				candidate.MergedAt = mr.MergedAt.UTC()
			}
			if landing.PullRequest == nil || landing.PullRequest.Deleted || candidate.UpdatedAt.After(landing.PullRequest.UpdatedAt) {
				landing.PullRequest = &candidate
			}
			seenMRs[sha] = true
			next.MergeRequests[sha] = candidate
			if mr.UpdatedAt.After(observed[sha]) {
				observed[sha] = mr.UpdatedAt.UTC()
			}
			revision, _, err := observationRevision(mr)
			if err != nil {
				return nil, cursor, err
			}
			origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: string(LogicalMergeKey(s.Binding.Name, mr.IID, sha)), Revision: revision})
		}
		if result.NextCursor == "" {
			break
		}
		cursorToken = result.NextCursor
	}
	if mrsChanged {
		for sha, prior := range state.MergeRequests {
			if seenMRs[sha] {
				continue
			}
			landing := landings[sha]
			if landing == nil {
				landing = &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "gitlab", CommitSHA: sha, DefaultBranch: s.Binding.DefaultBranch}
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
	cursorToken = ""
	for count := 0; ; count++ {
		if count >= maxPages {
			return nil, cursor, errors.New("GitLab commit pagination limit exceeded")
		}
		tag := gitlabPageTag("commits", cursorToken)
		result, err := s.Client.ListDefaultBranchCommits(ctx, key, s.Binding.DefaultBranch, gitlabapi.PageOptions{Cursor: cursorToken, Limit: gitlabapi.MaximumPageLimit, ETag: state.ETags[tag]})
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
			sha := strings.ToLower(strings.TrimSpace(commit.ID))
			if err := validateLogicalCommit(s.Binding.Name, sha); err != nil {
				return nil, cursor, err
			}
			if landings[sha] == nil {
				landings[sha] = &LandingObservation{RepositoryBinding: s.Binding.Name, Repository: s.Binding.NIP34Coordinate, Provider: "gitlab", CommitSHA: sha, DefaultBranch: s.Binding.DefaultBranch}
			}
			landing := landings[sha]
			landing.DefaultBranchLanded = true
			landing.CommitMessage = commit.Message
			at := commit.CommittedDate
			if at.IsZero() {
				at = commit.AuthoredDate
			}
			if at.IsZero() {
				at = commit.CreatedAt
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
		if result.NextCursor == "" {
			break
		}
		cursorToken = result.NextCursor
	}
	for sha, landing := range landings {
		statusMap := map[string]ForgeCommitStatus{}
		if err := s.readGitLabCI(ctx, key, sha, state, &next, observed, origins, ciByCommit, statusMap); err != nil {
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

func gitlabPageTag(prefix, cursor string) string {
	if cursor == "" {
		return prefix + ":first"
	}
	return prefix + ":" + cursor
}

func (s *GitLabSource) readGitLabCI(ctx context.Context, key gitlabapi.RepositoryKey, sha string, state gitlabCursor, next *gitlabCursor, observed map[string]time.Time, origins map[string][]ObservationOrigin, ci map[string][]CIObservation, statuses map[string]ForgeCommitStatus) error {
	maxPages := s.MaxPages
	if maxPages <= 0 {
		maxPages = defaultForgeMaxPages
	}
	cursorToken := ""
	for count := 0; ; count++ {
		if count >= maxPages {
			return errors.New("GitLab pipeline pagination limit exceeded")
		}
		tag := gitlabPageTag("pipelines:"+sha, cursorToken)
		result, err := s.Client.ListPipelines(ctx, key, sha, gitlabapi.PageOptions{Cursor: cursorToken, Limit: gitlabapi.MaximumPageLimit, ETag: state.ETags[tag]})
		if err != nil {
			return err
		}
		if result.ETag != "" {
			next.ETags[tag] = result.ETag
		}
		if result.NotModified {
			break
		}
		for _, pipeline := range result.Pipelines {
			if strings.TrimSpace(pipeline.Name) == integrationsdk.ManifestStatusContext {
				continue
			}
			if head := strings.ToLower(strings.TrimSpace(pipeline.SHA)); head != "" && head != sha {
				return errors.New("GitLab pipeline commit identity mismatch")
			}
			at := pipeline.UpdatedAt
			if at.IsZero() {
				at = pipeline.CreatedAt
			}
			mapped, include := normalizeGitLabCI(pipeline.Status)
			id := strconv.FormatInt(pipeline.ID, 10)
			if include && strings.TrimSpace(pipeline.Name) != "" {
				ci[sha] = append(ci[sha], CIObservation{Repository: s.Binding.NIP34Coordinate, CommitSHA: sha, Context: pipeline.Name, Provider: "gitlab", ProviderRevision: "pipeline:" + id, RevisionTimestamp: at.UnixNano(), State: mapped, EvidenceID: id, TargetURL: pipeline.WebURL})
				statuses["pipeline\x00"+pipeline.Name+"\x00"+id] = ForgeCommitStatus{ID: pipeline.ID, State: string(mapped), Context: pipeline.Name, TargetURL: pipeline.WebURL, UpdatedAt: at.UTC()}
			}
			revision, _, err := observationRevision(pipeline)
			if err != nil {
				return err
			}
			origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: "pipeline:" + sha + ":" + id, Revision: revision})
			if at.After(observed[sha]) {
				observed[sha] = at.UTC()
			}
			if err := s.readGitLabJobs(ctx, key, sha, pipeline, state, next, observed, origins, ci, statuses); err != nil {
				return err
			}
		}
		if result.NextCursor == "" {
			break
		}
		cursorToken = result.NextCursor
	}
	return nil
}

func (s *GitLabSource) readGitLabJobs(ctx context.Context, key gitlabapi.RepositoryKey, sha string, pipeline gitlabapi.Pipeline, state gitlabCursor, next *gitlabCursor, observed map[string]time.Time, origins map[string][]ObservationOrigin, ci map[string][]CIObservation, statuses map[string]ForgeCommitStatus) error {
	maxPages := s.MaxPages
	if maxPages <= 0 {
		maxPages = defaultForgeMaxPages
	}
	cursorToken := ""
	pipelineID := strconv.FormatInt(pipeline.ID, 10)
	for count := 0; ; count++ {
		if count >= maxPages {
			return errors.New("GitLab job pagination limit exceeded")
		}
		tag := gitlabPageTag("jobs:"+sha+":"+pipelineID, cursorToken)
		result, err := s.Client.ListPipelineJobs(ctx, key, pipeline.ID, gitlabapi.PageOptions{Cursor: cursorToken, Limit: gitlabapi.MaximumPageLimit, ETag: state.ETags[tag]})
		if err != nil {
			return err
		}
		if result.ETag != "" {
			next.ETags[tag] = result.ETag
		}
		if result.NotModified {
			break
		}
		for _, job := range result.Jobs {
			if strings.TrimSpace(job.Name) == integrationsdk.ManifestStatusContext {
				continue
			}
			if head := strings.ToLower(strings.TrimSpace(job.Pipeline.SHA)); head != "" && head != sha {
				return errors.New("GitLab job commit identity mismatch")
			}
			at := jobTime(job)
			mapped, include := normalizeGitLabCI(job.Status)
			id := strconv.FormatInt(job.ID, 10)
			if include && strings.TrimSpace(job.Name) != "" {
				ci[sha] = append(ci[sha], CIObservation{Repository: s.Binding.NIP34Coordinate, CommitSHA: sha, Context: job.Name, Provider: "gitlab", ProviderRevision: "job:" + id, RevisionTimestamp: at.UnixNano(), State: mapped, EvidenceID: id, TargetURL: job.WebURL})
				statuses["job\x00"+job.Name+"\x00"+id] = ForgeCommitStatus{ID: job.ID, State: string(mapped), Context: job.Name, TargetURL: job.WebURL, UpdatedAt: at.UTC()}
			}
			revision, _, err := observationRevision(job)
			if err != nil {
				return err
			}
			origins[sha] = append(origins[sha], ObservationOrigin{Source: s.Name, ExternalID: "job:" + sha + ":" + pipelineID + ":" + id, Revision: revision})
			if at.After(observed[sha]) {
				observed[sha] = at.UTC()
			}
		}
		if result.NextCursor == "" {
			break
		}
		cursorToken = result.NextCursor
	}
	return nil
}

func jobTime(job gitlabapi.Job) time.Time {
	if job.FinishedAt != nil {
		return job.FinishedAt.UTC()
	}
	if job.StartedAt != nil {
		return job.StartedAt.UTC()
	}
	if !job.CreatedAt.IsZero() {
		return job.CreatedAt.UTC()
	}
	return time.Unix(0, 0).UTC()
}

// normalizeGitLabCI excludes skipped and manual results, matching GitHub's
// neutral/skipped policy. Scheduled work is queued because it is not complete.
func normalizeGitLabCI(value string) (CIState, bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "success":
		return CISuccess, true
	case "failed", "failure":
		return CIFailure, true
	case "canceled", "cancelled":
		return CICancelled, true
	case "created", "waiting_for_resource", "preparing", "pending", "scheduled":
		return CIQueued, true
	case "running":
		return CIRunning, true
	case "skipped", "manual":
		return "", false
	default:
		return CIQueued, true
	}
}
