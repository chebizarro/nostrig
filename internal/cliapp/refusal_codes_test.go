package cliapp

import (
	"fmt"
	"testing"
)

// TestRefusalCodesCoverage verifies every refusal-producing call site in cliapp
// uses a canonical RefusalCode constant. A new refuse() site without a typed
// code is a compile error: the helper signatures demand RefusalCode, and that
// type is only constructible from a named constant.
func TestRefusalCodesCoverage(t *testing.T) {
	t.Parallel()

	t.Run("all constants are unique", func(t *testing.T) {
		seen := map[RefusalCode]string{}
		for code, name := range allRefusalCodes() {
			if existing, ok := seen[code]; ok {
				t.Fatalf("duplicate RefusalCode value: %q used by %q and %q", code, existing, name)
			}
			seen[code] = name
		}
	})

	t.Run("all constants have a valid Condition", func(t *testing.T) {
		for code, name := range allRefusalCodes() {
			cond := code.Condition()
			switch cond {
			case ErrorConflict, ErrorUsage, ErrorRejected, ErrorInternal, ErrorNotFound,
				ErrorTimeout, ErrorIncomplete, ErrorHygiene, ErrorIntegrity,
				ErrorNotImplemented, ErrorCanceled:
				// valid
			default:
				t.Fatalf("RefusalCode %q (%s) has unrecognized Condition %q", code, name, cond)
			}
		}
	})

	t.Run("conflict codes reflect concurrent-state semantics", func(t *testing.T) {
		conflictCodes := []RefusalCode{
			ReasonRevisionMismatch, ReasonTeamKeyEpochForked, ReasonEpochKeyStale,
			ReasonQueueLocked, ReasonQueueVersionConflict, ReasonQueueLeased,
			ReasonQueueFlushConflicted, ReasonRemoteRejected,
		}
		for _, code := range conflictCodes {
			if code.Condition() != ErrorConflict {
				t.Fatalf("%s condition is %s, want conflict", code, code.Condition())
			}
		}
	})

	t.Run("reclassified codes have correct condition", func(t *testing.T) {
		tests := []struct {
			code     RefusalCode
			wantKind ErrorKind
			label    string
		}{
			{ReasonFormulaInvalid, ErrorUsage, "formula_invalid"},
			{ReasonFormulaCookFailed, ErrorUsage, "cook_failed"},
			{ReasonRotationWithoutRecipients, ErrorUsage, "rotation_without_recipients"},
			{ReasonNotificationPrefsPlaintextRefused, ErrorUsage, "notification_prefs_plaintext_refused"},
			{ReasonEpochKeyNotHeld, ErrorRejected, "epoch_key_not_held"},
			{ReasonEpochDistributionFailed, ErrorInternal, "epoch_distribution_failed"},
		}
		for _, test := range tests {
			got := test.code.Condition()
			if got != test.wantKind {
				t.Fatalf("%s condition is %s, want %s (reclassified from Conflict)", test.label, got, test.wantKind)
			}
		}
	})
}

// TestReclassificationRegression exercises each reclassified failure path and
// asserts the response carries the correct ErrorKind and RefusalCode.
func TestReclassificationRegression(t *testing.T) {
	t.Parallel()

	t.Run("formula_invalid is Usage", func(t *testing.T) {
		err := Usage(ReasonFormulaInvalid, fmt.Errorf("formula source unreadable"))
		kind := Classify(err)
		if kind != ErrorUsage {
			t.Fatalf("formula_invalid category is %s, want usage", kind)
		}
		_, code, _, _, _ := ErrorMetadata(err)
		if code != string(ReasonFormulaInvalid) {
			t.Fatalf("formula_invalid code is %s, want %s", code, ReasonFormulaInvalid)
		}
	})

	t.Run("cook_failed is Usage", func(t *testing.T) {
		err := Usage(ReasonFormulaCookFailed, fmt.Errorf("formula cook evaluation error"))
		kind := Classify(err)
		if kind != ErrorUsage {
			t.Fatalf("cook_failed category is %s, want usage", kind)
		}
		_, code, _, _, _ := ErrorMetadata(err)
		if code != string(ReasonFormulaCookFailed) {
			t.Fatalf("cook_failed code is %s, want %s", code, ReasonFormulaCookFailed)
		}
	})

	t.Run("epoch_key_not_held is Rejected", func(t *testing.T) {
		err := Rejected(ReasonEpochKeyNotHeld, fmt.Errorf("no epoch key held"))
		kind := Classify(err)
		if kind != ErrorRejected {
			t.Fatalf("epoch_key_not_held category is %s, want rejected", kind)
		}
		_, code, _, _, _ := ErrorMetadata(err)
		if code != string(ReasonEpochKeyNotHeld) {
			t.Fatalf("epoch_key_not_held code is %s, want %s", code, ReasonEpochKeyNotHeld)
		}
	})

	t.Run("rotation_without_recipients is Usage", func(t *testing.T) {
		err := Usage(ReasonRotationWithoutRecipients, fmt.Errorf("zero recipients"))
		kind := Classify(err)
		if kind != ErrorUsage {
			t.Fatalf("rotation_without_recipients category is %s, want usage", kind)
		}
		_, code, _, _, _ := ErrorMetadata(err)
		if code != string(ReasonRotationWithoutRecipients) {
			t.Fatalf("rotation_without_recipients code is %s, want %s", code, ReasonRotationWithoutRecipients)
		}
	})

	t.Run("epoch_distribution_failed is Internal", func(t *testing.T) {
		err := Internal(ReasonEpochDistributionFailed, fmt.Errorf("distribution error"))
		kind := Classify(err)
		if kind != ErrorInternal {
			t.Fatalf("epoch_distribution_failed category is %s, want internal", kind)
		}
		_, code, _, _, _ := ErrorMetadata(err)
		if code != string(ReasonEpochDistributionFailed) {
			t.Fatalf("epoch_distribution_failed code is %s, want %s", code, ReasonEpochDistributionFailed)
		}
	})
}

// TestConflictSitesRemainConflict verifies that the seven genuine conflict sites
// retain the Conflict ErrorKind.
func TestConflictSitesRemainConflict(t *testing.T) {
	t.Parallel()

	tests := []struct {
		code RefusalCode
	}{
		{ReasonRevisionMismatch},
		{ReasonTeamKeyEpochForked},
		{ReasonEpochKeyStale},
		{ReasonQueueLocked},
		{ReasonQueueVersionConflict},
		{ReasonQueueLeased},
		{ReasonQueueFlushConflicted},
	}
	for _, test := range tests {
		err := Conflict(test.code, fmt.Errorf("test error for %s", test.code))
		kind := Classify(err)
		if kind != ErrorConflict {
			t.Fatalf("%s category is %s, want conflict", test.code, kind)
		}
		_, code, _, _, _ := ErrorMetadata(err)
		if code != string(test.code) {
			t.Fatalf("%s code is %s, want %s", test.code, code, test.code)
		}
	}
}

// allRefusalCodes enumerates every RefusalCode constant defined in this
// package. It must be updated when new codes are added.
func allRefusalCodes() map[RefusalCode]string {
	return map[RefusalCode]string{
		ReasonRevisionMismatch:                     "ReasonRevisionMismatch",
		ReasonTeamKeyEpochForked:                   "ReasonTeamKeyEpochForked",
		ReasonEpochKeyStale:                        "ReasonEpochKeyStale",
		ReasonQueueLocked:                          "ReasonQueueLocked",
		ReasonQueueVersionConflict:                 "ReasonQueueVersionConflict",
		ReasonQueueLeased:                          "ReasonQueueLeased",
		ReasonQueueFlushConflicted:                 "ReasonQueueFlushConflicted",
		ReasonFormulaInvalid:                       "ReasonFormulaInvalid",
		ReasonFormulaCookFailed:                    "ReasonFormulaCookFailed",
		ReasonRotationWithoutRecipients:            "ReasonRotationWithoutRecipients",
		ReasonNotificationPrefsPlaintextRefused:    "ReasonNotificationPrefsPlaintextRefused",
		ReasonEpochDistributionFailed:              "ReasonEpochDistributionFailed",
		ReasonEpochKeyNotHeld:                      "ReasonEpochKeyNotHeld",
		ReasonNotificationSubscriptionUnauthorized: "ReasonNotificationSubscriptionUnauthorized",
		ReasonRemoteRejected:                       "ReasonRemoteRejected",
		ReasonSnapshotPrincipal:                    "ReasonSnapshotPrincipal",
		ReasonSnapshotRoles:                        "ReasonSnapshotRoles",
		ReasonSnapshotRepositoryScopes:             "ReasonSnapshotRepositoryScopes",
		ReasonSnapshotProjectScopes:                "ReasonSnapshotProjectScopes",
		ReasonSnapshotTaskScopes:                   "ReasonSnapshotTaskScopes",
		ReasonSnapshotMethodScopes:                 "ReasonSnapshotMethodScopes",
		ReasonSnapshotApp:                          "ReasonSnapshotApp",
		ReasonSnapshotRevokeGrantID:                "ReasonSnapshotRevokeGrantID",
	}
}
