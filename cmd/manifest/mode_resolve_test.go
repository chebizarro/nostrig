package main

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/spf13/cobra"
)

// newModeCmd builds a command carrying the three serve flags and applies the
// given explicit sets so resolveServeMode sees the same Changed() state the real
// serve command would.
func newModeCmd(t *testing.T, sets map[string]string) (*cobra.Command, string, string, bool) {
	t.Helper()
	cmd := &cobra.Command{}
	var mode, fromMode string
	var dualWrite bool
	cmd.Flags().StringVar(&mode, "mode", "", "")
	cmd.Flags().StringVar(&fromMode, "from-mode", "", "")
	cmd.Flags().BoolVar(&dualWrite, "dual-write", false, "")
	for name, value := range sets {
		if err := cmd.Flags().Set(name, value); err != nil {
			t.Fatalf("set %s=%s: %v", name, value, err)
		}
	}
	return cmd, mode, fromMode, dualWrite
}

func TestResolveServeModeDefaultsToLegacy(t *testing.T) {
	t.Setenv("MANIFEST_MODE", "")
	cmd, mode, fromMode, dualWrite := newModeCmd(t, nil)
	got, err := resolveServeMode(cmd, mode, fromMode, dualWrite)
	if err != nil || got != taskfabric.ModeLegacy {
		t.Fatalf("default mode = %q, err %v; want legacy (V2-only)", got, err)
	}
}

func TestResolveServeModeExplicit(t *testing.T) {
	t.Setenv("MANIFEST_MODE", "")
	for _, want := range []taskfabric.DualWriteMode{
		taskfabric.ModeLegacy, taskfabric.ModeShadow, taskfabric.ModeDualWrite, taskfabric.ModeV3Authoritative,
	} {
		cmd, mode, fromMode, dualWrite := newModeCmd(t, map[string]string{"mode": string(want)})
		got, err := resolveServeMode(cmd, mode, fromMode, dualWrite)
		if err != nil || got != want {
			t.Fatalf("--mode=%s resolved to %q, err %v", want, got, err)
		}
	}
	cmd, mode, fromMode, dualWrite := newModeCmd(t, map[string]string{"mode": "sideways"})
	if _, err := resolveServeMode(cmd, mode, fromMode, dualWrite); err == nil {
		t.Fatal("unknown --mode must fail closed")
	}
}

func TestResolveServeModeDeprecatedAlias(t *testing.T) {
	t.Setenv("MANIFEST_MODE", "")
	cmd, mode, fromMode, dualWrite := newModeCmd(t, map[string]string{"dual-write": "true"})
	got, err := resolveServeMode(cmd, mode, fromMode, dualWrite)
	if err != nil || got != taskfabric.ModeDualWrite {
		t.Fatalf("--dual-write alias resolved to %q, err %v; want dual-write", got, err)
	}
	// Setting both the new flag and the deprecated alias is ambiguous and refused.
	cmd, mode, fromMode, dualWrite = newModeCmd(t, map[string]string{"mode": "shadow", "dual-write": "true"})
	if _, err := resolveServeMode(cmd, mode, fromMode, dualWrite); err == nil {
		t.Fatal("setting --mode and --dual-write together must be refused")
	}
}

func TestResolveServeModeEnforcesTransitionMatrix(t *testing.T) {
	t.Setenv("MANIFEST_MODE", "")
	// A legal single step passes.
	cmd, mode, fromMode, dualWrite := newModeCmd(t, map[string]string{"mode": "shadow", "from-mode": "legacy"})
	if _, err := resolveServeMode(cmd, mode, fromMode, dualWrite); err != nil {
		t.Fatalf("legacy -> shadow should be allowed: %v", err)
	}
	// A two-stage jump fails closed at startup.
	cmd, mode, fromMode, dualWrite = newModeCmd(t, map[string]string{"mode": "v3-authoritative", "from-mode": "legacy"})
	if _, err := resolveServeMode(cmd, mode, fromMode, dualWrite); err == nil {
		t.Fatal("legacy -> v3-authoritative must be refused as a non-adjacent transition")
	}
	// An unknown --from-mode fails closed.
	cmd, mode, fromMode, dualWrite = newModeCmd(t, map[string]string{"mode": "shadow", "from-mode": "bogus"})
	if _, err := resolveServeMode(cmd, mode, fromMode, dualWrite); err == nil {
		t.Fatal("unknown --from-mode must fail closed")
	}
}
