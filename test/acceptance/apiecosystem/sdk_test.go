package apiecosystem

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	graphqlapi "github.com/chebizarro/nostrig/internal/api/graphql"
	"github.com/chebizarro/nostrig/internal/protocol"
	sdk "github.com/chebizarro/nostrig/sdk/go/manifest"
)

// This file closes the last gap: everything above proves the coordinator's
// answer, and this proves an INTEGRATION actually reaches it -- through the
// published Go SDK, over a real NIP-98 signature, across real HTTP, into the
// real GraphQL server, resolving against the same real handler.
//
// Nothing about the transport is faked. The service key signs with real
// secp256k1, and the verifier that accepts it is the one a deployment runs.

// serviceSigner adapts the fixture's service key to the SDK's signer seam.
//
// This is exactly the shape an integration writes for its own keystore, and it
// is the whole reason Signer is a function type: the SDK chose nothing here.
func (f *fixture) serviceSigner() sdk.Signer {
	return func(_ context.Context, unsigned sdk.UnsignedEvent) (sdk.SignedEvent, error) {
		tags := make(gonostr.Tags, 0, len(unsigned.Tags))
		for _, tag := range unsigned.Tags {
			tags = append(tags, gonostr.Tag(tag))
		}
		event := &gonostr.Event{
			Kind: gonostr.Kind(unsigned.Kind), CreatedAt: gonostr.Timestamp(unsigned.CreatedAt),
			Tags: tags, Content: unsigned.Content,
		}
		if err := event.Sign(f.serviceKey); err != nil {
			return sdk.SignedEvent{}, err
		}
		signed := sdk.SignedEvent{
			ID: event.ID.Hex(), PubKey: event.PubKey.Hex(), Kind: int(event.Kind),
			CreatedAt: int64(event.CreatedAt), Content: event.Content, Sig: hex.EncodeToString(event.Sig[:]),
		}
		for _, tag := range event.Tags {
			signed.Tags = append(signed.Tags, []string(tag))
		}
		return signed, nil
	}
}

// apiServer stands up the real GraphQL server over the fixture's real handler,
// behind a real HTTP listener.
func (f *fixture) apiServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	// The listener is created first so the verifier can be configured with the
	// exact public base URL a signature will be checked against.
	listener := httptest.NewUnstartedServer(nil)
	base := "http://" + listener.Listener.Addr().String()
	verifier, err := graphqlapi.NewNIP98Verifier(graphqlapi.NIP98Config{PublicBaseURL: base},
		graphqlapi.NewReplayCache(graphqlapi.MaxReplayCacheEntries), func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := graphqlapi.NewRateLimiter(graphqlapi.RateLimitConfig{}, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	server, err := graphqlapi.NewServer(graphqlapi.Dependencies{
		Authenticator:      &graphqlapi.Authenticator{NIP98: verifier, Now: func() time.Time { return f.now }},
		MethodAuthorizer:   f.handler,
		InstallationLimits: limiter,
		Now:                func() time.Time { return f.now },
	}, graphqlapi.Config{})
	if err != nil {
		t.Fatal(err)
	}
	listener.Config.Handler = server.Handler()
	listener.Start()
	t.Cleanup(listener.Close)
	return listener, base + "/graphql"
}

func (f *fixture) sdkClient(t *testing.T, endpoint string, profiles ...protocol.AppScopeProfile) *sdk.Client {
	t.Helper()
	mirrored := make([]sdk.ScopeProfile, 0, len(profiles))
	for _, profile := range profiles {
		mirrored = append(mirrored, sdk.ScopeProfile(profile))
	}
	client, err := sdk.New(sdk.Config{
		Endpoint: endpoint,
		Credential: sdk.Credential{
			Signer:                   f.serviceSigner(),
			InstallationGrantEventID: f.grantEventID,
			Installation:             sdk.Installation{Repository: f.repository, Profiles: mirrored},
		},
		Now: func() time.Time { return f.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// The whole chain, end to end: SDK → NIP-98 → HTTP → GraphQL → coordinator.
//
// An in-profile read is admitted all the way down. The GraphQL server has no
// projection store, so it answers with an evidence refusal rather than rows --
// which is exactly the outcome that proves authorization succeeded, because a
// refused request never reaches the index at all.
//
// `comments` is the field used here because it is the in-profile read that asks
// about ONE task rather than about the repository as a whole; the
// repository-wide case is its own assertion below, because it has its own
// correct answer.
func TestTheGoSDKReachesTheCoordinatorOverNIP98(t *testing.T) {
	f := newFixture(t)
	f.walkToInstalled(t)
	_, endpoint := f.apiServer(t)
	client := f.sdkClient(t, endpoint, installedProfiles...)
	ctx := context.Background()

	response, err := client.Comments(ctx, sdk.CommentsInput{Repository: f.repository, Task: "task-1", Limit: 5})
	if err == nil {
		if response == nil {
			t.Fatal("an accepted request returned no response")
		}
		return
	}
	var api *sdk.APIError
	if !errors.As(err, &api) {
		t.Fatalf("the SDK could not reach the coordinator: %v", err)
	}
	switch api.Code {
	case sdk.CodeUnavailable, sdk.CodeIncompleteEvidence, sdk.CodeNotFound:
		// Authorization succeeded and the read found no index behind it.
	default:
		t.Fatalf("an in-profile read was refused with %s: %s", api.Code, api.Message)
	}
}

// An installation is scoped to a team, and a team-scoped authority may not
// answer a question about the repository as a whole.
//
// This is correct and worth pinning: an unscoped listing is a question about
// every task in the repository, and a grant that covers one team is not
// authority to answer it. An integration lists by scoping its query. The SDK's
// list helpers do not yet offer filters, which is a convenience gap rather than
// a permission one -- the refusal below is the coordinator being right.
func TestATeamScopedInstallationMayNotAnswerRepositoryWideQuestions(t *testing.T) {
	f := newFixture(t)
	f.walkToInstalled(t)
	_, endpoint := f.apiServer(t)
	client := f.sdkClient(t, endpoint, installedProfiles...)

	_, err := client.Tasks(context.Background(), sdk.TasksInput{Repository: f.repository, Limit: 5})
	var api *sdk.APIError
	if !errors.As(err, &api) {
		t.Fatalf("an unscoped repository-wide listing was admitted to a team-scoped installation: %v", err)
	}
	if api.Code != sdk.CodeForbidden {
		t.Fatalf("code = %s (%s)", api.Code, api.Message)
	}
	if !strings.Contains(api.Message, "team_scope_requires_repository_authority") {
		t.Fatalf("message = %q; want the team-scope ceiling", api.Message)
	}
	// It is NOT a scope-profile refusal: the installation admits task/list, and
	// the two refusals must stay distinguishable or an integrator would widen a
	// profile that was never the obstacle.
	admitted, profileErr := protocol.AppScopeProfileSetMethods(installedProfiles)
	if profileErr != nil {
		t.Fatal(profileErr)
	}
	scopeWording := sdk.ScopeExceededMessage(sdkProfiles(installedProfiles), "task/list", admitted)
	if strings.Contains(api.Message, scopeWording) {
		t.Fatal("a team-scope refusal was reported as a scope-profile refusal")
	}
}

// An out-of-profile call is refused TWICE, and the two refusals agree.
//
// The SDK refuses it locally before a signature is spent. Bypassing that check
// and sending it anyway, the coordinator refuses it with the identical wording.
// That agreement is the client-side check's whole justification: it is a fast
// path to the authority's answer, never a second opinion.
func TestOutOfProfileIsRefusedByTheSDKAndByTheCoordinatorWithOneWording(t *testing.T) {
	f := newFixture(t)
	f.walkToInstalled(t)
	_, endpoint := f.apiServer(t)
	ctx := context.Background()

	admitted, err := protocol.AppScopeProfileSetMethods(installedProfiles)
	if err != nil {
		t.Fatal(err)
	}
	want := sdk.ScopeExceededMessage(sdkProfiles(installedProfiles), "project/list", admitted)

	// 1. The honest client refuses locally, before the wire.
	honest := f.sdkClient(t, endpoint, installedProfiles...)
	_, err = honest.Projects(ctx, sdk.ProjectsInput{Repository: f.repository})
	var scopeErr *sdk.ScopeError
	if !errors.As(err, &scopeErr) {
		t.Fatalf("the SDK admitted an out-of-profile call: %v", err)
	}
	if scopeErr.Error() != want {
		t.Fatalf("sdk message = %q\n  want      %q", scopeErr.Error(), want)
	}

	// 2. A client that LIES about what it holds gets past its own check and is
	//    refused by the authority, with the same words. This is the case that
	//    matters: the client-side check is convenience, and removing it changes
	//    nothing about what is permitted.
	liar := f.sdkClient(t, endpoint, protocol.AppScopeProjectRead)
	_, err = liar.Projects(ctx, sdk.ProjectsInput{Repository: f.repository})
	var api *sdk.APIError
	if !errors.As(err, &api) {
		t.Fatalf("a lying client was not refused by the coordinator: %v", err)
	}
	if api.Code != sdk.CodeForbidden {
		t.Fatalf("the coordinator refused with %s, want %s (%s)", api.Code, sdk.CodeForbidden, api.Message)
	}
	if !strings.Contains(api.Message, want) {
		t.Fatalf("coordinator message = %q\n  want it to contain %q", api.Message, want)
	}
}

// Revoking the app makes the SDK's credential inert on the wire, with no grant
// touched and no re-authentication involved.
func TestAppRevocationIsVisibleToTheSDK(t *testing.T) {
	f := newFixture(t)
	f.walkToInstalled(t)
	_, endpoint := f.apiServer(t)
	client := f.sdkClient(t, endpoint, installedProfiles...)
	ctx := context.Background()

	f.revokeApp()

	_, err := client.Tasks(ctx, sdk.TasksInput{Repository: f.repository})
	var api *sdk.APIError
	if !errors.As(err, &api) {
		t.Fatalf("a revoked app's credential still worked: %v", err)
	}
	if api.Code != sdk.CodeForbidden {
		t.Fatalf("code = %s (%s)", api.Code, api.Message)
	}
	if !strings.Contains(api.Message, "is revoked") {
		t.Fatalf("message = %q", api.Message)
	}
}

func sdkProfiles(profiles []protocol.AppScopeProfile) []sdk.ScopeProfile {
	out := make([]sdk.ScopeProfile, 0, len(profiles))
	for _, profile := range profiles {
		out = append(out, sdk.ScopeProfile(profile))
	}
	return out
}
