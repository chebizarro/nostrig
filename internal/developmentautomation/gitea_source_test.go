package developmentautomation

import (
	"context"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/gitea"
)

type giteaFixtureReader struct{}

func (giteaFixtureReader) ListMergedPullRequests(_ context.Context, _ gitea.RepositoryKey, o gitea.PageOptions) (gitea.PullRequestPage, error) {
	at := time.Unix(10, 0).UTC()
	next := 0
	if o.Page == 1 {
		next = 2
	}
	return gitea.PullRequestPage{PullRequests: []gitea.PullRequest{{Number: 12, Title: "land", Merged: true, MergeCommitSHA: "0123456789abcdef", UpdatedAt: at, MergedAt: &at}}, PageInfo: gitea.PageInfo{NextPage: next}}, nil
}
func (giteaFixtureReader) ListDefaultBranchCommits(context.Context, gitea.RepositoryKey, string, gitea.PageOptions) (gitea.CommitPage, error) {
	return gitea.CommitPage{Commits: []gitea.Commit{{SHA: "0123456789abcdef", CreatedAt: time.Unix(10, 0).UTC()}}}, nil
}
func (giteaFixtureReader) ListCommitStatuses(context.Context, gitea.RepositoryKey, string, gitea.PageOptions) (gitea.CommitStatusPage, error) {
	return gitea.CommitStatusPage{Statuses: []gitea.CommitStatus{{ID: 1, State: "success", Context: "test", UpdatedAt: time.Unix(11, 0).UTC()}}}, nil
}

func TestGiteaSourceDuplicatePagesProduceOneCommitLogicalRecord(t *testing.T) {
	source := GiteaSource{Name: "forge", Binding: RepositoryBinding{Name: "primary", ForgeOwner: "o", ForgeRepository: "r", DefaultBranch: "main"}, Client: giteaFixtureReader{}}
	observations, next, err := source.Observe(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if next == "" {
		t.Fatal("cursor not returned after complete traversal")
	}
	if len(observations) != 1 {
		t.Fatalf("observations=%d", len(observations))
	}
	if observations[0].LogicalKey != LogicalCommitKey("primary", "0123456789abcdef") {
		t.Fatalf("logical key=%s", observations[0].LogicalKey)
	}
	if len(observations[0].Origins) != 3 {
		t.Fatalf("origins=%+v", observations[0].Origins)
	}
}
