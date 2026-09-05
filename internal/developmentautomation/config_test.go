package developmentautomation

import (
	"encoding/json"
	"strings"
	"testing"
)

func validConfigYAML() string {
	return `
manifest_repository: repo
relays: [wss://relay.example]
coordinator: ` + testPrincipal + `
local_index_path: index.sqlite
operational_db_path: automation.sqlite
automation_principal: ` + testPrincipal + `
grant_reference: grant
source_bindings:
  - {name: source, source: ci, reference: repo}
rules:
  - {name: rule, source_binding: source, cli_operation: task-close, method: task/close}
`
}

func TestConfigAcceptsGitHubSourceAndRequiresTokenFile(t *testing.T) {
	config := validConfigYAML() + "repository_bindings:\n" +
		"  - name: github-repo\n" +
		"    forge_origin: https://api.github.com\n" +
		"    forge_owner: example\n" +
		"    forge_repository: repository\n" +
		"    nip34_coordinate: \"30617:" + testPrincipal + ":repository\"\n" +
		"    clone_urls: [\"https://github.com/example/repository.git\"]\n" +
		"    token_file: /owner-only/github-token\n" +
		"    default_branch: main\n" +
		"    polling_interval: 30s\n"
	config = strings.Replace(config, "{name: source, source: ci, reference: repo}", "{name: source, source: github, reference: github-repo}", 1)
	if _, err := DecodeConfig([]byte(config)); err != nil {
		t.Fatal(err)
	}
	withoutToken := strings.Replace(config, "    token_file: /owner-only/github-token\n", "", 1)
	if _, err := DecodeConfig([]byte(withoutToken)); err == nil || !strings.Contains(err.Error(), "token_file") {
		t.Fatalf("missing GitHub token file err=%v", err)
	}
}

func TestConfigAcceptsGitLabSourceAndRequiresTokenFile(t *testing.T) {
	config := validConfigYAML() + "repository_bindings:\n" +
		"  - name: gitlab-repo\n" +
		"    forge_origin: https://gitlab.example.com\n" +
		"    forge_owner: example\n" +
		"    forge_repository: repository\n" +
		"    nip34_coordinate: \"30617:" + testPrincipal + ":repository\"\n" +
		"    clone_urls: [\"https://gitlab.example.com/example/repository.git\"]\n" +
		"    token_file: /owner-only/gitlab-token\n" +
		"    default_branch: main\n" +
		"    polling_interval: 30s\n"
	config = strings.Replace(config, "{name: source, source: ci, reference: repo}", "{name: source, source: gitlab, reference: gitlab-repo}", 1)
	if _, err := DecodeConfig([]byte(config)); err != nil {
		t.Fatal(err)
	}
	withoutToken := strings.Replace(config, "    token_file: /owner-only/gitlab-token\n", "", 1)
	if _, err := DecodeConfig([]byte(withoutToken)); err == nil || !strings.Contains(err.Error(), "token_file") {
		t.Fatalf("missing GitLab token file err=%v", err)
	}
}

func TestConfigValidatesWebhookBindingsAndExposure(t *testing.T) {
	config := validConfigYAML() + "repository_bindings:\n" +
		"  - name: github-repo\n" +
		"    forge_origin: https://api.github.com\n" +
		"    forge_owner: example\n" +
		"    forge_repository: repository\n" +
		"    nip34_coordinate: \"30617:" + testPrincipal + ":repository\"\n" +
		"    clone_urls: [\"https://github.com/example/repository.git\"]\n" +
		"    token_file: /owner-only/github-token\n" +
		"    default_branch: main\n" +
		"    polling_interval: 30s\n" +
		"webhooks:\n" +
		"  listen: 127.0.0.1:8081\n" +
		"  min_interval: 1s\n" +
		"  max_body_bytes: 1024\n" +
		"  bindings:\n" +
		"    - {provider: github, repository_binding: github-repo, secret_file: /owner-only/webhook-secret}\n"
	config = strings.Replace(config, "{name: source, source: ci, reference: repo}", "{name: source, source: github, reference: github-repo}", 1)
	decoded, err := DecodeConfig([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), webhookTestSecret) {
		t.Fatal("webhook secret serialized")
	}
	external := strings.Replace(config, "127.0.0.1:8081", "0.0.0.0:8081", 1)
	if _, err := DecodeConfig([]byte(external)); err == nil || !strings.Contains(err.Error(), "allow_external") {
		t.Fatalf("external bind err=%v", err)
	}
	explicit := strings.Replace(external, "  listen: 0.0.0.0:8081\n", "  listen: 0.0.0.0:8081\n  allow_external: true\n", 1)
	if _, err := DecodeConfig([]byte(explicit)); err != nil {
		t.Fatal(err)
	}
	unconfigured := strings.Replace(config, "provider: github", "provider: gitlab", 1)
	if _, err := DecodeConfig([]byte(unconfigured)); err == nil || !strings.Contains(err.Error(), "no configured observation source") {
		t.Fatalf("unconfigured webhook err=%v", err)
	}
}

func TestForgeWritesDefaultOffAndRequireTokenWhenEnabled(t *testing.T) {
	config := validConfigYAML() + "repository_bindings:\n" +
		"  - name: forge-repo\n" +
		"    forge_origin: https://gitea.example.com\n" +
		"    forge_owner: example\n" +
		"    forge_repository: repository\n" +
		"    nip34_coordinate: \"30617:" + testPrincipal + ":repository\"\n" +
		"    clone_urls: [\"https://gitea.example.com/example/repository.git\"]\n" +
		"    default_branch: main\n" +
		"    polling_interval: 30s\n"
	config = strings.Replace(config, "{name: source, source: ci, reference: repo}", "{name: source, source: gitea, reference: forge-repo}", 1)
	decoded, err := DecodeConfig([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.RepositoryBindings[0].WriteEnabled {
		t.Fatal("forge writes were enabled by default")
	}
	enabled := strings.Replace(config, "    default_branch: main\n", "    write_enabled: true\n    default_branch: main\n", 1)
	if _, err := DecodeConfig([]byte(enabled)); err == nil || !strings.Contains(err.Error(), "token_file") {
		t.Fatalf("write enablement without token err=%v", err)
	}
	withToken := strings.Replace(enabled, "    write_enabled: true\n", "    token_file: /run/secrets/forge-token\n    write_enabled: true\n", 1)
	if _, err := DecodeConfig([]byte(withToken)); err != nil {
		t.Fatalf("valid write enablement err=%v", err)
	}
	nativeOnly := strings.Replace(withToken, "source: gitea", "source: nip34", 1)
	if _, err := DecodeConfig([]byte(nativeOnly)); err == nil || !strings.Contains(err.Error(), "requires a Gitea, GitHub, or GitLab source") {
		t.Fatalf("write enablement without forge source err=%v", err)
	}
}

func TestConfigContainsNoSignerSecretOrForgeToken(t *testing.T) {
	for name, field := range map[string]string{"signer secret": "signer_secret: nope\n", "forge token": "forge_token: nope\n", "private key": "private_key: nope\n"} {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeConfig([]byte(validConfigYAML() + field))
			if err == nil || !strings.Contains(err.Error(), "field") {
				t.Fatalf("unknown secret field err=%v", err)
			}
		})
	}
}

func TestConfigRejectsCredentialsInsideRuleConfig(t *testing.T) {
	config := strings.Replace(validConfigYAML(), "method: task/close}", "method: task/close, config: {forge_token: nope}}", 1)
	if _, err := DecodeConfig([]byte(config)); err == nil {
		t.Fatal("nested forge token was accepted")
	}
}

func TestConfigRequiresRegisteredMethodPair(t *testing.T) {
	config := strings.Replace(validConfigYAML(), "method: task/close", "method: automation/do", 1)
	if _, err := DecodeConfig([]byte(config)); err == nil {
		t.Fatal("automation-specific method was accepted")
	}
}
