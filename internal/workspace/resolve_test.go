package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
)

func mapLookup(values map[string]string) LookupEnv {
	return func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	}
}

func TestResolvePrecedenceAndPathAnchoring(t *testing.T) {
	root := t.TempDir()
	start := filepath.Join(root, "nested")
	if err := os.MkdirAll(start, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestMarker(t, root, validTestConfig())

	resolved, err := Resolve(ResolveOptions{StartDir: start, LookupEnv: mapLookup(nil)})
	if err != nil {
		t.Fatal(err)
	}
	canonicalRoot, _ := canonicalDirectory(root)
	canonicalStart, _ := canonicalDirectory(start)
	if resolved.Sources.RepositoryAddr != SourceWorkspace || resolved.Sources.IndexPath != SourceWorkspace ||
		resolved.IndexPath != filepath.Join(canonicalRoot, ".manifest", "index.db") {
		t.Fatalf("workspace resolved=%#v", resolved)
	}

	envOwner := gonostr.Generate().Public().Hex()
	resolved, err = Resolve(ResolveOptions{StartDir: start, LookupEnv: mapLookup(map[string]string{
		"MANIFEST_REPO_ADDR": "30617:" + envOwner + ":env",
		"MANIFEST_RELAYS":    "wss://z.example,wss://y.example",
		"MANIFEST_INDEX_DB":  "relative/env.db",
	})})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Sources.RepositoryAddr != SourceEnvironment || resolved.RepositoryAddr != "30617:"+envOwner+":env" ||
		resolved.IndexPath != filepath.Join(canonicalStart, "relative", "env.db") {
		t.Fatalf("environment resolved=%#v", resolved)
	}

	flagOwner := gonostr.Generate().Public().Hex()
	flagRepository := "30617:" + flagOwner + ":flag"
	flagRelays := []string{"wss://flag.example"}
	flagIndex := "flag.db"
	resolved, err = Resolve(ResolveOptions{StartDir: start, LookupEnv: mapLookup(map[string]string{
		"MANIFEST_REPO_ADDR": "30617:" + envOwner + ":env",
	}), Overrides: Overrides{RepositoryAddr: &flagRepository, Relays: &flagRelays, IndexPath: &flagIndex}})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Sources.RepositoryAddr != SourceFlag || resolved.RepositoryAddr != flagRepository || resolved.IndexPath != filepath.Join(canonicalStart, flagIndex) {
		t.Fatalf("flag resolved=%#v", resolved)
	}
}

func TestResolveNotificationDaemonPrecedence(t *testing.T) {
	root := t.TempDir()
	writeTestMarker(t, root, validTestConfig())

	resolved, err := Resolve(ResolveOptions{StartDir: root, LookupEnv: mapLookup(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.NotificationWorkerSignerRef != "env:MANIFEST_NOTIFICATION_WORKER_SIGNER" ||
		resolved.NotificationPolicyPin != strings.Repeat("b", 64) ||
		resolved.Sources.NotificationWorkerSignerRef != SourceWorkspace ||
		resolved.Sources.NotificationRelayPublishURLs != SourceWorkspace {
		t.Fatalf("workspace notification config=%#v", resolved)
	}

	environment := map[string]string{
		"MANIFEST_NOTIFICATION_WORKER_SIGNER_REF":          "env:MANIFEST_ENV_WORKER",
		"MANIFEST_NOTIFICATION_RELAY_PUBLISH_URLS":         "wss://env-b.example,wss://env-a.example",
		"MANIFEST_NOTIFICATION_POLICY_PIN":                 strings.Repeat("c", 64),
		"MANIFEST_NOTIFICATION_COORDINATOR_CAPABILITY_REF": "env:MANIFEST_ENV_CAPABILITY",
	}
	resolved, err = Resolve(ResolveOptions{StartDir: root, LookupEnv: mapLookup(environment)})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.NotificationWorkerSignerRef != environment["MANIFEST_NOTIFICATION_WORKER_SIGNER_REF"] ||
		resolved.NotificationPolicyPin != environment["MANIFEST_NOTIFICATION_POLICY_PIN"] ||
		strings.Join(resolved.NotificationRelayPublishURLs, ",") != "wss://env-a.example,wss://env-b.example" ||
		resolved.Sources.NotificationCoordinatorCapabilityRef != SourceEnvironment {
		t.Fatalf("environment notification config=%#v", resolved)
	}

	workerRef := "env:MANIFEST_FLAG_WORKER"
	publishURLs := []string{"wss://flag.example"}
	policyPin := strings.Repeat("d", 64)
	capabilityRef := "env:MANIFEST_FLAG_CAPABILITY"
	resolved, err = Resolve(ResolveOptions{
		StartDir: root, LookupEnv: mapLookup(environment),
		Overrides: Overrides{
			NotificationWorkerSignerRef: &workerRef, NotificationRelayPublishURLs: &publishURLs,
			NotificationPolicyPin: &policyPin, NotificationCoordinatorCapabilityRef: &capabilityRef,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.NotificationWorkerSignerRef != workerRef || resolved.NotificationPolicyPin != policyPin ||
		resolved.NotificationCoordinatorCapabilityRef != capabilityRef ||
		resolved.Sources.NotificationRelayPublishURLs != SourceFlag {
		t.Fatalf("flag notification config=%#v", resolved)
	}
}

func TestResolveLegacyRelayEnvironmentTierAndSafeDefaults(t *testing.T) {
	outside := t.TempDir()
	resolved, err := Resolve(ResolveOptions{StartDir: outside, LookupEnv: mapLookup(map[string]string{
		"NOSTR_RELAYS": "wss://b.example",
		"NOSTR_RELAY":  "wss://a.example",
	})})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Sources.Relays != SourceEnvironment || strings.Join(resolved.Relays, ",") != "wss://a.example,wss://b.example" {
		t.Fatalf("resolved relays=%#v sources=%#v", resolved.Relays, resolved.Sources)
	}
	if resolved.Sources.NotificationRelayPublishURLs != SourceDefault ||
		strings.Join(resolved.NotificationRelayPublishURLs, ",") != "wss://a.example,wss://b.example" {
		t.Fatalf("default notification publish relays=%#v sources=%#v", resolved.NotificationRelayPublishURLs, resolved.Sources)
	}
	if resolved.RepositoryAddr != "" || resolved.IndexPath != "" || resolved.Sources.IndexPath != SourceDefault {
		t.Fatalf("unsafe outside-workspace defaults: %#v", resolved)
	}
}

func TestResolveRejectsExplicitEmptyAndDoesNotMaskCorruptWorkspace(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(MarkerPath(root)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(MarkerPath(root), []byte(`{"schema":"broken"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	repository := validTestConfig().RepositoryAddr
	if _, err := Resolve(ResolveOptions{StartDir: root, LookupEnv: mapLookup(nil), Overrides: Overrides{RepositoryAddr: &repository}}); err == nil {
		t.Fatal("higher precedence masked corrupt workspace")
	}

	outside := t.TempDir()
	empty := ""
	if _, err := Resolve(ResolveOptions{StartDir: outside, LookupEnv: mapLookup(nil), Overrides: Overrides{IndexPath: &empty}}); err == nil {
		t.Fatal("explicit empty index path accepted")
	}
}
