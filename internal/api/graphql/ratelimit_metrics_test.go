package graphql

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/metrics"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

type installationMethods struct{ grantID string }

func (m installationMethods) AuthorizeMethod(context.Context, taskfabric.MethodAuthorizationRequest) (taskfabric.MethodAuthorization, error) {
	return taskfabric.MethodAuthorization{
		PresentedKey: "aa", RootPrincipal: "aa", GrantID: m.grantID,
		AppInstallation: &protocol.GrantAppInstallationV1{},
	}, nil
}

// Rate-limit consumption is reported for both outcomes, and the reporting is
// one-way: the observation happens after the limiter decided and cannot change
// what it decided.
func TestInstallationRateLimitConsumptionIsObservedBothWays(t *testing.T) {
	limiter, err := NewRateLimiter(RateLimitConfig{RequestsPerMinute: 60, Burst: 1}, func() time.Time {
		return time.Unix(1_800_000_000, 0).UTC()
	})
	if err != nil {
		t.Fatal(err)
	}
	operational := metrics.NewOperational(nil, nil, nil)
	authorizer := GrantAuthorizer{
		Identity: RequestIdentity{PresentedKey: "aa", ExpectedRootPrincipal: "aa"},
		Methods:  installationMethods{grantID: "grant-1"},
		Limits:   limiter,
		Observe: func(repository, grantID, outcome string) {
			operational.RecordInstallationRateLimit(repository, grantID, outcome)
		},
		Now: func() time.Time { return time.Unix(1_800_000_000, 0).UTC() },
	}

	request := AuthorizationRequest{Repository: "30617:owner:repo", Method: "task/query"}
	if _, err := authorizer.Authorize(context.Background(), request); err != nil {
		t.Fatalf("first request: %v", err)
	}
	// The burst is one, so the second request is rate limited.
	if _, err := authorizer.Authorize(context.Background(), request); err == nil {
		t.Fatal("the second request was not rate limited")
	}

	var buffer bytes.Buffer
	operational.Write(&buffer)
	text := buffer.String()
	for _, want := range []string{
		`nostrig_installation_rate_limit_total{repository="30617:owner:repo",grant="grant-1",outcome="ok"} 1`,
		`nostrig_installation_rate_limit_total{repository="30617:owner:repo",grant="grant-1",outcome="refused"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("metrics missing %q:\n%s", want, text)
		}
	}
}

// A hostile stream of grant identities must not create unbounded series.
func TestInstallationGrantLabelIsCapped(t *testing.T) {
	operational := metrics.NewOperational(nil, nil, nil)
	for i := 0; i < 5_000; i++ {
		operational.RecordInstallationRateLimit("30617:owner:repo", grantName(i), "ok")
	}
	if series := operational.Registry().Series(); series > 256 {
		t.Fatalf("series=%d after 5000 distinct grants, want a bounded set", series)
	}
}

func grantName(i int) string { return fmt.Sprintf("grant-%08d", i) }
