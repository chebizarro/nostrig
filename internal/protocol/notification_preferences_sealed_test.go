package protocol

import (
	"encoding/base64"
	"strings"
	"testing"
)

func structurallyValidNotificationCiphertext(fill byte) string {
	raw := make([]byte, 99)
	raw[0] = 2
	for index := 1; index < len(raw); index++ {
		raw[index] = fill
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func TestNotificationPreferencesRefusePlaintextAndSealedInterestsTogether(t *testing.T) {
	f := newSavedViewFixture(t)
	payload := f.preferences()
	payload.TaskSubscriptions = []string{"task-1"}
	payload.Sealed = &NotificationPreferencesSealedV1{
		Schema: SchemaNotificationPreferencesSealedV1, Recipient: f.other,
		PolicyEventID: f.policyEvent, Ciphertext: structurallyValidNotificationCiphertext(1),
	}
	if _, err := CanonicalNotificationPreferencesV1(payload); err == nil || !strings.Contains(err.Error(), "exclusive") {
		t.Fatalf("plaintext and sealed interests were accepted: %v", err)
	}
}

func TestNotificationPreferencesDigestCoversTheSealedForm(t *testing.T) {
	f := newSavedViewFixture(t)
	payload := f.preferences()
	payload.Sealed = &NotificationPreferencesSealedV1{
		Schema: SchemaNotificationPreferencesSealedV1, Recipient: f.other,
		PolicyEventID: f.policyEvent, Ciphertext: structurallyValidNotificationCiphertext(1),
	}
	first, err := NotificationPreferencesDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	payload.Sealed.Ciphertext = structurallyValidNotificationCiphertext(2)
	second, err := NotificationPreferencesDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("changing only sealed ciphertext did not change the preference digest")
	}
}
