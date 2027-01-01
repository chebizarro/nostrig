package blobretention

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func hexdig(seed byte) string { return strings.Repeat(string([]byte{seed}), 64) }

func policyWithBlobWindow(t *testing.T, retainDays int64) *protocol.RetentionPolicyV1 {
	t.Helper()
	repo := "30617:" + hexdig('a') + ":manifest"
	owner := hexdig('a')
	dv, err := protocol.BuildDValue("policy", repo, "current")
	if err != nil {
		t.Fatal(err)
	}
	policyCoord := "30910:" + owner + ":" + dv
	policy, err := protocol.CanonicalRetentionPolicyV1(protocol.RetentionPolicyV1{
		Schema:        protocol.SchemaRetentionPolicyV1,
		Repository:    repo,
		Policy:        policyCoord,
		PolicyEventID: hexdig('b'),
		Windows: []protocol.RetentionWindowV1{
			{Family: protocol.RetentionFamilyBlob, RetainDays: retainDays},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &policy
}

func int64p(v int64) *int64 { return &v }

func taskStatePayload(a protocol.TaskArtifact) protocol.TaskStateV3 {
	return protocol.TaskStateV3{Patches: []protocol.TaskArtifact{a}}
}

// A digest cited by one retained operation that expired is sweepable.
func TestPlanClassifiesExpired(t *testing.T) {
	d := hexdig('1')
	expired := time.Now().Add(-30 * 24 * time.Hour).Unix()
	payload := taskStatePayload(protocol.TaskArtifact{SHA256: d, ExpiresAt: int64p(expired)})
	inputs := []InputEvent{
		{EventID: hexdig('c'), CreatedAt: time.Now().Add(-60 * 24 * time.Hour).Unix(), Payload: payload},
	}
	plan, err := PlanSweep(inputs, policyWithBlobWindow(t, 30), indexstore.CompletenessComplete, hexdig('9'), hexdig('8'))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Candidates) != 1 || plan.Candidates[0].Digest != d || plan.Candidates[0].Signal != "expired" {
		t.Fatalf("candidates=%+v", plan.Candidates)
	}
}

// A digest cited only by pruned operations is orphaned.
func TestPlanClassifiesOrphaned(t *testing.T) {
	d := hexdig('1')
	payload := taskStatePayload(protocol.TaskArtifact{SHA256: d})
	inputs := []InputEvent{
		{EventID: hexdig('c'), CreatedAt: time.Now().Add(-60 * 24 * time.Hour).Unix(), Payload: payload, Pruned: true},
	}
	plan, err := PlanSweep(inputs, policyWithBlobWindow(t, 30), indexstore.CompletenessComplete, hexdig('9'), hexdig('8'))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Candidates) != 1 || plan.Candidates[0].Signal != "orphaned" {
		t.Fatalf("candidates=%+v", plan.Candidates)
	}
}

// A digest cited only by purged tasks is purged.
func TestPlanClassifiesPurged(t *testing.T) {
	d := hexdig('1')
	payload := taskStatePayload(protocol.TaskArtifact{SHA256: d})
	inputs := []InputEvent{
		{EventID: hexdig('c'), CreatedAt: time.Now().Add(-60 * 24 * time.Hour).Unix(), Payload: payload, TaskPurged: true},
	}
	plan, err := PlanSweep(inputs, policyWithBlobWindow(t, 30), indexstore.CompletenessComplete, hexdig('9'), hexdig('8'))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Candidates) != 1 || plan.Candidates[0].Signal != "purged" {
		t.Fatalf("candidates=%+v", plan.Candidates)
	}
}

// The five-conjunct safety criterion: each conjunct verifiably refuses when
// violated (scratch-and-revert per conjunct).
func TestPlanSafetyCriterion(t *testing.T) {
	d := hexdig('1')
	expired := time.Now().Add(-30 * 24 * time.Hour).Unix()
	oldCreated := time.Now().Add(-60 * 24 * time.Hour).Unix()

	t.Run("incomplete projection refuses (P1)", func(t *testing.T) {
		payload := taskStatePayload(protocol.TaskArtifact{SHA256: d, ExpiresAt: int64p(expired)})
		inputs := []InputEvent{{EventID: hexdig('c'), CreatedAt: oldCreated, Payload: payload}}
		plan, err := PlanSweep(inputs, policyWithBlobWindow(t, 30), indexstore.CompletenessStale, hexdig('9'), hexdig('8'))
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		if !plan.SkippedIncompleteProjection || len(plan.Candidates) != 0 {
			t.Fatalf("incomplete projection should produce no candidates: %+v", plan)
		}
	})

	t.Run("no policy refuses (S3 absent-policy)", func(t *testing.T) {
		payload := taskStatePayload(protocol.TaskArtifact{SHA256: d, ExpiresAt: int64p(expired)})
		inputs := []InputEvent{{EventID: hexdig('c'), CreatedAt: oldCreated, Payload: payload}}
		if _, err := PlanSweep(inputs, nil, indexstore.CompletenessComplete, hexdig('9'), hexdig('8')); err != ErrNoRetentionPolicy {
			t.Fatalf("err=%v, want ErrNoRetentionPolicy", err)
		}
	})

	t.Run("absent blob family keeps forever", func(t *testing.T) {
		policy := policyWithBlobWindow(t, 30)
		policy.Windows = nil
		payload := taskStatePayload(protocol.TaskArtifact{SHA256: d, ExpiresAt: int64p(expired)})
		inputs := []InputEvent{{EventID: hexdig('c'), CreatedAt: oldCreated, Payload: payload}}
		plan, err := PlanSweep(inputs, policy, indexstore.CompletenessComplete, hexdig('9'), hexdig('8'))
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		if len(plan.Candidates) != 0 {
			t.Fatalf("absent blob family should keep forever: %+v", plan.Candidates)
		}
	})

	t.Run("partial retirement is skipped (S2 every-operation rule)", func(t *testing.T) {
		liveExpiry := time.Now().Add(30 * 24 * time.Hour).Unix()
		a1 := protocol.TaskArtifact{SHA256: d, ExpiresAt: int64p(expired)}
		a2 := protocol.TaskArtifact{SHA256: d, ExpiresAt: int64p(liveExpiry)}
		inputs := []InputEvent{
			{EventID: hexdig('c'), CreatedAt: oldCreated, Payload: taskStatePayload(a1)},
			{EventID: hexdig('d'), CreatedAt: oldCreated, Payload: taskStatePayload(a2)},
		}
		plan, err := PlanSweep(inputs, policyWithBlobWindow(t, 30), indexstore.CompletenessComplete, hexdig('9'), hexdig('8'))
		if err != nil && err != ErrNoRelatedEvents {
			t.Fatalf("plan: %v", err)
		}
		if len(plan.Candidates) != 0 || plan.SkippedPartiallyRetired != 1 {
			t.Fatalf("partial retirement should be skipped: %+v", plan)
		}
	})

	t.Run("grace period blocks premature apply (P2)", func(t *testing.T) {
		recentlyExpired := time.Now().Add(-1 * time.Hour).Unix()
		payload := taskStatePayload(protocol.TaskArtifact{SHA256: d, ExpiresAt: int64p(recentlyExpired)})
		inputs := []InputEvent{{EventID: hexdig('c'), CreatedAt: oldCreated, Payload: payload}}
		plan, err := PlanSweep(inputs, policyWithBlobWindow(t, 30), indexstore.CompletenessComplete, hexdig('9'), hexdig('8'))
		if err != nil && err != ErrNoRelatedEvents {
			t.Fatalf("plan: %v", err)
		}
		if len(plan.Candidates) != 0 || plan.SkippedInGrace != 1 {
			t.Fatalf("recent retirement should be blocked by grace: %+v", plan)
		}
	})

	t.Run("within window is skipped (S3)", func(t *testing.T) {
		payload := taskStatePayload(protocol.TaskArtifact{SHA256: d, ExpiresAt: int64p(expired)})
		recent := time.Now().Add(-1 * 24 * time.Hour).Unix()
		inputs := []InputEvent{{EventID: hexdig('c'), CreatedAt: recent, Payload: payload, Pruned: true}}
		plan, err := PlanSweep(inputs, policyWithBlobWindow(t, 30), indexstore.CompletenessComplete, hexdig('9'), hexdig('8'))
		if err != nil && err != ErrNoRelatedEvents {
			t.Fatalf("plan: %v", err)
		}
		if len(plan.Candidates) != 0 {
			t.Fatalf("within-window digest should not be swept: %+v", plan.Candidates)
		}
	})
}

// Apply-time recomputation is the appeal mechanism: a digest that regained a
// citation during the grace period is dropped from the set.
func TestRecomputeUnreferencedDropsRegainedCitation(t *testing.T) {
	d := hexdig('1')
	payload := taskStatePayload(protocol.TaskArtifact{SHA256: d})

	before := []InputEvent{
		{EventID: hexdig('c'), CreatedAt: time.Now().Add(-60 * 24 * time.Hour).Unix(), Payload: payload, Pruned: true},
	}
	still, regained := RecomputeUnreferenced(before, []string{d})
	if len(still) != 1 || len(regained) != 0 {
		t.Fatalf("still=%v regained=%v", still, regained)
	}

	after := []InputEvent{
		{EventID: hexdig('c'), CreatedAt: time.Now().Add(-60 * 24 * time.Hour).Unix(), Payload: payload, Pruned: true},
		{EventID: hexdig('d'), CreatedAt: time.Now().Unix(), Payload: payload},
	}
	still, regained = RecomputeUnreferenced(after, []string{d})
	if len(still) != 0 || len(regained) != 1 || regained[0] != d {
		t.Fatalf("still=%v regained=%v", still, regained)
	}
}

// The signed record round-trips, and its grace is floored at the minimum.
func TestBuildSweepRecordRoundTrips(t *testing.T) {
	d := hexdig('1')
	expired := time.Now().Add(-30 * 24 * time.Hour).Unix()
	payload := taskStatePayload(protocol.TaskArtifact{SHA256: d, ExpiresAt: int64p(expired)})
	inputs := []InputEvent{
		{EventID: hexdig('c'), CreatedAt: time.Now().Add(-60 * 24 * time.Hour).Unix(), Payload: payload},
	}
	plan, err := PlanSweep(inputs, policyWithBlobWindow(t, 30), indexstore.CompletenessComplete, hexdig('9'), hexdig('8'))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	record, err := BuildSweepRecord(plan, 1)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if record.GraceSeconds != protocol.MinBlobSweepGraceSeconds {
		t.Fatalf("grace=%d, want floored %d", record.GraceSeconds, protocol.MinBlobSweepGraceSeconds)
	}
	if err := protocol.ValidateBlobSweepRecordV1(record); err != nil {
		t.Fatalf("validate: %v", err)
	}
	decoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip protocol.BlobSweepRecordV1
	if err := json.Unmarshal(decoded, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if err := protocol.ValidateBlobSweepRecordV1(roundTrip); err != nil {
		t.Fatalf("round-trip validate: %v", err)
	}
}
