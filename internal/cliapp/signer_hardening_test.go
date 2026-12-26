package cliapp

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The three properties a NIP-46 connect secret depends on, restored from the
// dropped internal/fabric signer (nostrig-vkl). All three are refusals: the
// value of a secret file is exactly what it refuses to do.
//
// Both binaries resolve identity through ResolveSigner, so asserting here
// asserts for `manifest` and `bd` alike -- neither can obtain a weaker signer
// than the other, which is why the function is shared in the first place.

// outcomeCode reads the stable code an outcome carries.
func outcomeCode(err error) string {
	_, code, _, _, _ := ErrorMetadata(err)
	return code
}

func TestBunkerURLWithAnInlineSecretIsRefused(t *testing.T) {
	t.Setenv("MANIFEST_ENV", "development")
	for _, raw := range []string{
		"bunker://" + strings.Repeat("c", 64) + "?relay=wss://relay.example&secret=hunter2",
		"bunker://" + strings.Repeat("c", 64) + "?secret=hunter2",
		"bunker://" + strings.Repeat("c", 64) + "?relay=wss://relay.example&SECRET=hunter2",
	} {
		_, _, err := ResolveSigner(context.Background(), SignerOptions{BunkerURL: raw}, true)
		if Classify(err) != ErrorUsage {
			t.Fatalf("%q: Classify = %q, want usage (err %v)", raw, Classify(err), err)
		}
		if code := outcomeCode(err); code != "bunker_secret_inline" {
			t.Errorf("%q: code = %q, want bunker_secret_inline", raw, code)
		}
		// The refusal must say where the secret belongs instead, or it only
		// tells an operator to give up.
		if !strings.Contains(err.Error(), "MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE") {
			t.Errorf("%q: refusal does not name the safe alternative: %v", raw, err)
		}
	}
}

// A bunker URL with no inline secret is not refused here: this check is about
// disclosure, not about whether the bunker answers.
func TestBunkerURLWithoutAnInlineSecretPassesTheDisclosureCheck(t *testing.T) {
	raw := "bunker://" + strings.Repeat("c", 64) + "?relay=wss://relay.example"
	if err := refuseInlineBunkerSecret(raw); err != nil {
		t.Fatalf("a URL carrying no secret was refused: %v", err)
	}
}

func TestClientSecretFileMustNotBeReadableBeyondItsOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(path, []byte(strings.Repeat("a", 64)), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE", path)
	_, err := ResolveClientSecretKey("")
	if Classify(err) != ErrorUsage || outcomeCode(err) != "signer_secret_file_permissive" {
		t.Fatalf("a world-readable secret file was accepted: kind=%q code=%q err=%v",
			Classify(err), outcomeCode(err), err)
	}

	// The mode the deployment ships is the mode that passes.
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	secret, err := ResolveClientSecretKey("")
	if err != nil || secret != strings.Repeat("a", 64) {
		t.Fatalf("a 0400 secret file was refused: secret=%q err=%v", secret, err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveClientSecretKey(""); err != nil {
		t.Fatalf("a 0600 secret file was refused: %v", err)
	}
}

func TestSystemdCredentialMayUseItsManagedGroupReadMode(t *testing.T) {
	credentialDir := t.TempDir()
	path := filepath.Join(credentialDir, "client-secret")
	secret := strings.Repeat("a", 64)
	if err := os.WriteFile(path, []byte(secret), 0o440); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREDENTIALS_DIRECTORY", credentialDir)
	t.Setenv("MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE", path)
	resolved, err := ResolveClientSecretKey("")
	if err != nil || resolved != secret {
		t.Fatalf("a systemd-managed 0440 credential was refused: secret=%q err=%v", resolved, err)
	}

	outside := filepath.Join(t.TempDir(), "client-secret")
	if err := os.WriteFile(outside, []byte(secret), 0o440); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE", outside)
	_, err = ResolveClientSecretKey("")
	if Classify(err) != ErrorUsage || outcomeCode(err) != "signer_secret_file_permissive" {
		t.Fatalf("an unmanaged 0440 secret file was accepted: kind=%q code=%q err=%v",
			Classify(err), outcomeCode(err), err)
	}
}

func TestAnEmptyClientSecretFileIsRefused(t *testing.T) {
	for _, contents := range []string{"", "   \n\t "} {
		path := filepath.Join(t.TempDir(), "client-secret")
		if err := os.WriteFile(path, []byte(contents), 0o400); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE", path)
		_, err := ResolveClientSecretKey("")
		if Classify(err) != ErrorUsage || outcomeCode(err) != "signer_secret_file_empty" {
			t.Fatalf("an empty secret file was accepted: kind=%q code=%q err=%v",
				Classify(err), outcomeCode(err), err)
		}
	}
}

func TestAMissingClientSecretFileIsAConfigurationRefusal(t *testing.T) {
	t.Setenv("MANIFEST_SIGNER_CLIENT_SECRET_KEY_FILE", filepath.Join(t.TempDir(), "absent"))
	_, err := ResolveClientSecretKey("")
	if Classify(err) != ErrorUsage || outcomeCode(err) != "signer_secret_file_unreadable" {
		t.Fatalf("kind=%q code=%q err=%v", Classify(err), outcomeCode(err), err)
	}
}
