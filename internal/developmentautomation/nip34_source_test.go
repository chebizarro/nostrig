package developmentautomation

import (
	"context"
	"encoding/json"
	"testing"

	gonostr "fiatjaf.com/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

type nip34FixtureFetcher struct {
	first, second []*gonostr.Event
	calls         int
}

func (f *nip34FixtureFetcher) FetchManyPaginated(context.Context, []string, []gonostr.Filter, nip34.PaginationOptions) ([]*gonostr.Event, error) {
	f.calls++
	if f.calls == 1 {
		return f.first, nil
	}
	return f.second, nil
}
func signedNIP34Event(t *testing.T, key gonostr.SecretKey, kind int, created int64, tags gonostr.Tags) *gonostr.Event {
	t.Helper()
	event := &gonostr.Event{Kind: gonostr.Kind(kind), CreatedAt: gonostr.Timestamp(created), Tags: tags}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event
}

func TestNIP34SourceValidatesSignedLanding(t *testing.T) {
	owner := gonostr.Generate()
	contributor := gonostr.Generate()
	ownerPub := gonostr.GetPublicKey(owner).Hex()
	coordinate := "30617:" + ownerPub + ":repo"
	sha := "0123456789abcdef0123456789abcdef01234567"
	announcement := signedNIP34Event(t, owner, nip34.KindRepositoryAnnouncement, 1, gonostr.Tags{{"d", "repo"}, {"clone", "https://code.example/o/r.git"}})
	state := signedNIP34Event(t, owner, nip34.KindRepositoryState, 2, gonostr.Tags{{"d", "repo"}, {"HEAD", "ref: refs/heads/main"}, {"refs/heads/main", sha}})
	pr := signedNIP34Event(t, contributor, nip34.KindPullRequest, 3, gonostr.Tags{{"a", coordinate}, {"c", sha}})
	status := signedNIP34Event(t, owner, nip34.KindStatusApplied, 4, gonostr.Tags{{"e", pr.ID.Hex(), "", "root"}})
	fetcher := &nip34FixtureFetcher{first: []*gonostr.Event{pr, state, announcement}, second: []*gonostr.Event{status}}
	source := NIP34Source{Name: "relay", Binding: RepositoryBinding{Name: "primary", NIP34Coordinate: coordinate, CloneURLs: []string{"https://code.example/o/r.git"}, DefaultBranch: "main"}, Relays: []string{"wss://relay.example"}, Client: fetcher}
	observations, _, err := source.Observe(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(observations) != 1 {
		t.Fatalf("observations=%d", len(observations))
	}
	if observations[0].LogicalKey != LogicalCommitKey("primary", sha) {
		t.Fatalf("logical key=%s", observations[0].LogicalKey)
	}
	var landing LandingObservation
	if err := json.Unmarshal(observations[0].Payload, &landing); err != nil {
		t.Fatal(err)
	}
	if len(landing.CI) != 1 || landing.CI[0].Context != NIP34CIContext || landing.CI[0].State != CISuccess || landing.CI[0].Provider != "nip34" {
		t.Fatalf("normalized CI=%#v", landing.CI)
	}
	if landing.NIP34 == nil || !landing.NIP34.AssociationTrusted {
		t.Fatalf("maintainer-endorsed association was not retained: %#v", landing.NIP34)
	}
}

func TestGiteaAndNIP34StatusNormalizationParity(t *testing.T) {
	cases := []struct {
		gitea string
		kind  int
	}{
		{"pending", nip34.KindStatusDraft},
		{"running", nip34.KindStatusOpen},
		{"success", nip34.KindStatusApplied},
		{"cancelled", nip34.KindStatusClosed},
	}
	for _, test := range cases {
		forge, ok := normalizeCIState(test.gitea)
		if !ok {
			t.Fatalf("Gitea state %q was not normalized", test.gitea)
		}
		relay, ok := nip34CIState(test.kind)
		if !ok || forge != relay {
			t.Fatalf("Gitea %q=%q NIP-34 kind %d=%q", test.gitea, forge, test.kind, relay)
		}
	}
}

func TestNIP34SourceRejectsMalformedSignature(t *testing.T) {
	owner := gonostr.Generate()
	ownerPub := gonostr.GetPublicKey(owner).Hex()
	announcement := signedNIP34Event(t, owner, nip34.KindRepositoryAnnouncement, 1, gonostr.Tags{{"d", "repo"}, {"clone", "https://code.example/o/r.git"}})
	announcement.Content = "tampered"
	source := NIP34Source{Name: "relay", Binding: RepositoryBinding{Name: "primary", NIP34Coordinate: "30617:" + ownerPub + ":repo", CloneURLs: []string{"https://code.example/o/r.git"}, DefaultBranch: "main"}, Relays: []string{"wss://relay.example"}, Client: &nip34FixtureFetcher{first: []*gonostr.Event{announcement}}}
	if _, _, err := source.Observe(context.Background(), ""); err == nil {
		t.Fatal("expected malformed event rejection")
	}
}
