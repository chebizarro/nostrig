package workspace

import (
	"bytes"
	"strings"
	"testing"
)

func validTestConfig() Config {
	return Config{
		Schema:                               SchemaV1,
		RepositoryAddr:                       "30617:" + strings.Repeat("a", 64) + ":repo",
		Relays:                               []string{"wss://relay.example"},
		SignerRef:                            "env:MANIFEST_SIGNER_BUNKER_URL",
		IndexPath:                            DefaultIndexPath,
		NotificationWorkerSignerRef:          "env:MANIFEST_NOTIFICATION_WORKER_SIGNER",
		NotificationRelayPublishURLs:         []string{"wss://notify.example"},
		NotificationPolicyPin:                strings.Repeat("b", 64),
		NotificationCoordinatorCapabilityRef: "env:MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY",
	}
}

func TestDecodeConfigIsStrictAndCanonical(t *testing.T) {
	owner := strings.Repeat("A", 64)
	body := `{"schema":"manifest.workspace.v1","repository_addr":"30617:` + owner + `:repo","relays":["WSS://B.EXAMPLE/","wss://a.example","wss://a.example"],"signer_ref":"env:MANIFEST_SIGNER","index_path":"data/../.manifest/index.db"}`
	config, err := DecodeConfig(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if config.RepositoryAddr != "30617:"+strings.ToLower(owner)+":repo" {
		t.Fatalf("repository=%q", config.RepositoryAddr)
	}
	if got := strings.Join(config.Relays, ","); got != "wss://a.example,wss://b.example" {
		t.Fatalf("relays=%q", got)
	}
	if config.IndexPath != DefaultIndexPath {
		t.Fatalf("index_path=%q", config.IndexPath)
	}

	var encoded bytes.Buffer
	if err := EncodeConfig(&encoded, config); err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeConfig(bytes.NewReader(encoded.Bytes()))
	if err != nil || decoded.RepositoryAddr != config.RepositoryAddr {
		t.Fatalf("round trip config=%#v err=%v", decoded, err)
	}
}

func TestEnvReferenceClearedFailsClosed(t *testing.T) {
	lookup := func(key string) (string, bool) {
		if key == "MANIFEST_TEST_SECRET" {
			return "abcd", true
		}
		return "", false
	}
	ref, err := ResolveEnvReferenceCleared("test_field", "env:MANIFEST_TEST_SECRET", lookup)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	value, err := ref.Value()
	if err != nil {
		t.Fatalf("Value before Clear returned error: %v", err)
	}
	if value != "abcd" {
		t.Fatalf("Value() = %q, want %q", value, "abcd")
	}
	ref.Clear()
	_, err = ref.Value()
	if err == nil {
		t.Fatal("Value after Clear unexpectedly succeeded")
	}
	envErr, ok := err.(*EnvReferenceError)
	if !ok {
		t.Fatalf("error = %T %v, want *EnvReferenceError", err, err)
	}
	if envErr.Detail != "cleared" {
		t.Fatalf("error detail = %q, want %q", envErr.Detail, "cleared")
	}
	// Clear is idempotent.
	ref.Clear()
	_, err = ref.Value()
	if err == nil {
		t.Fatal("second Value after Clear unexpectedly succeeded")
	}
}

func TestDecodeConfigRejectsInvalidContracts(t *testing.T) {
	owner := strings.Repeat("a", 64)
	base := `"schema":"manifest.workspace.v1","repository_addr":"30617:` + owner + `:repo","relays":["wss://relay.example"],"index_path":".manifest/index.db"`
	tests := map[string]string{
		"unknown field":        `{` + base + `,"extra":true}`,
		"duplicate field":      `{` + base + `,"schema":"manifest.workspace.v1"}`,
		"trailing json":        `{` + base + `} {}`,
		"unsupported schema":   `{` + strings.Replace(base, "manifest.workspace.v1", "manifest.workspace.v2", 1) + `}`,
		"absolute index":       `{` + strings.Replace(base, `".manifest/index.db"`, `"/tmp/index.db"`, 1) + `}`,
		"escaping index":       `{` + strings.Replace(base, `".manifest/index.db"`, `"../index.db"`, 1) + `}`,
		"secret signer":        `{` + base + `,"signer_ref":"bunker://secret"}`,
		"raw worker signer":    `{` + base + `,"notification_worker_signer_ref":"deadbeef"}`,
		"raw coordinator":      `{` + base + `,"notification_coordinator_capability_ref":"raw-secret"}`,
		"malformed policy pin": `{` + base + `,"notification_policy_pin":"not-an-event"}`,
		"credential relay":     `{` + strings.Replace(base, `"wss://relay.example"`, `"wss://user:pass@relay.example"`, 1) + `}`,
		"query relay":          `{` + strings.Replace(base, `"wss://relay.example"`, `"wss://relay.example?token=secret"`, 1) + `}`,
		"wrong relay scheme":   `{` + strings.Replace(base, `"wss://relay.example"`, `"https://relay.example"`, 1) + `}`,
		"missing relay values": `{` + strings.Replace(base, `["wss://relay.example"]`, `[]`, 1) + `}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeConfig(strings.NewReader(body)); err == nil {
				t.Fatalf("DecodeConfig unexpectedly accepted %s", body)
			}
		})
	}
}
