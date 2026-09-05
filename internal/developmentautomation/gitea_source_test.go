package developmentautomation

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/gitea"
	"github.com/chebizarro/nostrig/internal/integrationsdk"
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

type giteaUnknownLatestReader struct{ giteaFixtureReader }

func (giteaUnknownLatestReader) ListCommitStatuses(context.Context, gitea.RepositoryKey, string, gitea.PageOptions) (gitea.CommitStatusPage, error) {
	return gitea.CommitStatusPage{Statuses: []gitea.CommitStatus{
		{ID: 1, State: "success", Context: "test", UpdatedAt: time.Unix(10, 0).UTC()},
		{ID: 2, State: "warning", Context: "test", UpdatedAt: time.Unix(12, 0).UTC()},
	}}, nil
}

func TestGiteaSourceUnknownLatestStatusFailsClosed(t *testing.T) {
	source := GiteaSource{Name: "forge", Binding: RepositoryBinding{Name: "primary", ForgeOwner: "o", ForgeRepository: "r", DefaultBranch: "main"}, Client: giteaUnknownLatestReader{}}
	observations, _, err := source.Observe(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	var landing LandingObservation
	if err := json.Unmarshal(observations[0].Payload, &landing); err != nil {
		t.Fatal(err)
	}
	aggregate := AggregateCI(CICommit{Repository: landing.Repository, SHA: landing.CommitSHA}, []string{"test"}, landing.CI)
	if aggregate.Complete || len(aggregate.Missing) != 1 {
		t.Fatalf("unknown latest status reused stale success: %#v", aggregate)
	}
}

type giteaOwnEchoReader struct{ giteaFixtureReader }

func (giteaOwnEchoReader) ListCommitStatuses(context.Context, gitea.RepositoryKey, string, gitea.PageOptions) (gitea.CommitStatusPage, error) {
	return gitea.CommitStatusPage{Statuses: []gitea.CommitStatus{
		{ID: 1, State: "success", Context: "test", UpdatedAt: time.Unix(11, 0).UTC()},
		{ID: 2, State: "success", Context: integrationsdk.ManifestStatusContext, Description: integrationsdk.StatusDescription("action-key"), UpdatedAt: time.Unix(12, 0).UTC()},
	}}, nil
}

func TestGiteaSourceSuppressesManifestStatusEcho(t *testing.T) {
	binding := RepositoryBinding{Name: "primary", ForgeOwner: "o", ForgeRepository: "r", DefaultBranch: "main"}
	baseline, _, err := (&GiteaSource{Name: "forge", Binding: binding, Client: giteaFixtureReader{}}).Observe(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	echoed, _, err := (&GiteaSource{Name: "forge", Binding: binding, Client: giteaOwnEchoReader{}}).Observe(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(baseline) != 1 || len(echoed) != 1 || baseline[0].Reference.Revision != echoed[0].Reference.Revision || string(baseline[0].Payload) != string(echoed[0].Payload) {
		t.Fatalf("own status changed observation: baseline=%#v echoed=%#v", baseline, echoed)
	}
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
	var landing LandingObservation
	if err := json.Unmarshal(observations[0].Payload, &landing); err != nil {
		t.Fatal(err)
	}
	if len(landing.CI) != 1 || landing.CI[0].Context != "test" || landing.CI[0].State != CISuccess || landing.CI[0].Provider != "gitea" {
		t.Fatalf("normalized CI=%#v", landing.CI)
	}
}
