package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
)

// The four modes are the ordered rollout stages of the cutover contract. Their
// predicates are the single source of truth every gate reads, so pin them.
func TestDualWriteModePredicates(t *testing.T) {
	cases := []struct {
		mode                               DualWriteMode
		engaged, publishes, shadow, v3auth bool
	}{
		{ModeLegacy, false, false, false, false},
		{ModeShadow, true, false, true, false},
		{ModeDualWrite, true, true, false, false},
		{ModeV3Authoritative, true, true, false, true},
		{"", false, false, false, false},
	}
	for _, tc := range cases {
		c := &DualWriteConfig{Mode: tc.mode}
		if c.engaged() != tc.engaged || c.publishes() != tc.publishes || c.shadow() != tc.shadow || c.v3Authoritative() != tc.v3auth {
			t.Fatalf("mode %q predicates = engaged:%v publishes:%v shadow:%v v3auth:%v; want %v %v %v %v",
				tc.mode, c.engaged(), c.publishes(), c.shadow(), c.v3Authoritative(),
				tc.engaged, tc.publishes, tc.shadow, tc.v3auth)
		}
	}
	// A nil config is legacy in every predicate, so an unconfigured handler
	// behaves exactly as it did before dual-write existed.
	var nilConfig *DualWriteConfig
	if nilConfig.engaged() || nilConfig.publishes() || nilConfig.shadow() || nilConfig.v3Authoritative() {
		t.Fatal("nil dual-write config must read as legacy for every predicate")
	}
}

// The rollback matrix permits moving one rollout stage per restart in either
// direction and nothing further.
func TestModeTransitionMatrix(t *testing.T) {
	allow := [][2]DualWriteMode{
		{ModeLegacy, ModeLegacy}, {ModeLegacy, ModeShadow}, {ModeShadow, ModeLegacy},
		{ModeShadow, ModeDualWrite}, {ModeDualWrite, ModeShadow},
		{ModeDualWrite, ModeV3Authoritative}, {ModeV3Authoritative, ModeDualWrite},
		{"", ModeV3Authoritative}, {"", ModeLegacy},
	}
	for _, p := range allow {
		if !ModeTransitionAllowed(p[0], p[1]) {
			t.Fatalf("transition %q -> %q should be allowed", p[0], p[1])
		}
	}
	deny := [][2]DualWriteMode{
		{ModeLegacy, ModeDualWrite}, {ModeLegacy, ModeV3Authoritative},
		{ModeShadow, ModeV3Authoritative}, {ModeV3Authoritative, ModeShadow},
		{ModeV3Authoritative, ModeLegacy},
		{ModeDualWrite, "nonsense"}, {"nonsense", ModeLegacy},
	}
	for _, p := range deny {
		if ModeTransitionAllowed(p[0], p[1]) {
			t.Fatalf("transition %q -> %q should be refused", p[0], p[1])
		}
	}
}

// Validate requires only what each mode actually uses: legacy nothing, shadow
// the materializer state it reads checkpoints from, and the publishing modes the
// durable outbox and command journal as well.
func TestDualWriteConfigValidatePerMode(t *testing.T) {
	repos := []string{"30617:owner:repo"}
	policy := map[string]PolicyReference{repos[0]: {Coordinate: "30910:owner:policy", EventID: strings.Repeat("a", 64)}}
	base := func(mode DualWriteMode) DualWriteConfig {
		return DualWriteConfig{
			Mode: mode, MaterializerStatePath: "state.json", ProtocolVersion: "3", MaterializerVersion: "v1",
			PolicyReferences: policy, MigrationAuthorization: allowA1Mutation(),
		}
	}
	if err := (DualWriteConfig{Mode: ModeLegacy}).Validate(repos, "", ""); err != nil {
		t.Fatalf("legacy must not require any path: %v", err)
	}
	if err := base(ModeShadow).Validate(repos, "", ""); err != nil {
		t.Fatalf("shadow must validate without outbox/journal: %v", err)
	}
	shadowNoState := base(ModeShadow)
	shadowNoState.MaterializerStatePath = ""
	if err := shadowNoState.Validate(repos, "", ""); err == nil {
		t.Fatal("shadow without a materializer-state path must fail closed")
	}
	for _, mode := range []DualWriteMode{ModeDualWrite, ModeV3Authoritative} {
		if err := base(mode).Validate(repos, "", ""); err == nil {
			t.Fatalf("%s without outbox/journal must fail closed", mode)
		}
		if err := base(mode).Validate(repos, "outbox.json", "commands.json"); err != nil {
			t.Fatalf("%s with full config must validate: %v", mode, err)
		}
	}
	if err := (DualWriteConfig{Mode: "sideways", MaterializerStatePath: "s"}).Validate(repos, "o", "c"); err == nil {
		t.Fatal("unknown mode must fail closed")
	}
}

// Shadow and dual-write share the exact same preparation -- only publication
// differs. Preparing one create in each mode on one coordinator (one signer, one
// clock) must produce byte-identical bundles. This pins both that shadow proves
// the bundle a promotion would publish and that dual-write preparation is
// unchanged by the mode refactor.
func TestShadowAndDualWritePrepareIdenticalBundles(t *testing.T) {
	f := newDualWriteCreateFixture(t)
	prep := func(mode DualWriteMode) *PreparedIntent {
		f.handler.DualWrite.Mode = mode
		command, err := nip34.BuildContextVMCommand("task/create", f.recipient, map[string]any{
			"repo_addr": f.repository, "task_id": "task-parity", "title": "parity", "priority": "P2",
		}, f.now)
		if err != nil {
			t.Fatal(err)
		}
		command.PubKey = f.caller
		command.ID = command.GetID()
		prepared, err := f.handler.PrepareIntent(context.Background(), command, f.now)
		if err != nil {
			t.Fatalf("%s refused the create: %v", mode, err)
		}
		return prepared
	}
	shadow := prep(ModeShadow)
	dual := prep(ModeDualWrite)
	if a, b := shadow.Bundle.CompatibilityEvent.ID.Hex(), dual.Bundle.CompatibilityEvent.ID.Hex(); a != b {
		t.Fatalf("shadow (%s) and dual-write (%s) prepared different compatibility events", a, b)
	}
	sj, _ := json.Marshal(shadow.Bundle.ResultIssue)
	dj, _ := json.Marshal(dual.Bundle.ResultIssue)
	if string(sj) != string(dj) {
		t.Fatalf("shadow and dual-write prepared different V2 projections:\n shadow=%s\n dual  =%s", sj, dj)
	}
}

// Shadow acknowledges a mutation from the prepared, signed bundle without
// publishing anything or mutating authoritative state, so V2 clients and reads
// are unaffected.
func TestShadowAcknowledgeLeavesAuthoritativeStateUntouched(t *testing.T) {
	f := newDualWriteCreateFixture(t)
	f.handler.DualWrite.Mode = ModeShadow
	ledger := f.handler.Ledger.(*RelayLedger)

	command, err := nip34.BuildContextVMCommand("task/create", f.recipient, map[string]any{
		"repo_addr": f.repository, "task_id": "task-shadow", "title": "shadow", "priority": "P2",
	}, f.now)
	if err != nil {
		t.Fatal(err)
	}
	command.PubKey = f.caller
	command.ID = command.GetID()

	response, err := f.handler.ShadowAcknowledge(context.Background(), command, f.now)
	if err != nil {
		t.Fatalf("shadow acknowledge refused a valid mutation: %v", err)
	}
	if response == nil {
		t.Fatal("shadow produced no acknowledgement")
	}
	// No authoritative state moved: the materializer checkpoint was never written.
	if _, err := ledger.MaterializerState.Load(context.Background(), f.repository, "task-shadow"); !errors.Is(err, ErrMaterializerStateNotFound) {
		t.Fatalf("shadow wrote authoritative materializer state: %v", err)
	}
	// And nothing was published, so an authoritative read still finds no task.
	if issue, err := ledger.GetTask(context.Background(), "task-shadow"); err != nil || issue != nil {
		t.Fatalf("shadow published a V2 task: issue=%v err=%v", issue, err)
	}
}

// v3-authoritative refuses to prepare a mutation against a task that exists in
// V2 but has no V3 checkpoint, rather than falling back to the V2 base the way
// dual-write does. The refusal is typed and fail-closed.
func TestV3AuthoritativeRefusesV2Fallback(t *testing.T) {
	f := newDualWriteCreateFixture(t)
	ledger := f.handler.Ledger.(*RelayLedger)

	// Prepare a create and publish only its V2 compatibility event: the task now
	// exists in V2, but no V3 checkpoint was ever stored (no commit).
	created := f.prepareCreate(t, map[string]any{
		"repo_addr": f.repository, "task_id": "task-v2only", "title": "v2 only", "priority": "P2",
	})
	ledger.Relays = []string{serveCanonicalRelay(t, cloneBundleEventPointer(created.Bundle.CompatibilityEvent))}
	f.now = f.now.Add(2 * time.Second)

	buildUpdate := func() *gonostr.Event {
		command, err := nip34.BuildContextVMCommand("task/update", f.recipient, map[string]any{
			"repo_addr": f.repository, "task_id": "task-v2only", "title": "changed",
			"base_event_id": created.Bundle.CompatibilityEvent.ID.Hex(),
		}, f.now)
		if err != nil {
			t.Fatal(err)
		}
		command.PubKey = f.caller
		command.ID = command.GetID()
		return command
	}

	// Dual-write never raises the fallback refusal for this update (it may admit
	// it via the V2 import path -- exactly the behaviour v3-authoritative retires).
	f.handler.DualWrite.Mode = ModeDualWrite
	ledger.V3Authoritative = false
	_, dualErr := f.handler.PrepareIntent(context.Background(), buildUpdate(), f.now)
	var dualFallback *V3AuthorityFallbackError
	if errors.As(dualErr, &dualFallback) {
		t.Fatalf("dual-write must not raise the v3-authoritative fallback refusal: %v", dualErr)
	}

	// v3-authoritative refuses the same update, fail-closed and typed.
	f.handler.DualWrite.Mode = ModeV3Authoritative
	ledger.V3Authoritative = true
	_, v3Err := f.handler.PrepareIntent(context.Background(), buildUpdate(), f.now)
	var fallback *V3AuthorityFallbackError
	if !errors.As(v3Err, &fallback) {
		t.Fatalf("v3-authoritative did not refuse the V2 fallback with a typed error: %v", v3Err)
	}
}
